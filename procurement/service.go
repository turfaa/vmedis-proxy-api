package procurement

import (
	"context"
	"fmt"
	"log"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/drug"
	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

const (
	upsertToDBBatchSize = 100
)

type Service struct {
	db              *Database
	redisDB         *RedisDatabase
	vmedisV2        *vmedisv2.Client
	drugQueue       DrugRefreshQueue
	drugUnitsGetter DrugUnitsGetter
	// lastDumps records the dumps' last successes and on-demand runs, for
	// the on-demand procurements dump. Nil when not configured.
	lastDumps *dumpstatus.Store
	// dumpProcurements replaces DumpProcurementsBetweenDatesFromVmedisToDB
	// in the on-demand dump, in tests.
	dumpProcurements dumpstatus.RunFunc
}

// WithLastDumps gives the service the store of the dumps' last successes and
// on-demand runs, which the on-demand procurements dump needs.
func (s *Service) WithLastDumps(lastDumps *dumpstatus.Store) *Service {
	s.lastDumps = lastDumps
	return s
}

// StartProcurementsDump dumps the procurements from from to until (dates)
// from Vmedis in the background. Only one run goes at a time: a call while a
// run covering these dates goes on joins it, and one while a run over other
// dates goes on fails with dumpstatus.ErrRunConflict. The caller polls
// ProcurementsDumpStatus until it isn't running (see
// dumpstatus.Store.StartRun).
func (s *Service) StartProcurementsDump(ctx context.Context, from time.Time, until time.Time) (_ dumpstatus.RunStatus, err error) {
	ctx, span := telemetry.StartSpan(ctx, "procurement.Service.StartProcurementsDump", telemetry.DateRange(from.Format(time.DateOnly), until.Format(time.DateOnly))...)
	defer telemetry.EndSpan(span, &err)

	dump := s.dumpProcurements
	if dump == nil {
		dump = s.DumpProcurementsBetweenDatesFromVmedisToDB
	}
	return s.lastDumps.StartRun(ctx, dumpstatus.Procurements, from, until, dump)
}

// ProcurementsDumpStatus reports the on-demand procurements dump: the
// running run, the last finished one and when the procurements were last
// dumped.
func (s *Service) ProcurementsDumpStatus(ctx context.Context) (_ dumpstatus.RunStatus, err error) {
	ctx, span := telemetry.StartSpan(ctx, "procurement.Service.ProcurementsDumpStatus")
	defer telemetry.EndSpan(span, &err)

	return s.lastDumps.RunStatus(ctx, dumpstatus.Procurements)
}

// StopProcurementsDump asks the running on-demand procurements dump to stop.
func (s *Service) StopProcurementsDump(ctx context.Context) (_ dumpstatus.RunStatus, err error) {
	ctx, span := telemetry.StartSpan(ctx, "procurement.Service.StopProcurementsDump")
	defer telemetry.EndSpan(span, &err)

	return s.lastDumps.StopRun(ctx, dumpstatus.Procurements)
}

func (s *Service) GetAggregatedProcurementsBetweenTime(ctx context.Context, from time.Time, to time.Time) ([]AggregatedProcurement, error) {
	return s.db.GetAggregatedProcurementsBetweenTime(ctx, from, to)
}

func (s *Service) GetSupplierProcurementRecapsBetweenTime(ctx context.Context, from time.Time, to time.Time) ([]SupplierProcurementRecap, error) {
	recaps, err := s.db.GetSupplierProcurementRecapsBetweenTime(ctx, from, to)
	if err != nil {
		return nil, fmt.Errorf("get supplier procurement recaps from DB: %w", err)
	}

	return recaps, nil
}

func (s *Service) GetRecommendations(ctx context.Context) (RecommendationsResponse, error) {
	recommendations, err := s.redisDB.GetRecommendations(ctx)
	if err != nil {
		return RecommendationsResponse{}, fmt.Errorf("get procurement recommendations from Redis: %w", err)
	}

	return recommendations, nil
}

func (s *Service) DumpProcurementsBetweenDatesFromVmedisToDB(
	ctx context.Context,
	startDate time.Time,
	endDate time.Time,
) (err error) {
	ctx, span := telemetry.StartSpan(ctx, "procurement.Service.DumpProcurementsBetweenDatesFromVmedisToDB", telemetry.DateRange(startDate.Format(time.DateOnly), endDate.Format(time.DateOnly))...)
	defer telemetry.EndSpan(span, &err)

	telemetry.Printf(ctx, "Dumping procurements from %s to %s from vmedis to DB", startDate, endDate)

	procurements, err := s.vmedisV2.GetAllProcurementsBetweenDates(ctx, startDate, endDate)
	if err != nil {
		return fmt.Errorf("get all procurements between %s and %s from vmedis: %w", startDate, endDate, err)
	}

	telemetry.Printf(ctx, "Got %d procurements from vmedis", len(procurements))

	procurements = deduplicateProcurementsPickGreatestTotal(procurements)

	telemetry.Printf(ctx, "Got %d procurements after deduplication", len(procurements))
	span.SetAttributes(attribute.Int("apotek.procurements.count", len(procurements)))

	chunkNum := 1
	for chunk := range slices.Chunk(procurements, upsertToDBBatchSize) {
		if err := s.db.UpsertVmedisProcurements(ctx, chunk); err != nil {
			return fmt.Errorf("upsert vmedis procurements batch %d: %w", chunkNum, err)
		}

		telemetry.Printf(ctx, "Upserted %d procurements from vmedis to DB batch %d", len(chunk), chunkNum)
		chunkNum++
	}

	telemetry.Printf(ctx, "Dumped %d procurements from vmedis to DB", len(procurements))

	var refreshes []drug.RefreshByVmedisCode
	for _, p := range procurements {
		for _, pu := range p.ProcurementUnits {
			refreshes = append(refreshes, drug.RefreshByVmedisCode{
				RequestKey: fmt.Sprintf("procurement:%s:%s", p.InvoiceNumber, pu.DrugCode),
				VmedisCode: pu.DrugCode,
			})
		}
	}

	if err := s.drugQueue.EnqueueRefreshByVmedisCode(ctx, refreshes); err != nil {
		return fmt.Errorf("enqueue drug refreshes: %w", err)
	}

	telemetry.Printf(ctx, "Enqueued %d drug refreshes", len(refreshes))
	span.SetAttributes(attribute.Int("apotek.drug_refreshes.count", len(refreshes)))

	return nil
}

// ReconcileProcurementsBetweenDatesWithVmedis re-fetches the procurements of
// each date between startDate and endDate from Vmedis, one date at a time, and
// soft-deletes the procurements that are stored in the DB but no longer exist
// in Vmedis. Procurements can be deleted in Vmedis after being dumped, and the
// dump only upserts, so this is the way deletions propagate to the DB.
func (s *Service) ReconcileProcurementsBetweenDatesWithVmedis(ctx context.Context, startDate time.Time, endDate time.Time) error {
	telemetry.Printf(ctx, "Reconciling procurements between %s and %s with Vmedis", startDate.Format(time.DateOnly), endDate.Format(time.DateOnly))

	for date := startDate; !date.After(endDate); date = date.AddDate(0, 0, 1) {
		if err := s.reconcileProcurementsAtDateWithVmedis(ctx, date); err != nil {
			return fmt.Errorf("reconcile procurements at %s: %w", date.Format(time.DateOnly), err)
		}
	}

	telemetry.Printf(ctx, "Finished reconciling procurements between %s and %s with Vmedis", startDate.Format(time.DateOnly), endDate.Format(time.DateOnly))
	return nil
}

func (s *Service) reconcileProcurementsAtDateWithVmedis(ctx context.Context, date time.Time) error {
	telemetry.Printf(ctx, "Reconciling procurements at %s with Vmedis", date.Format(time.DateOnly))

	vmedisProcurements, err := s.vmedisV2.GetAllProcurementsBetweenDates(ctx, date, date)
	if err != nil {
		return fmt.Errorf("get procurements at %s from vmedis: %w", date.Format(time.DateOnly), err)
	}

	deleted, err := s.softDeleteProcurementsMissingFromVmedis(ctx, date, vmedisProcurements)
	if err != nil {
		return err
	}

	telemetry.Printf(ctx, "Reconciled procurements at %s with Vmedis: %d procurements in Vmedis, %d procurements soft-deleted", date.Format(time.DateOnly), len(vmedisProcurements), deleted)
	return nil
}

// softDeleteProcurementsMissingFromVmedis soft-deletes the DB procurements
// whose invoice date is the given date and whose invoice numbers are not in
// vmedisProcurements.
func (s *Service) softDeleteProcurementsMissingFromVmedis(ctx context.Context, date time.Time, vmedisProcurements []vmedisv2.Procurement) (int, error) {
	inVmedis := make(map[string]struct{}, len(vmedisProcurements))
	for _, p := range vmedisProcurements {
		inVmedis[p.InvoiceNumber] = struct{}{}
	}

	beginningOfDate := time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, time.Local)
	endOfDate := time.Date(date.Year(), date.Month(), date.Day(), 23, 59, 59, 999999999, time.Local)

	dbInvoiceNumbers, err := s.db.GetProcurementInvoiceNumbersBetweenTime(ctx, beginningOfDate, endOfDate)
	if err != nil {
		return 0, fmt.Errorf("get procurement invoice numbers at %s from DB: %w", date.Format(time.DateOnly), err)
	}

	deleted := 0
	for _, invoiceNumber := range dbInvoiceNumbers {
		if _, ok := inVmedis[invoiceNumber]; ok {
			continue
		}

		telemetry.Printf(ctx, "Procurement %s no longer exists in Vmedis, soft-deleting it", invoiceNumber)
		if err := s.db.DeleteProcurementByInvoiceNumber(ctx, invoiceNumber); err != nil {
			return deleted, fmt.Errorf("soft-delete procurement %s: %w", invoiceNumber, err)
		}

		deleted++
	}

	return deleted, nil
}

