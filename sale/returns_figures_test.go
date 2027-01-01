package sale_test

import (
	"context"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/auth"
	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/drug"
	"github.com/turfaa/vmedis-proxy-api/pkg2/apicontract"
	"github.com/turfaa/vmedis-proxy-api/sale"
)

// All names, numbers and amounts below are made up.

type namedDrugs struct{}

func (namedDrugs) GetDrugsByVmedisCodes(_ context.Context, codes []string) ([]drug.Drug, error) {
	drugs := make([]drug.Drug, len(codes))
	for i, code := range codes {
		drugs[i] = drug.Drug{VmedisCode: code, Name: "Drug " + code, Units: []drug.Unit{}, Stocks: []drug.Stock{}}
	}
	return drugs, nil
}

func at(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
	if err != nil {
		panic(err)
	}
	return t
}

// setupReturnFiguresRouter serves the v1 sales endpoints over
// invoiceFixtures, returnFixtures (each returned line linked to its sale
// line) and a few statistics pulls.
func setupReturnFiguresRouter(t *testing.T, since time.Time) *gin.Engine {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open database: %s", err)
	}
	if err := db.AutoMigrate(&models.Sale{}, &models.SaleUnit{}, &models.SaleReturn{}, &models.SaleReturnUnit{}, &models.SaleStatistics{}); err != nil {
		t.Fatalf("migrate database: %s", err)
	}

	sales := invoiceFixtures()
	for i := range sales {
		sales[i].VmedisID = i + 1
	}
	if err := db.Create(&sales).Error; err != nil {
		t.Fatalf("seed sales: %s", err)
	}

	lineOne := 1
	returns := returnFixtures()
	for i := range returns {
		for j := range returns[i].Units {
			returns[i].Units[j].SaleIDInSale = &lineOne
		}
	}
	// A returned line linked to no sale line counts in the drug's returns,
	// not in a sale line's.
	returns[2].Units = append(returns[2].Units, models.SaleReturnUnit{
		VmedisID: 732, SaleReturnVmedisID: 73, DrugCode: "ONLYRET", DrugName: "Returned only", Amount: 1, Unit: "Botol", UnitPrice: 5_000, Total: 5_000,
	})
	returns[2].Total += 5_000
	if err := db.Create(&returns).Error; err != nil {
		t.Fatalf("seed returns: %s", err)
	}

	stats := []models.SaleStatistics{
		{PulledAt: at("2026-12-10 08:00"), TotalSales: 50_000, NumberOfSales: 2},
		{PulledAt: at("2026-12-10 10:00"), TotalSales: 80_000, NumberOfSales: 3},
		{PulledAt: at("2026-12-11 20:00"), TotalSales: 10_000, NumberOfSales: 1},
	}
	if err := db.Create(&stats).Error; err != nil {
		t.Fatalf("seed statistics: %s", err)
	}

	handler := sale.NewApiHandler(sale.NewService(db, nil, namedDrugs{}, nil).WithSaleReturnsSince(since))

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(apicontract.Middleware(t, "/api/v1"))
	router.Use(func(c *gin.Context) { auth.SetGinContext(c, auth.User{Role: auth.RoleStaff}) })

	// Mirrors the route registration in proxy/api.go, without the cache.
	router.GET("/sales/drugs", handler.GetSoldDrugs)
	router.GET("/sales/statistics", handler.GetSalesStatistics)
	lines := router.Group("/sales", auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff))
	lines.GET("/units/lookup", handler.LookupSaleLines)

	return router
}

type returnFigure struct {
	total *float64
	count *int
}

func figure(total float64, count int) returnFigure { return returnFigure{&total, &count} }

func assertFigure(t *testing.T, what string, total *float64, count *int, want returnFigure) {
	t.Helper()

	switch {
	case want.total == nil:
		if total != nil || count != nil {
			t.Errorf("%s: got %v / %v, want null", what, total, count)
		}
	case total == nil || count == nil:
		t.Errorf("%s: got null, want %v / %d", what, *want.total, *want.count)
	case *total != *want.total || *count != *want.count:
		t.Errorf("%s: got %v / %d, want %v / %d", what, *total, *count, *want.total, *want.count)
	}
}

