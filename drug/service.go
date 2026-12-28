package drug

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/pkg2/slices2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

const (
	insertBatchSize = 20
)

// ErrDrugNotFound is returned for a drug code that isn't in the DB, or wasn't
// updated recently. Expected for services ("jasa") on a sale, which Vmedis
// doesn't list as drugs.
var ErrDrugNotFound = errors.New("drug not found in DB")

var (
	drugsUpdatedAtThresholds = []time.Duration{
		24*time.Hour + 3*time.Hour,
		3 * 24 * time.Hour,
		7 * 24 * time.Hour,
		30 * 24 * time.Hour,
		9999 * 24 * time.Hour,
	}
)

// Service provides business logic related to drugs.
type Service struct {
	cache  *Cache
	db     *Database
	vmedis *vmedisv2.Client
	queue  *Queue
}

// GetDrugs returns all drugs.
func (s *Service) GetDrugs(ctx context.Context) ([]Drug, error) {
	drugs, err := s.cache.GetDrugs(ctx)
	if err != nil && !errors.Is(err, redis.Nil) {
		telemetry.Printf(ctx, "Error getting drugs from cache: %s", err)
	}

	if err == nil && len(drugs) > 0 {
		return drugs, nil
	}

	drugs, err = getDrugsFromDB(ctx, s.db.GetDrugsUpdatedAfter, 1000)
	if err != nil {
		return nil, fmt.Errorf("get drugs from DB: %w", err)
	}

	// Encoded before returning: callers change the drugs (the handler filters
	// their units), which a background encode would race with.
	cached, err := MarshalDrugs(drugs)
	if err != nil {
		telemetry.Printf(ctx, "Error setting drugs to cache: %s", err)
		return drugs, nil
	}

	// The goroutine outlives the call: keep its trace, not its cancellation.
	cacheCtx := context.WithoutCancel(ctx)
	go func() {
		if err := s.cache.SetMarshaledDrugs(cacheCtx, cached, time.Minute); err != nil {
			telemetry.Printf(cacheCtx, "Error setting drugs to cache: %s", err)
		}
	}()

	return drugs, nil
}

func (s *Service) GetDrugsByVmedisCodes(ctx context.Context, vmedisCodes []string) ([]Drug, error) {
	return getDrugsFromDB(ctx, func(ctx context.Context, minimumUpdatedTime time.Time) ([]models.Drug, error) {
		return s.db.GetDrugsByVmedisCodesUpdatedAfter(ctx, vmedisCodes, minimumUpdatedTime)
	}, len(vmedisCodes))
}

// GetDrugsToStockOpname returns the drugs to stock opname.
// Drugs that have been already stock opnamed between the given times will be excluded.
func (s *Service) GetDrugsToStockOpname(ctx context.Context, startTime time.Time, endTime time.Time) ([]Drug, error) {
	alreadyStockOpnamedDrugCodes, err := s.db.GetDrugCodesAlreadyStockOpnamedBetweenTimes(ctx, startTime, endTime)
	if err != nil {
		return nil, fmt.Errorf("get drug codes already stock opnamed between %s and %s from DB: %w", startTime, endTime, err)
	}

	drugs, err := getDrugsFromDB(
		ctx,
		func(ctx context.Context, minimumUpdatedTime time.Time) ([]models.Drug, error) {
			return s.db.GetDrugsByExcludedVmedisCodesUpdatedAfter(ctx, alreadyStockOpnamedDrugCodes, minimumUpdatedTime)
		},
		0,
	)
	if err != nil {
		return nil, fmt.Errorf("get drugs except %d already stock opnamed from DB: %w", len(alreadyStockOpnamedDrugCodes), err)
	}

	return drugs, nil
}

