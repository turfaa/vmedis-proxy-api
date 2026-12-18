package sale

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"

	"golang.org/x/sync/errgroup"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/drug"
	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
	"github.com/turfaa/vmedis-proxy-api/pkg2/time2"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

type Service struct {
	db          *Database
	vmedis      *vmedisv2.Client
	drugsGetter DrugsGetter
	drugQueue   DrugRefreshQueue
	// lastDumps records the dumps' last successes and running marks, for the
	// on-demand dump of today's sales. Nil when not configured.
	lastDumps *dumpstatus.Store
	// dumpToday replaces dumpTodayFromVmedis in tests.
	dumpToday func(ctx context.Context) error
}

func (s *Service) GetSalesBetweenTime(ctx context.Context, from time.Time, to time.Time) ([]Sale, error) {
	return s.db.GetSalesBetweenTime(ctx, from, to)
}

func (s *Service) GetAggregatedSalesBetweenTime(ctx context.Context, from time.Time, to time.Time) ([]AggregatedSale, error) {
	return s.db.GetAggregatedSalesBetweenTime(ctx, from, to)
}

func (s *Service) GetLastDrugSales(ctx context.Context, drugCode string, limit int) ([]DrugSale, error) {
	sales, err := s.db.GetLastDrugSales(ctx, drugCode, limit)
	if err != nil {
		return nil, fmt.Errorf("get last drug sales from DB: %w", err)
	}

	return sales, nil
}

func (s *Service) GetSoldDrugsBetweenTime(ctx context.Context, from time.Time, to time.Time) ([]SoldDrug, error) {
	stats, err := s.db.GetDrugSalesStatsBetweenTime(ctx, from, to)
	if err != nil {
		return nil, fmt.Errorf("get drug sales stats between %s - %s: %w", from, to, err)
	}

	drugCodes := make([]string, 0, len(stats))
	soldDrugs := make(map[string]SoldDrug, len(stats))
	for _, st := range stats {
		drugCodes = append(drugCodes, st.DrugCode)
		soldDrugs[st.DrugCode] = SoldDrug{
			Occurrences: st.Occurrences,
			TotalAmount: st.TotalAmount,
		}
	}

	drugs, err := s.drugsGetter.GetDrugsByVmedisCodes(ctx, drugCodes)
	if err != nil {
		return nil, fmt.Errorf("get drugs by vmedis codes: %w", err)
	}

	for _, d := range drugs {
		soldDrugs[d.VmedisCode] = SoldDrug{
			Drug:        d,
			Occurrences: soldDrugs[d.VmedisCode].Occurrences,
			TotalAmount: soldDrugs[d.VmedisCode].TotalAmount,
		}
	}

	soldDrugsSlice := make([]SoldDrug, 0, len(soldDrugs))
	for _, d := range soldDrugs {
		soldDrugsSlice = append(soldDrugsSlice, d)
	}

	sort.Slice(soldDrugsSlice, func(i, j int) bool {
		if soldDrugsSlice[i].Occurrences == soldDrugsSlice[j].Occurrences {
			return soldDrugsSlice[i].TotalAmount > soldDrugsSlice[j].TotalAmount
		}

		return soldDrugsSlice[i].Occurrences > soldDrugsSlice[j].Occurrences
	})

	return soldDrugsSlice, nil
}

func (s *Service) GetSalesStatisticsSensors(ctx context.Context) (StatisticsSensors, error) {
	var (
		todaySensor     StatisticsSensor
		yesterdaySensor StatisticsSensor
	)

	eg, gCtx := errgroup.WithContext(ctx)
	eg.Go(func() error {
		var err error
		todaySensor, err = s.getSalesStatisticsSensorAtDate(gCtx, time2.BeginningOfToday())
		return err
	})

	eg.Go(func() error {
		var err error
		yesterdaySensor, err = s.getSalesStatisticsSensorAtDate(gCtx, time2.BeginningOfToday().AddDate(0, 0, -1))
		return err
	})

	if err := eg.Wait(); err != nil {
		return StatisticsSensors{}, fmt.Errorf("get sales statistics sensors: %w", err)
	}

	return StatisticsSensors{
		Today:     todaySensor,
		Yesterday: yesterdaySensor,
	}, nil
}