func deduplicateProcurementsPickGreatestTotal(procurements []vmedisv2.Procurement) []vmedisv2.Procurement {
	mp := make(map[string]vmedisv2.Procurement, len(procurements))
	for _, p := range procurements {
		existing, ok := mp[p.InvoiceNumber]
		if !ok {
			mp[p.InvoiceNumber] = p
			continue
		}

		log.Printf("Duplicated procurement %s: %#v vs %#v", p.InvoiceNumber, p, existing)

		if p.Total > existing.Total {
			mp[p.InvoiceNumber] = p
		}
	}

	deduplicated := make([]vmedisv2.Procurement, 0, len(mp))
	for _, p := range mp {
		deduplicated = append(deduplicated, p)
	}

	sort.Slice(deduplicated, func(i, j int) bool {
		if deduplicated[i].Date.Equal(deduplicated[j].Date) {
			return deduplicated[i].InputTime.Before(deduplicated[j].InputTime)
		}

		return deduplicated[i].Date.Before(deduplicated[j].Date)
	})

	return deduplicated
}

func (s *Service) DumpRecommendationsFromVmedisToRedis(ctx context.Context) error {
	token, acquired, err := s.redisDB.AcquireRecommendationsLock(ctx)
	if err != nil {
		return fmt.Errorf("acquire procurement recommendations lock: %w", err)
	}

	if !acquired {
		telemetry.Println(ctx, "Procurement recommendations are already being generated by another process, skipping")
		return nil
	}

	defer func() {
		if err := s.redisDB.ReleaseRecommendationsLock(context.WithoutCancel(ctx), token); err != nil {
			telemetry.Printf(ctx, "Failed to release procurement recommendations lock: %s", err)
		}
	}()

	telemetry.Println(ctx, "Generating procurement recommendations and writing them to cache")

	recommendations, err := s.GenerateRecommendations(ctx)
	if err != nil {
		return fmt.Errorf("generate procurement recommendations: %w", err)
	}

	telemetry.Printf(ctx, "Writing %d procurement recommendations to Redis", len(recommendations.Recommendations))

	if err := s.redisDB.SetRecommendations(ctx, recommendations); err != nil {
		return fmt.Errorf("write procurement recommendations to Redis: %w", err)
	}

	telemetry.Printf(ctx, "Wrote %d procurement recommendations to Redis", len(recommendations.Recommendations))
	return nil
}