// GetSalesBasedDrugsToStockOpname returns the drugs to stock opname based on sales.
func (s *Service) GetSalesBasedDrugsToStockOpname(ctx context.Context, startTime time.Time, endTime time.Time) ([]Drug, error) {
	saleStatisticsLookupStartTime := startTime
	if saleStatisticsLookupStartTime.After(endTime) {
		saleStatisticsLookupStartTime = time.Date(endTime.Year(), endTime.Month(), endTime.Day(), 0, 0, 0, 0, time.Local)
	}

	drugSaleStatistics, err := s.db.GetDrugSaleStatisticsBetweenTimes(ctx, saleStatisticsLookupStartTime, endTime)
	if err != nil {
		return nil, fmt.Errorf("get drug sale statistics between %s and %s from DB: %w", saleStatisticsLookupStartTime, endTime, err)
	}

	alreadyStockOpnamedDrugCodes, err := s.db.GetDrugCodesAlreadyStockOpnamedBetweenTimes(ctx, startTime, endTime)
	if err != nil {
		return nil, fmt.Errorf("get drug codes already stock opnamed between %s and %s from DB: %w", startTime, endTime, err)
	}

	drugsToStockOpnameCodesMap := make(map[string]struct{}, len(drugSaleStatistics))
	saleStatisticsByDrugCode := make(map[string]SaleStatistics, len(drugSaleStatistics))
	for _, stats := range drugSaleStatistics {
		drugsToStockOpnameCodesMap[stats.DrugCode] = struct{}{}
		saleStatisticsByDrugCode[stats.DrugCode] = stats
	}

	for _, drugCode := range alreadyStockOpnamedDrugCodes {
		delete(drugsToStockOpnameCodesMap, drugCode)
	}

	drugsToStockOpnameCodes := make([]string, 0, len(drugsToStockOpnameCodesMap))
	for drugCode := range drugsToStockOpnameCodesMap {
		drugsToStockOpnameCodes = append(drugsToStockOpnameCodes, drugCode)
	}

	drugs, err := getDrugsFromDB(
		ctx,
		func(ctx context.Context, minimumUpdatedTime time.Time) ([]models.Drug, error) {
			return s.db.GetDrugsByVmedisCodesUpdatedAfter(ctx, drugsToStockOpnameCodes, minimumUpdatedTime)
		},
		0,
	)
	if err != nil {
		return nil, fmt.Errorf("get drugs by vmedis codes from DB: %w", err)
	}

	sortDrugsBySalesAmount(drugs, saleStatisticsByDrugCode)
	return drugs, nil
}

type dbDrugsGetter func(ctx context.Context, minimumUpdatedTime time.Time) ([]models.Drug, error)

func getDrugsFromDB(ctx context.Context, getter dbDrugsGetter, minimumDrugsSize int) ([]Drug, error) {
	var drugs []Drug

	for _, threshold := range drugsUpdatedAtThresholds {
		dbDrugs, err := getter(ctx, time.Now().Add(-threshold))
		if err != nil {
			return nil, fmt.Errorf("get drugs updated after %s: %w", threshold, err)
		}

		drugs = slices2.Map(dbDrugs, FromDBDrug)

		if len(drugs) >= minimumDrugsSize {
			break
		}
	}

	return drugs, nil
}

func sortDrugsBySalesAmount(drugs []Drug, saleStatisticsByDrugCode map[string]SaleStatistics) {
	slices.SortFunc(drugs, func(i, j Drug) int {
		iSaleStats := saleStatisticsByDrugCode[i.VmedisCode]
		jSaleStats := saleStatisticsByDrugCode[j.VmedisCode]

		if iSaleStats.TotalAmount == jSaleStats.TotalAmount {
			return jSaleStats.NumberOfSales - iSaleStats.NumberOfSales
		}

		return int(jSaleStats.TotalAmount*100 - iSaleStats.TotalAmount*100)
	})
}

// vmedisDetailColumns are the drug columns copied as they are from vmedis,
// which both the drug list and the drug details return.
var vmedisDetailColumns = []string{"golongan", "kandungan", "kemasan_bentuk_sediaan", "zat_aktif_prekursor"}

// DumpDrugsFromVmedisToDB dumps the drugs from Vmedis to DB.
func (s *Service) DumpDrugsFromVmedisToDB(ctx context.Context) error {
	telemetry.Println(ctx, "Dumping drugs from Vmedis to DB")

	requestKey := fmt.Sprintf("dump_drugs_from_vmedis_to_db:%s", time.Now().Format("2006-01-02_15-04-05"))

	drugs, err := s.vmedis.GetAllDrugs(ctx)
	if err != nil {
		return fmt.Errorf("get all drugs from Vmedis: %w", err)
	}

	telemetry.Printf(ctx, "Got %d drugs from Vmedis", len(drugs))

	batches := slices2.GenerateBatches(drugs, insertBatchSize)

	var errs []error
	for i, batch := range batches {
		batchNum := i + 1
		telemetry.Printf(ctx, "Starting to dump drugs batch %d, number of drugs: %d", batchNum, len(batch))

		telemetry.Println(ctx, "Upserting drugs to DB")
		if err := s.db.UpsertVmedisDrugs(ctx, batch, "vmedis_code", append([]string{"vmedis_id", "name", "manufacturer"}, vmedisDetailColumns...)); err != nil {
			telemetry.Printf(ctx, "Error upserting drugs to DB: %s", err)
			errs = append(errs, err)
			continue
		}
		telemetry.Println(ctx, "Upserted drugs to DB")

		refreshes := make([]RefreshByVmedisID, 0, len(batch))
		for _, drug := range batch {
			refreshes = append(refreshes, RefreshByVmedisID{
				RequestKey: fmt.Sprintf("%s:%d", requestKey, drug.VmedisID),
				VmedisID:   drug.VmedisID,
			})
		}

		telemetry.Printf(ctx, "Enqueueing %d drug refreshes [batch %d]", len(refreshes), batchNum)

		if err := s.queue.EnqueueRefreshByVmedisID(ctx, refreshes); err != nil {
			telemetry.Printf(ctx, "Error enqueueing %d drug refreshes [batch %d]: %s", len(refreshes), batchNum, err)
			errs = append(errs, err)
		} else {
			telemetry.Printf(ctx, "Enqueued %d drug refreshes [batch %d]", len(refreshes), batchNum)
		}

		telemetry.Printf(ctx, "Finished dumping drugs batch %d, number of drugs: %d", batchNum, len(batch))
	}

	if len(errs) > 0 {
		return fmt.Errorf("dump drugs from Vmedis to DB: %w", errors.Join(errs...))
	}

	telemetry.Println(ctx, "Finished dumping drugs from Vmedis to DB")
	return nil
}