func (s *Service) getSalesStatisticsSensorAtDate(ctx context.Context, date time.Time) (StatisticsSensor, error) {
	beginningOfDate := time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, time.Local)
	endOfDate := time.Date(date.Year(), date.Month(), date.Day(), 23, 59, 59, 999999999, time.Local)

	stats, err := s.GetSalesStatisticsBetweenTime(ctx, beginningOfDate, endOfDate)
	if err != nil {
		return StatisticsSensor{}, fmt.Errorf("get sales statistics between %s - %s: %w", beginningOfDate, endOfDate, err)
	}

	if len(stats) == 0 {
		stats = []Statistics{
			{
				PulledAt:      endOfDate,
				TotalSales:    0,
				NumberOfSales: 0,
			},
		}
	}

	return StatisticsSensor{
		UpdatedAt:  stats[len(stats)-1].PulledAt,
		DateString: time2.FormatDate(beginningOfDate),
		TotalSales: stats[len(stats)-1].TotalSales,
	}, nil
}

func (s *Service) GetSalesStatisticsBetweenTime(ctx context.Context, from time.Time, to time.Time) ([]Statistics, error) {
	stats, err := s.db.GetSalesStatisticsBetweenTime(ctx, from, to)
	if err != nil {
		return nil, fmt.Errorf("get sales statistics between %s - %s from DB: %w", from, to, err)
	}

	if to.Before(time.Now()) {
		return stats, nil
	}

	liveStats, err := s.getTodaySalesStatisticsFromVmedis(ctx)
	if err != nil {
		return nil, fmt.Errorf("get live sales statistics from vmedis: %w", err)
	}

	if len(stats) == 0 || (stats[len(stats)-1].TotalSales <= liveStats.TotalSales && stats[len(stats)-1].PulledAt.Before(liveStats.PulledAt)) {
		stats = append(stats, liveStats)
	}

	return stats, nil
}

// DumpSalesBetweenDatesFromVmedisToDB dumps the sales between the given dates from Vmedis to the DB.
func (s *Service) DumpSalesBetweenDatesFromVmedisToDB(ctx context.Context, startDate time.Time, endDate time.Time) error {
	telemetry.Printf(ctx, "Dumping sales between %s and %s from Vmedis to DB", startDate.Format(time.DateOnly), endDate.Format(time.DateOnly))

	vmedisSales, err := s.vmedis.GetAllSalesBetweenDates(ctx, startDate, endDate)
	if err != nil {
		return fmt.Errorf("get sales from vmedis: %w", err)
	}

	return s.dumpSalesToDB(ctx, vmedisSales)
}

func (s *Service) dumpSalesToDB(ctx context.Context, vmedisSales []vmedisv2.Sale) error {
	telemetry.Printf(ctx, "Got %d sales from Vmedis, dumping to DB", len(vmedisSales))

	vmedisSales = s.makeSalesInvoiceNumbersUnique(vmedisSales)

	batchNum := 1
	totalBatches := (len(vmedisSales)-1)/1000 + 1
	for batch := range slices.Chunk(vmedisSales, 1000) {
		telemetry.Printf(ctx, "[%d/%d] Upserting %d sales to DB", batchNum, totalBatches, len(batch))

		if err := s.db.UpsertVmedisSales(ctx, batch); err != nil {
			return fmt.Errorf("upsert sales to DB: %w", err)
		}

		batchNum++
	}

	telemetry.Printf(ctx, "Dumped sales from Vmedis to DB, enqueueing drug refreshes")

	refreshes := make([]drug.RefreshByVmedisCode, 0, len(vmedisSales))
	for _, sale := range vmedisSales {
		for _, saleUnit := range sale.SaleUnits {
			refreshes = append(refreshes, drug.RefreshByVmedisCode{
				RequestKey: fmt.Sprintf("sale:%s:%s", sale.InvoiceNumber, saleUnit.DrugCode),
				VmedisCode: saleUnit.DrugCode,
			})
		}
	}

	if err := s.drugQueue.EnqueueRefreshByVmedisCode(ctx, refreshes); err != nil {
		return fmt.Errorf("enqueue drug refreshes: %w", err)
	}

	telemetry.Printf(ctx, "Enqueued drug refreshes, finished dumping sales from Vmedis to DB")

	return nil
}

