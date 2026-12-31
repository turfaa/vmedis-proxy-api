package sale_test

import (
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/auth"
	"github.com/turfaa/vmedis-proxy-api/cui"
	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/pkg2/apicontract"
	"github.com/turfaa/vmedis-proxy-api/sale"
)

// All names, numbers and amounts below are made up.

func saleReturn(vmedisID, saleVmedisID int, invoiceNumber, at, cashier, refund string, units ...models.SaleReturnUnit) models.SaleReturn {
	returnedAt, err := time.ParseInLocation("2006-01-02 15:04", at, time.Local)
	if err != nil {
		panic(err)
	}

	var total float64
	for i := range units {
		units[i].SaleReturnVmedisID = vmedisID
		total += units[i].Total
	}

	return models.SaleReturn{
		VmedisID:      vmedisID,
		SaleVmedisID:  saleVmedisID,
		InvoiceNumber: invoiceNumber,
		ReturnedAt:    returnedAt,
		Shift:         returnedAt.Format("20060102") + "-SORE-" + cashier,
		Cashier:       cashier,
		PatientName:   "Pasien Contoh",
		SalePayment:   "TUNAI",
		RefundPayment: refund,
		Total:         total,
		Units:         units,
	}
}

func saleReturnUnit(vmedisID int, drugCode string, amount, price float64) models.SaleReturnUnit {
	return models.SaleReturnUnit{VmedisID: vmedisID, DrugCode: drugCode, DrugName: "Drug " + drugCode, Amount: amount, Unit: "Strip", UnitPrice: price, Total: amount * price}
}

// returnFixtures are returns of invoiceFixtures' sales (with Vmedis ids 1 to
// 5 in that order): PJ1 returned in full on its day, PJ4 partly the next day
// and again two days later.
func returnFixtures() []models.SaleReturn {
	return []models.SaleReturn{
		saleReturn(71, 1, "PJ1", "2026-12-09 18:00", "citra", "TUNAI", saleReturnUnit(711, "PCT500", 2, 10_000)),
		saleReturn(72, 4, "PJ4", "2026-12-10 09:00", "andi", "DEBIT", saleReturnUnit(721, "AMX500", 1, 20_000)),
		saleReturn(73, 4, "PJ4", "2026-12-11 09:00", "andi", "TUNAI", saleReturnUnit(731, "AMX500", 1, 20_000)),
	}
}

func setupReturnsRouter(t *testing.T, role auth.Role, since time.Time) *gin.Engine {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open database: %s", err)
	}
	if err := db.AutoMigrate(&models.Sale{}, &models.SaleUnit{}, &models.SaleReturn{}, &models.SaleReturnUnit{}); err != nil {
		t.Fatalf("migrate database: %s", err)
	}

	sales := invoiceFixtures()
	for i := range sales {
		sales[i].VmedisID = i + 1
	}
	if err := db.Create(&sales).Error; err != nil {
		t.Fatalf("seed sales: %s", err)
	}
	returns := returnFixtures()
	if err := db.Create(&returns).Error; err != nil {
		t.Fatalf("seed returns: %s", err)
	}

	handler := sale.NewApiHandler(sale.NewService(db, nil, nil, nil).WithSaleReturnsSince(since))

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(apicontract.Middleware(t, "/api/v2"))
	router.Use(func(c *gin.Context) { auth.SetGinContext(c, auth.User{Role: role}) })

	// Mirrors the route registration in proxy/api.go, without the cache.
	router.GET("/sales/invoices", auth.AllowedRoles(auth.RoleAdmin), handler.GetInvoices)
	router.GET("/sales/invoices/*invoice_number", auth.AllowedRoles(auth.RoleAdmin), handler.GetInvoice)
	router.GET("/sales/returns", auth.AllowedRoles(auth.RoleAdmin), handler.GetReturns)
	router.GET("/sales/returns/:id", auth.AllowedRoles(auth.RoleAdmin), handler.GetReturn)

	return router
}

var returnsCoveredSince = time.Date(2026, 1, 1, 0, 0, 0, 0, time.Local)

func get[T any](t *testing.T, router *gin.Engine, path string) T {
	t.Helper()

	code, body := do(router, "GET", path)
	if code != 200 {
		t.Fatalf("GET %s: got code %d, body %s", path, code, body)
	}
	return unmarshal[T](t, body)
}

// TestGetSaleReturns checks the return list: returns counted on the day they
// were made, with their sale's date, and the totals by refund.
func TestGetSaleReturns(t *testing.T) {
	router := setupReturnsRouter(t, auth.RoleAdmin, returnsCoveredSince)

	list := get[cui.FilteredList](t, router, "/sales/returns?from=2026-12-09&until=2026-12-11")

	assertStrings(t, "return order", invoiceNumbers(list), []string{"73", "72", "71"})
	assertStrings(t, "row 72", list.Table.Rows[1].Columns, []string{
		"10 Des 2026 09:00", "PJ4", "09 Des 2026 16:45", "SORE", "andi", "Pasien Contoh", "DEBIT", "1", "Rp 20.000",
	})
	assertStats(t, list.Summary, []cui.Stat{
		{Label: "Total Retur", Value: "Rp 60.000", Sub: "3 retur"},
		{Label: "Dikembalikan Tunai", Value: "Rp 40.000", Sub: "2 retur"},
		{Label: "Dikembalikan Non-tunai", Value: "Rp 20.000", Sub: "1 retur"},
	})
	if list.CoveredSince == nil || *list.CoveredSince != "2026-01-01" {
		t.Errorf("coveredSince = %v, want 2026-01-01", list.CoveredSince)
	}

	// The day after PJ4's sale holds only the first of its returns.
	day := get[cui.FilteredList](t, router, "/sales/returns?from=2026-12-10&until=2026-12-10")
	assertStrings(t, "returns of 10 Dec", invoiceNumbers(day), []string{"72"})

	filtered := get[cui.FilteredList](t, router, "/sales/returns?from=2026-12-09&until=2026-12-11&payment=TUNAI&q=pj4")
	assertStrings(t, "cash returns of PJ4", invoiceNumbers(filtered), []string{"73"})
}