// TestSalesStatisticsWithReturns checks that a point of the history counts
// the returns of its day made up to its pull, a point of the daily history
// all of its day's, and that days before the coverage date are null.
func TestSalesStatisticsWithReturns(t *testing.T) {
	router := setupReturnFiguresRouter(t, returnsCoveredSince)
	res := get[sale.StatisticsResponse](t, router, "/sales/statistics?from=2026-12-10&until=2026-12-11")

	if len(res.History) != 3 || len(res.DailyHistory) != 2 {
		t.Fatalf("got %d points and %d days, want 3 and 2", len(res.History), len(res.DailyHistory))
	}
	// Return 72 (Rp20.000) at 12-10 09:00; return 73 (Rp25.000) at 12-11 09:00.
	assertFigure(t, "12-10 08:00", res.History[0].TotalReturns, res.History[0].NumberOfReturns, figure(0, 0))
	assertFigure(t, "12-10 10:00", res.History[1].TotalReturns, res.History[1].NumberOfReturns, figure(20_000, 1))
	assertFigure(t, "12-11 20:00", res.History[2].TotalReturns, res.History[2].NumberOfReturns, figure(25_000, 1))
	assertFigure(t, "day 12-10", res.DailyHistory[0].TotalReturns, res.DailyHistory[0].NumberOfReturns, figure(20_000, 1))
	assertFigure(t, "day 12-11", res.DailyHistory[1].TotalReturns, res.DailyHistory[1].NumberOfReturns, figure(25_000, 1))

	router = setupReturnFiguresRouter(t, at("2026-12-11 00:00"))
	res = get[sale.StatisticsResponse](t, router, "/sales/statistics?from=2026-12-10&until=2026-12-11")
	assertFigure(t, "day 12-10 before coverage", res.DailyHistory[0].TotalReturns, res.DailyHistory[0].NumberOfReturns, returnFigure{})
	assertFigure(t, "day 12-11 covered", res.DailyHistory[1].TotalReturns, res.DailyHistory[1].NumberOfReturns, figure(25_000, 1))
}

// TestSoldDrugsWithReturns checks the returns per drug: those made in the
// range whenever the drug was sold, a drug only returned listed too, and
// null before the coverage date.
func TestSoldDrugsWithReturns(t *testing.T) {
	router := setupReturnFiguresRouter(t, returnsCoveredSince)

	// 12-09: sold PCT500 (2 lines), AMX500 (2), MNY60 (1); returned PCT500.
	drugs := get[sale.SoldDrugsResponse](t, router, "/sales/drugs?date=2026-12-09").Drugs
	got := map[string]sale.SoldDrug{}
	for _, d := range drugs {
		got[d.Drug.VmedisCode] = d
	}
	if len(got) != 3 {
		t.Fatalf("12-09: got %d drugs, want 3", len(got))
	}
	assertFigure(t, "PCT500 on 12-09", got["PCT500"].ReturnAmount, got["PCT500"].ReturnOccurrences, figure(20_000, 1))
	assertFigure(t, "AMX500 on 12-09", got["AMX500"].ReturnAmount, got["AMX500"].ReturnOccurrences, figure(0, 0))

	// 12-10 to 12-11: nothing sold; AMX500 returned twice and ONLYRET once.
	drugs = get[sale.SoldDrugsResponse](t, router, "/sales/drugs?from=2026-12-10&until=2026-12-11&saleLineNames=true").Drugs
	got = map[string]sale.SoldDrug{}
	for _, d := range drugs {
		got[d.Drug.VmedisCode] = d
	}
	if len(got) != 2 || got["AMX500"].Occurrences != 0 || got["AMX500"].TotalAmount != 0 {
		t.Fatalf("12-10 to 12-11: got %+v, want AMX500 and ONLYRET with nothing sold", drugs)
	}
	assertFigure(t, "AMX500 returned", got["AMX500"].ReturnAmount, got["AMX500"].ReturnOccurrences, figure(40_000, 2))
	assertFigure(t, "ONLYRET returned", got["ONLYRET"].ReturnAmount, got["ONLYRET"].ReturnOccurrences, figure(5_000, 1))

	router = setupReturnFiguresRouter(t, at("2026-12-10 00:00"))
	drugs = get[sale.SoldDrugsResponse](t, router, "/sales/drugs?date=2026-12-09").Drugs
	for _, d := range drugs {
		assertFigure(t, d.Drug.VmedisCode+" before coverage", d.ReturnAmount, d.ReturnOccurrences, returnFigure{})
	}
}

// TestSaleLinesWithReturns checks how much of each sale line was returned,
// over all its returns, and null for a sale before the coverage date.
func TestSaleLinesWithReturns(t *testing.T) {
	router := setupReturnFiguresRouter(t, returnsCoveredSince)

	lines := get[sale.SaleLinesResponse](t, router, "/sales/units/lookup?line=1:PJ1&line=1:PJ4&line=1:PJ3").Lines
	got := map[string]sale.SaleLine{}
	for _, l := range lines {
		got[l.InvoiceNumber] = l
	}
	check := func(invoice string, amount, total float64) {
		t.Helper()
		l := got[invoice]
		if l.ReturnedAmount == nil || l.ReturnedTotal == nil || *l.ReturnedAmount != amount || *l.ReturnedTotal != total {
			t.Errorf("%s: got %v / %v, want %v / %v", invoice, l.ReturnedAmount, l.ReturnedTotal, amount, total)
		}
	}
	check("PJ1", 2, 20_000)
	check("PJ4", 2, 40_000) // two returns, on two days
	check("PJ3", 0, 0)

	router = setupReturnFiguresRouter(t, at("2026-12-10 00:00"))
	lines = get[sale.SaleLinesResponse](t, router, "/sales/units/lookup?line=1:PJ1").Lines
	if len(lines) != 1 || lines[0].ReturnedAmount != nil || lines[0].ReturnedTotal != nil {
		t.Errorf("before coverage: got %+v, want null returns", lines)
	}
}