func (s *Service) makeSalesInvoiceNumbersUnique(sales []vmedisv2.Sale) []vmedisv2.Sale {
	sort.Slice(sales, func(i, j int) bool {
		return sales[i].ID < sales[j].ID
	})

	invoiceNumbers := make(map[string]struct{}, len(sales))
	for i := range sales {
		if _, ok := invoiceNumbers[sales[i].InvoiceNumber]; ok {
			baseInvoiceNumber := sales[i].InvoiceNumber
			j := 2

			newInvoiceNumber := fmt.Sprintf("%s-%d", baseInvoiceNumber, j)
			for _, ok := invoiceNumbers[newInvoiceNumber]; ok; _, ok = invoiceNumbers[newInvoiceNumber] {
				j++
				newInvoiceNumber = fmt.Sprintf("%s-%d", baseInvoiceNumber, j)
			}

			sales[i].InvoiceNumber = newInvoiceNumber
		}

		invoiceNumbers[sales[i].InvoiceNumber] = struct{}{}
	}

	return sales
}

// ReconcileSalesBetweenDatesWithVmedis re-fetches the sales of each date between
// startDate and endDate from Vmedis, one date at a time, and soft-deletes the
// sales that are stored in the DB but no longer exist in Vmedis. Sales can be
// deleted in Vmedis after being dumped, and the dump only upserts, so this is
// the way deletions propagate to the DB.
func (s *Service) ReconcileSalesBetweenDatesWithVmedis(ctx context.Context, startDate time.Time, endDate time.Time) error {
	telemetry.Printf(ctx, "Reconciling sales between %s and %s with Vmedis", startDate.Format(time.DateOnly), endDate.Format(time.DateOnly))

	for date := startDate; !date.After(endDate); date = date.AddDate(0, 0, 1) {
		if err := s.reconcileSalesAtDateWithVmedis(ctx, date); err != nil {
			return fmt.Errorf("reconcile sales at %s: %w", date.Format(time.DateOnly), err)
		}
	}

	telemetry.Printf(ctx, "Finished reconciling sales between %s and %s with Vmedis", startDate.Format(time.DateOnly), endDate.Format(time.DateOnly))
	return nil
}

func (s *Service) reconcileSalesAtDateWithVmedis(ctx context.Context, date time.Time) error {
	telemetry.Printf(ctx, "Reconciling sales at %s with Vmedis", date.Format(time.DateOnly))

	vmedisSales, err := s.vmedis.GetAllSalesBetweenDates(ctx, date, date)
	if err != nil {
		return fmt.Errorf("get sales at %s from vmedis: %w", date.Format(time.DateOnly), err)
	}

	deleted, err := s.softDeleteSalesMissingFromVmedis(ctx, date, vmedisSales)
	if err != nil {
		return err
	}

	telemetry.Printf(ctx, "Reconciled sales at %s with Vmedis: %d sales in Vmedis, %d sales soft-deleted", date.Format(time.DateOnly), len(vmedisSales), deleted)
	return nil
}