// TestGetSaleReturn checks one return's detail and its link to the sale.
func TestGetSaleReturn(t *testing.T) {
	router := setupReturnsRouter(t, auth.RoleAdmin, returnsCoveredSince)

	record := get[cui.Record](t, router, "/sales/returns/72")
	if record.Date != "2026-12-10" || len(record.Items.Rows) != 1 {
		t.Fatalf("record = %+v", record)
	}
	if len(record.Links) != 1 || record.Links[0].Kind != cui.LinkSaleInvoice || record.Links[0].ID != "PJ4" {
		t.Errorf("links = %+v, want the sale PJ4", record.Links)
	}
	if last := record.Totals[len(record.Totals)-1]; last.Label != "Total Retur" || last.Value != "Rp 20.000" {
		t.Errorf("last total = %+v", last)
	}

	for _, path := range []string{"/sales/returns/999", "/sales/returns/abc"} {
		if code, body := do(router, "GET", path); code != 404 {
			t.Errorf("GET %s: got %d %s, want 404", path, code, body)
		}
	}
}

// TestGetSaleInvoicesWithReturns checks the invoice list's return figures:
// returns made in the dates, net = sales − returns, and the marks on
// returned invoices whenever they were returned.
func TestGetSaleInvoicesWithReturns(t *testing.T) {
	router := setupReturnsRouter(t, auth.RoleAdmin, returnsCoveredSince)

	list := getInvoiceList(t, router, "")

	// On 9 Dec, sales are Rp 205.000 and only PJ1's return was made.
	if got := list.Summary[1]; got.Label != "Retur" || got.Value != "-Rp 20.000" || got.Sub != "1 retur" {
		t.Errorf("Retur card = %+v", got)
	}
	if got := list.Summary[2]; got.Label != "Penjualan Bersih" || got.Value != "Rp 185.000" {
		t.Errorf("Penjualan Bersih card = %+v", got)
	}

	badges := map[string][]cui.Badge{}
	for _, row := range list.Table.Rows {
		badges[row.ID] = row.Badges
	}
	if b := badges["PJ1"]; len(b) != 1 || b[0].Label != "Diretur semua" {
		t.Errorf("PJ1 badges = %+v, want Diretur semua", b)
	}
	// PJ4's returns were made on later days, and still mark it.
	if b := badges["PJ4"]; len(b) != 1 || b[0].Label != "Retur Rp 40.000" {
		t.Errorf("PJ4 badges = %+v, want Retur Rp 40.000", b)
	}
	if b := badges["PJ2"]; len(b) != 0 {
		t.Errorf("PJ2 badges = %+v, want none", b)
	}

	// The cashier filter matches the return's own cashier (citra), not the
	// sale's (andi).
	filtered := getInvoiceList(t, router, "&cashier=andi")
	if got := filtered.Summary[1]; got.Value != "Rp 0" {
		t.Errorf("Retur card for cashier andi = %+v, want Rp 0", got)
	}
}

// TestGetSaleInvoiceWithReturns checks the invoice detail lists its returns,
// made on later days, and the total after them.
func TestGetSaleInvoiceWithReturns(t *testing.T) {
	router := setupReturnsRouter(t, auth.RoleAdmin, returnsCoveredSince)

	record := get[cui.Record](t, router, "/sales/invoices/PJ4")
	if len(record.Returns) != 2 || record.Returns[0].ID != "72" || record.Returns[1].ID != "73" {
		t.Fatalf("returns = %+v, want 72 then 73", record.Returns)
	}

	n := len(record.Totals)
	if got := record.Totals[n-2]; got.Label != "Retur" || got.Value != "-Rp 40.000" {
		t.Errorf("Retur total = %+v", got)
	}
	if got := record.Totals[n-1]; got.Label != "Setelah retur" || got.Value != "Rp 60.000" {
		t.Errorf("Setelah retur total = %+v", got)
	}

	plain := get[cui.Record](t, router, "/sales/invoices/PJ2")
	if len(plain.Returns) != 0 || plain.Totals[len(plain.Totals)-1].Label != "Total Faktur" {
		t.Errorf("an invoice without returns changed: %+v", plain)
	}
}

// TestGetSaleInvoicesBeforeReturnsCoverage checks that return figures are
// unknown, not zero, for dates the returns weren't copied for.
func TestGetSaleInvoicesBeforeReturnsCoverage(t *testing.T) {
	router := setupReturnsRouter(t, auth.RoleAdmin, time.Date(2026, 12, 10, 0, 0, 0, 0, time.Local))

	list := getInvoiceList(t, router, "")
	if list.Summary[1].Value != "—" || list.Summary[2].Value != "—" {
		t.Errorf("cards before coverage = %+v, want —", list.Summary[1:3])
	}
}

// TestSaleReturnsAreAdminOnly checks staff can't read returns.
func TestSaleReturnsAreAdminOnly(t *testing.T) {
	router := setupReturnsRouter(t, auth.RoleStaff, returnsCoveredSince)

	for _, path := range []string{"/sales/returns", "/sales/returns/71"} {
		if code, _ := do(router, "GET", path); code != 403 {
			t.Errorf("GET %s as staff: got %d, want 403", path, code)
		}
	}
}