func (s *Service) DumpDrugDetailsFromVmedisToDBByVmedisCode(ctx context.Context, vmedisCode string) error {
	telemetry.Printf(ctx, "Starting to dump drug details of %s from Vmedis to DB", vmedisCode)

	telemetry.Printf(ctx, "Getting drug %s from DB", vmedisCode)
	drugs, err := s.db.GetDrugsByVmedisCodesUpdatedAfter(ctx, []string{vmedisCode}, time.Now().Add(-drugsUpdatedAtThresholds[0]))
	if err != nil {
		return fmt.Errorf("get drug %s from DB: %w", vmedisCode, err)
	}
	if len(drugs) == 0 {
		return fmt.Errorf("drug %s: %w", vmedisCode, ErrDrugNotFound)
	}

	drug := drugs[0]

	return s.DumpDrugDetailsFromVmedisToDBByVmedisID(ctx, drug.VmedisID)
}

// DumpDrugDetailsFromVmedisToDBByVmedisID dumps the details of a drug from Vmedis to DB.
func (s *Service) DumpDrugDetailsFromVmedisToDBByVmedisID(ctx context.Context, vmedisID int64) error {
	telemetry.Printf(ctx, "Starting to dump drug details of %d from Vmedis to DB", vmedisID)

	telemetry.Printf(ctx, "Getting drug %d from Vmedis", vmedisID)
	drug, err := s.vmedis.GetDrug(ctx, vmedisID)
	if err != nil {
		return fmt.Errorf("get drug %d from Vmedis: %w", vmedisID, err)
	}
	telemetry.Printf(ctx, "Got drug %d from Vmedis", vmedisID)

	telemetry.Printf(ctx, "Upserting drug %d details to DB", vmedisID)
	if err := s.db.UpsertVmedisDrug(
		ctx,
		drug,
		"vmedis_id",
		append([]string{"vmedis_code", "name", "manufacturer", "minimum_stock_unit", "minimum_stock_quantity"}, vmedisDetailColumns...),
	); err != nil {
		return fmt.Errorf("upsert drug %d details to DB: %w", vmedisID, err)
	}
	telemetry.Printf(ctx, "Upserted drug %d details to DB", vmedisID)

	telemetry.Printf(ctx, "Upserting %d drug %d units to DB", len(drug.Units), vmedisID)
	if err := s.db.UpsertVmedisDrugUnits(ctx, drug.VmedisCode, drug.Units); err != nil {
		return fmt.Errorf("upsert drug %d units to DB: %w", vmedisID, err)
	}
	telemetry.Printf(ctx, "Upserted %d drug %d units to DB", len(drug.Units), vmedisID)

	telemetry.Printf(ctx, "Upserting %d drug %d stocks to DB", len(drug.Stocks), vmedisID)
	if err := s.db.UpsertVmedisDrugStocks(ctx, drug.VmedisCode, drug.Stocks); err != nil {
		return fmt.Errorf("upsert drug %d stocks to DB: %w", vmedisID, err)
	}
	telemetry.Printf(ctx, "Upserted %d drug %d stocks to DB", len(drug.Stocks), vmedisID)

	telemetry.Printf(ctx, "Finished dumping drug details of %d from Vmedis to DB", vmedisID)
	return nil
}

// NewService creates a new drug service.
func NewService(redisClient redis.UniversalClient, db *gorm.DB, vmedisClient *vmedisv2.Client) *Service {
	cache := NewCache(redisClient)
	return &Service{
		cache:  cache,
		db:     NewDatabase(db),
		vmedis: vmedisClient,
		queue:  NewQueue(db, cache),
	}
}