// softDeleteSalesMissingFromVmedis soft-deletes the DB sales sold at the given
// date whose invoice numbers are not in vmedisSales. The invoice numbers go
// through the same de-duplication as the dump, so a sale stored with a
// "-2"-suffixed invoice number still matches its Vmedis counterpart.
func (s *Service) softDeleteSalesMissingFromVmedis(ctx context.Context, date time.Time, vmedisSales []vmedisv2.Sale) (int, error) {
	vmedisSales = s.makeSalesInvoiceNumbersUnique(vmedisSales)

	inVmedis := make(map[string]struct{}, len(vmedisSales))
	for _, sale := range vmedisSales {
		inVmedis[sale.InvoiceNumber] = struct{}{}
	}

	beginningOfDate := time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, time.Local)
	endOfDate := time.Date(date.Year(), date.Month(), date.Day(), 23, 59, 59, 999999999, time.Local)

	dbInvoiceNumbers, err := s.db.GetSaleInvoiceNumbersBetweenTime(ctx, beginningOfDate, endOfDate)
	if err != nil {
		return 0, fmt.Errorf("get sale invoice numbers at %s from DB: %w", date.Format(time.DateOnly), err)
	}

	deleted := 0
	for _, invoiceNumber := range dbInvoiceNumbers {
		if _, ok := inVmedis[invoiceNumber]; ok {
			continue
		}

		telemetry.Printf(ctx, "Sale %s no longer exists in Vmedis, soft-deleting it", invoiceNumber)
		if err := s.db.DeleteSaleByInvoiceNumber(ctx, invoiceNumber); err != nil {
			return deleted, fmt.Errorf("soft-delete sale %s: %w", invoiceNumber, err)
		}

		deleted++
	}

	return deleted, nil
}

func (s *Service) DumpTodaySalesStatisticsFromVmedisToDB(ctx context.Context) error {
	telemetry.Println(ctx, "Dumping today's sales statistics from Vmedis to DB")

	stats, err := s.getTodaySalesStatisticsFromVmedis(ctx)
	if err != nil {
		return fmt.Errorf("get sales statistics from vmedis: %w", err)
	}

	if err := s.db.InsertSalesStatistics(ctx, stats); err != nil {
		return fmt.Errorf("insert sales statistics to DB: %w", err)
	}

	telemetry.Printf(ctx, "Dumped today's sales statistics from Vmedis to DB (total sales: %.2f, number of sales: %d)", stats.TotalSales, stats.NumberOfSales)
	return nil
}

func (s *Service) getTodaySalesStatisticsFromVmedis(ctx context.Context) (Statistics, error) {
	now := time.Now()

	vmedisStats, err := s.vmedis.GetSalesStatistics(ctx, now, now)
	if err != nil {
		return Statistics{}, err
	}

	return FromVmedisSalesStatistics(now, vmedisStats), nil
}

const (
	// todayDumpCooldown is how recent the last sales dump can be for a
	// request to start none: the data is as fresh as a new run would make it.
	todayDumpCooldown = time.Minute

	// todayDumpTimeout bounds one run, and is how long its running mark lives
	// if the process dies mid-run.
	todayDumpTimeout = 5 * time.Minute
)

// ErrTodayDumpUnavailable is returned when the service has no dump status
// store, which the on-demand dump needs for its lock and its status.
var ErrTodayDumpUnavailable = errors.New("the on-demand sales dump is not available: the dump status store is not configured")

// TodaySalesDumpStatus tells whether an on-demand dump of today's sales is
// running and when the sales were last dumped (on demand or by the
// scheduled dump).
type TodaySalesDumpStatus struct {
	Running bool `json:"running"`
	// StartedAt is when the running dump started. Nil when none runs.
	StartedAt *time.Time `json:"startedAt"`
	// LastSyncedAt is when the sales dump last succeeded. Nil when unknown.
	LastSyncedAt *time.Time `json:"lastSyncedAt"`
}

// WithLastDumps gives the service the store of the dumps' last successes and
// running marks, which the on-demand dump of today's sales needs.
func (s *Service) WithLastDumps(lastDumps *dumpstatus.Store) *Service {
	s.lastDumps = lastDumps
	return s
}