func (s *Service) GetRecommendationStatus(ctx context.Context) (RecommendationStatusResponse, error) {
	locked, err := s.redisDB.IsRecommendationsLocked(ctx)
	if err != nil {
		return RecommendationStatusResponse{}, fmt.Errorf("get procurement recommendation status: %w", err)
	}

	status := RecommendationStatusIdle
	if locked {
		status = RecommendationStatusGenerating
	}

	return RecommendationStatusResponse{Status: status}, nil
}

func (s *Service) GenerateRecommendations(ctx context.Context) (RecommendationsResponse, error) {
	telemetry.Printf(ctx, "Getting all out-of-stock-drugs for writing procurement recommendations")
	oosDrugs, err := s.vmedisV2.GetAllOutOfStockDrugs(ctx)
	if err != nil {
		return RecommendationsResponse{}, fmt.Errorf("get all out of stock drugs for writing procurement recommendations: %w", err)
	}

	telemetry.Printf(ctx, "Got %d out-of-stock drugs for writing procurement recommendations", len(oosDrugs))

	telemetry.Printf(ctx, "Getting drug units of out-of-stock drugs")
	drugCodes := make([]string, len(oosDrugs))
	for i, d := range oosDrugs {
		drugCodes[i] = d.VmedisCode
	}

	drugUnitsByDrugCode, err := s.drugUnitsGetter.GetDrugUnitsByDrugVmedisCodes(ctx, drugCodes)
	if err != nil {
		return RecommendationsResponse{}, fmt.Errorf("get drug units of out-of-stock drugs: %w", err)
	}

	var unitCount int
	for _, units := range drugUnitsByDrugCode {
		unitCount += len(units)
	}
	telemetry.Printf(ctx, "Got %d drug units of out-of-stock drugs", unitCount)

	recommendations := make([]Recommendation, len(oosDrugs))
	for i, oosDrug := range oosDrugs {
		drugStock := drug.FromVmedisV2OutOfStockDrug(oosDrug)
		procurement, alternatives := calculateRecommendation(drugStock, drugUnitsByDrugCode[oosDrug.VmedisCode])

		recommendations[i] = Recommendation{
			DrugStock:    drugStock,
			FromSupplier: oosDrug.Supplier,
			Procurement:  procurement,
			Alternatives: alternatives,
		}
	}

	return RecommendationsResponse{
		Recommendations: recommendations,
		ComputedAt:      time.Now(),
	}, nil
}

