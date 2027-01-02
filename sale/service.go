package sale

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	"go.opentelemetry.io/otel/attribute"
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
	// lastDumps records the dumps' last successes and on-demand runs, for
	// the on-demand sales dump. Nil when not configured.
	lastDumps *dumpstatus.Store
	// dumpSales replaces the Vmedis dump of dumpSalesOnRequest in tests.
	dumpSales func(ctx context.Context, from time.Time, until time.Time) error
	// getSales replaces the Vmedis client's in tests, for FinalizeSales.
	getSales func(ctx context.Context, from time.Time, until time.Time) ([]vmedisv2.Sale, error)
	// getSaleReturns replaces the Vmedis client's in tests.
	getSaleReturns func(ctx context.Context, from time.Time, until time.Time) ([]vmedisv2.SaleReturn, vmedisv2.SaleReturnsCount, error)
	// saleReturnsSince is the first date whose returns are in the DB; zero
	// means DefaultSaleReturnsSince.
	saleReturnsSince time.Time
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

// GetSoldDrugsBetweenTime returns the drugs sold between the given times.
// A sold drug that isn't in the drugs table, such as a service, has an empty
// Drug.
func (s *Service) GetSoldDrugsBetweenTime(ctx context.Context, from time.Time, to time.Time) ([]SoldDrug, error) {
	return s.getSoldDrugsBetweenTime(ctx, from, to, false)
}

// GetSoldDrugsWithSaleLinesBetweenTime is GetSoldDrugsBetweenTime with
// SaleLine set for the drugs that aren't in the drugs table.
func (s *Service) GetSoldDrugsWithSaleLinesBetweenTime(ctx context.Context, from time.Time, to time.Time) ([]SoldDrug, error) {
	return s.getSoldDrugsBetweenTime(ctx, from, to, true)
}