// StartTodaySalesDump dumps today's sales from Vmedis in the background, so
// a sale made minutes ago can be found without waiting for the scheduled
// dump. Only one run goes at a time: a call while one runs joins it. If the
// sales were dumped within todayDumpCooldown, nothing starts. The returned
// status is Running when a run started or was joined; the caller polls
// TodaySalesDumpStatus until it isn't.
func (s *Service) StartTodaySalesDump(ctx context.Context) (TodaySalesDumpStatus, error) {
	if s.lastDumps == nil {
		return TodaySalesDumpStatus{}, ErrTodayDumpUnavailable
	}

	last, ok, err := s.lastDumps.LastSuccess(ctx, dumpstatus.Sales)
	if err != nil {
		return TodaySalesDumpStatus{}, err
	}
	if ok && time.Since(last) < todayDumpCooldown {
		return s.TodaySalesDumpStatus(ctx)
	}

	startedAt, started, err := s.lastDumps.TryStartRun(ctx, dumpstatus.Sales, todayDumpTimeout)
	if err != nil {
		return TodaySalesDumpStatus{}, err
	}

	if started {
		// The run outlives the request: keep its trace, not its cancellation.
		go s.runTodaySalesDump(context.WithoutCancel(ctx), startedAt)
	}

	status := TodaySalesDumpStatus{Running: true, StartedAt: &startedAt}
	if ok {
		status.LastSyncedAt = &last
	}

	return status, nil
}

// TodaySalesDumpStatus reports whether an on-demand dump of today's sales is
// running and when the sales were last dumped.
func (s *Service) TodaySalesDumpStatus(ctx context.Context) (TodaySalesDumpStatus, error) {
	if s.lastDumps == nil {
		return TodaySalesDumpStatus{}, ErrTodayDumpUnavailable
	}

	var status TodaySalesDumpStatus

	startedAt, running, err := s.lastDumps.Running(ctx, dumpstatus.Sales)
	if err != nil {
		return TodaySalesDumpStatus{}, err
	}
	if running {
		status.Running = true
		status.StartedAt = &startedAt
	}

	last, ok, err := s.lastDumps.LastSuccess(ctx, dumpstatus.Sales)
	if err != nil {
		return TodaySalesDumpStatus{}, err
	}
	if ok {
		status.LastSyncedAt = &last
	}

	return status, nil
}

func (s *Service) runTodaySalesDump(ctx context.Context, startedAt time.Time) {
	defer func() {
		if err := s.lastDumps.FinishRun(ctx, dumpstatus.Sales, startedAt); err != nil {
			telemetry.Printf(ctx, "Failed to finish the on-demand sales dump: %s", err)
		}
	}()

	dumpCtx, cancel := context.WithTimeout(ctx, todayDumpTimeout)
	defer cancel()

	telemetry.Printf(ctx, "Dumping today's sales from Vmedis on request")

	dump := s.dumpToday
	if dump == nil {
		dump = s.dumpTodayFromVmedis
	}

	if err := dump(dumpCtx); err != nil {
		telemetry.Printf(ctx, "Failed to dump today's sales on request: %s", err)
		return
	}

	if err := s.lastDumps.MarkSuccess(ctx, dumpstatus.Sales, time.Now()); err != nil {
		telemetry.Printf(ctx, "Failed to record the on-demand sales dump: %s", err)
	}

	telemetry.Printf(ctx, "Dumped today's sales from Vmedis on request")
}

// dumpTodayFromVmedis dumps today's sales, then today's statistics. The
// statistics are cheap and only refreshed along: their failure doesn't fail
// the run, whose point is the sales.
func (s *Service) dumpTodayFromVmedis(ctx context.Context) error {
	today := time.Now()
	if err := s.DumpSalesBetweenDatesFromVmedisToDB(ctx, today, today); err != nil {
		return fmt.Errorf("dump today's sales: %w", err)
	}

	if err := s.DumpTodaySalesStatisticsFromVmedisToDB(ctx); err != nil {
		telemetry.Printf(ctx, "Failed to dump today's sales statistics: %s", err)
	}

	return nil
}

func NewService(
	db *gorm.DB,
	vmedisClient *vmedisv2.Client,
	drugsGetter DrugsGetter,
	drugQueue DrugRefreshQueue,
) *Service {
	return &Service{
		db:          NewDatabase(db),
		vmedis:      vmedisClient,
		drugsGetter: drugsGetter,
		drugQueue:   drugQueue,
	}
}