func calculateRecommendation(stock drug.WithStock, drugUnits []drug.Unit) (chosen drug.Stock, alternatives []drug.Stock) {
	smallestQ := stock.Drug.MinimumStock.Quantity*2 - stock.Stock.Quantity
	smallestQ = max(smallestQ, 1)

	fallback := drug.Stock{
		Unit:     stock.Stock.Unit,
		Quantity: smallestQ,
	}

	if len(drugUnits) == 0 {
		return fallback, nil
	}

	qPerUnit := make([]float64, len(drugUnits))
	qPerUnit[0] = smallestQ

	for i := 1; i < len(drugUnits); i++ {
		qPerUnit[i] = math.Round(qPerUnit[i-1] / math.Max(drugUnits[i].ConversionToParentUnit, 1))
	}

	foundChosen := false
	for i := len(drugUnits) - 1; i >= 0; i-- {
		proc := drug.Stock{
			Unit:     drugUnits[i].Unit,
			Quantity: qPerUnit[i],
		}

		if proc.Quantity > 0 {
			if !foundChosen {
				foundChosen = true
				chosen = proc
			} else {
				alternatives = append(alternatives, proc)
			}
		}
	}

	if !foundChosen {
		chosen = fallback
	}

	return
}

func (s *Service) GetInvoiceCalculators(ctx context.Context) ([]InvoiceCalculator, error) {
	calculators, err := s.db.GetInvoiceCalculators(ctx)
	if err != nil {
		return nil, fmt.Errorf("get invoice calculators from DB: %w", err)
	}

	return calculators, nil
}

func (s *Service) GetLastDrugProcurements(ctx context.Context, drugCode string, limit int) ([]DrugProcurement, error) {
	procurements, err := s.db.GetLastDrugProcurements(ctx, drugCode, limit)
	if err != nil {
		return nil, fmt.Errorf("get last drug procurements from DB: %w", err)
	}

	return procurements, nil
}

func NewService(
	db *gorm.DB,
	redisClient redis.UniversalClient,
	vmedisV2Client *vmedisv2.Client,
	drugQueue DrugRefreshQueue,
	drugUnitsGetter DrugUnitsGetter,
) *Service {
	return &Service{
		db:              NewDatabase(db),
		redisDB:         NewRedisDatabase(redisClient),
		vmedisV2:        vmedisV2Client,
		drugQueue:       drugQueue,
		drugUnitsGetter: drugUnitsGetter,
	}
}