func (s *Service) getSoldDrugsBetweenTime(ctx context.Context, from time.Time, to time.Time, withSaleLines bool) ([]SoldDrug, error) {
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

	// Returns made in the range, whenever the drug was sold: a drug only
	// returned is listed too, with nothing sold.
	var returnedNames map[string]string
	if s.returnsCovered(from) {
		returnStats, err := s.db.GetDrugReturnStatsBetweenTime(ctx, from, to)
		if err != nil {
			return nil, fmt.Errorf("get drug return stats between %s - %s: %w", from, to, err)
		}

		returned := make(map[string]drugReturnStats, len(returnStats))
		returnedNames = make(map[string]string, len(returnStats))
		for _, st := range returnStats {
			returned[st.DrugCode] = st
			returnedNames[st.DrugCode] = st.DrugName
			if _, ok := soldDrugs[st.DrugCode]; !ok {
				drugCodes = append(drugCodes, st.DrugCode)
			}
		}

		for _, code := range drugCodes {
			d := soldDrugs[code]
			occurrences, amount := returned[code].Occurrences, returned[code].TotalAmount
			d.ReturnOccurrences, d.ReturnAmount = &occurrences, &amount
			soldDrugs[code] = d
		}
	}

	drugs, err := s.drugsGetter.GetDrugsByVmedisCodes(ctx, drugCodes)
	if err != nil {
		return nil, fmt.Errorf("get drugs by vmedis codes: %w", err)
	}

	for _, d := range drugs {
		soldDrug := soldDrugs[d.VmedisCode]
		soldDrug.Drug = d
		soldDrugs[d.VmedisCode] = soldDrug
	}

	if withSaleLines {
		if err := s.addSaleLines(ctx, from, to, soldDrugs); err != nil {
			return nil, err
		}

		// A drug only returned has no sale line in the range to name it.
		for code, d := range soldDrugs {
			if d.SaleLine != nil && len(d.SaleLine.DrugNames) == 0 && returnedNames[code] != "" {
				d.SaleLine.DrugNames = []string{returnedNames[code]}
			}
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

// addSaleLines sets SaleLine for the sold drugs, by drug code, that weren't
// found in the drugs table.
func (s *Service) addSaleLines(ctx context.Context, from time.Time, to time.Time, soldDrugs map[string]SoldDrug) error {
	var missing []string
	for code, d := range soldDrugs {
		if code == "" || d.Drug.VmedisCode == "" {
			missing = append(missing, code)
		}
	}
	if len(missing) == 0 {
		return nil
	}

	names, err := s.db.GetSaleLineDrugNames(ctx, from, to, missing)
	if err != nil {
		return fmt.Errorf("get sale line drug names between %s - %s: %w", from, to, err)
	}

	for _, code := range missing {
		d := soldDrugs[code]
		d.SaleLine = &SoldDrugSaleLine{DrugCode: code, DrugNames: []string{}}
		d.SaleLine.DrugNames = append(d.SaleLine.DrugNames, names[code]...)
		soldDrugs[code] = d
	}

	return nil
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
func (s *Service) DumpSalesBetweenDatesFromVmedisToDB(ctx context.Context, startDate time.Time, endDate time.Time) (err error) {
	ctx, span := telemetry.StartSpan(ctx, "sale.Service.DumpSalesBetweenDatesFromVmedisToDB", telemetry.DateRange(startDate.Format(time.DateOnly), endDate.Format(time.DateOnly))...)
	defer telemetry.EndSpan(span, &err)

	telemetry.Printf(ctx, "Dumping sales between %s and %s from Vmedis to DB", startDate.Format(time.DateOnly), endDate.Format(time.DateOnly))

	vmedisSales, err := s.vmedis.GetAllSalesBetweenDates(ctx, startDate, endDate)
	if err != nil {
		return fmt.Errorf("get sales from vmedis: %w", err)
	}
	span.SetAttributes(attribute.Int("apotek.sales.count", len(vmedisSales)))

	return s.dumpSalesToDB(ctx, vmedisSales)
}

func (s *Service) dumpSalesToDB(ctx context.Context, vmedisSales []vmedisv2.Sale) (err error) {
	ctx, span := telemetry.StartSpan(ctx, "sale.Service.dumpSalesToDB", attribute.Int("apotek.sales.count", len(vmedisSales)))
	defer telemetry.EndSpan(span, &err)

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

	span.SetAttributes(attribute.Int("apotek.sales.batches", totalBatches), attribute.Int("apotek.drug_refreshes.count", len(refreshes)))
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

func (s *Service) DumpTodaySalesStatisticsFromVmedisToDB(ctx context.Context) (err error) {
	ctx, span := telemetry.StartSpan(ctx, "sale.Service.DumpTodaySalesStatisticsFromVmedisToDB")
	defer telemetry.EndSpan(span, &err)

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

func (s *Service) getTodaySalesStatisticsFromVmedis(ctx context.Context) (_ Statistics, err error) {
	now := time.Now()
	ctx, span := telemetry.StartSpan(ctx, "sale.Service.getTodaySalesStatisticsFromVmedis", attribute.String("apotek.date", now.Format(time.DateOnly)))
	defer telemetry.EndSpan(span, &err)

	vmedisStats, err := s.vmedis.GetSalesStatistics(ctx, now, now)
	if err != nil {
		return Statistics{}, err
	}

	return FromVmedisSalesStatistics(now, vmedisStats), nil
}

// WithLastDumps gives the service the store of the dumps' last successes and
// on-demand runs, which the on-demand sales dump needs.
func (s *Service) WithLastDumps(lastDumps *dumpstatus.Store) *Service {
	s.lastDumps = lastDumps
	return s
}

// StartSalesDump dumps the sales from from to until (dates) from Vmedis in
// the background, so the sales of those dates can be refreshed without
// waiting for the scheduled dump. Only one run goes at a time: a call while a
// run covering these dates goes on joins it, and one while a run over other
// dates goes on fails with dumpstatus.ErrRunConflict. The caller polls
// SalesDumpStatus until it isn't running (see dumpstatus.Store.StartRun).
func (s *Service) StartSalesDump(ctx context.Context, from time.Time, until time.Time) (_ dumpstatus.RunStatus, err error) {
	ctx, span := telemetry.StartSpan(ctx, "sale.Service.StartSalesDump", telemetry.DateRange(from.Format(time.DateOnly), until.Format(time.DateOnly))...)
	defer telemetry.EndSpan(span, &err)

	return s.lastDumps.StartRun(ctx, dumpstatus.Sales, from, until, s.dumpSalesOnRequest)
}

// SalesDumpStatus reports the on-demand sales dump: the running run, the
// last finished one and when the sales were last dumped.
func (s *Service) SalesDumpStatus(ctx context.Context) (_ dumpstatus.RunStatus, err error) {
	ctx, span := telemetry.StartSpan(ctx, "sale.Service.SalesDumpStatus")
	defer telemetry.EndSpan(span, &err)

	return s.lastDumps.RunStatus(ctx, dumpstatus.Sales)
}

// StopSalesDump asks the running on-demand sales dump to stop.
func (s *Service) StopSalesDump(ctx context.Context) (_ dumpstatus.RunStatus, err error) {
	ctx, span := telemetry.StartSpan(ctx, "sale.Service.StopSalesDump")
	defer telemetry.EndSpan(span, &err)

	return s.lastDumps.StopRun(ctx, dumpstatus.Sales)
}

// dumpSalesOnRequest dumps the sales of the dates, then, when they include
// today, today's statistics. The statistics are cheap and only refreshed
// along: their failure doesn't fail the run, whose point is the sales.
func (s *Service) dumpSalesOnRequest(ctx context.Context, from time.Time, until time.Time) (err error) {
	ctx, span := telemetry.StartSpan(ctx, "sale.Service.dumpSalesOnRequest", telemetry.DateRange(from.Format(time.DateOnly), until.Format(time.DateOnly))...)
	defer telemetry.EndSpan(span, &err)

	if s.dumpSales != nil {
		return s.dumpSales(ctx, from, until)
	}

	if err := s.DumpSalesBetweenDatesFromVmedisToDB(ctx, from, until); err != nil {
		return fmt.Errorf("dump sales: %w", err)
	}

	if !until.Before(time2.BeginningOfToday()) {
		if err := s.DumpTodaySalesStatisticsFromVmedisToDB(ctx); err != nil {
			telemetry.Printf(ctx, "Failed to dump today's sales statistics: %s", err)
		}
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
