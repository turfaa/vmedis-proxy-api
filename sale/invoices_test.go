package sale_test

import (
	"net/url"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/glebarez/sqlite"
	"github.com/turfaa/vmedis-proxy-api/pkg2/apicontract"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/auth"
	"github.com/turfaa/vmedis-proxy-api/cui"
	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/sale"
)

func invoiceSale(invoiceNumber, soldAt, payment, shift, cashier, salesman, patient, doctor string, total float64, units ...models.SaleUnit) models.Sale {
	s := newSale(invoiceNumber, soldAt, units...)
	s.Payment = payment
	s.Shift = shift
	s.Cashier = cashier
	s.Salesman = salesman
	s.PatientName = patient
	s.Doctor = doctor
	s.Total = total
	return s
}

func invoiceFixtures() []models.Sale {
	return []models.Sale{
		invoiceSale("PJ1", "2026-12-09 07:10", "TUNAI", "20261209-PAGI-andi", "andi", "Yola", "Budi Santoso", "dr. Ani", 20_000,
			newSaleUnit("PJ1", 1, "PCT500", 2, "Strip", 10_000, "Harga Jual 1", 20_000)),
		invoiceSale("PJ2", "2026-12-09 08:30", "QRIS", "20261209-PAGI-andi", "andi", "", "", "", 35_000,
			newSaleUnit("PJ2", 1, "AMX500", 1, "Strip", 15_000, "Harga Jual 1", 15_000),
			newSaleUnit("PJ2", 2, "PCT500", 2, "Strip", 10_000, "Harga Jual 1", 20_000)),
		invoiceSale("PJ3", "2026-12-09 15:00", "TUNAI", "20261209-SIANG-citra", "citra", "", "Siti", "", 50_000,
			newSaleUnit("PJ3", 1, "MNY60", 2, "Botol", 25_000, "Harga Jual 1", 50_000)),
		invoiceSale("PJ4", "2026-12-09 16:45", "DEBIT", "20261209-SIANG-citra", "citra", "Yola", "", "dr. Bambang", 100_000,
			newSaleUnit("PJ4", 1, "AMX500", 5, "Strip", 20_000, "Harga Jual 2", 100_000)),
		// Another day, outside the default range of the tests.
		invoiceSale("PJ5", "2026-12-08 10:00", "TUNAI", "20261208-PAGI-andi", "andi", "", "", "", 999_000,
			newSaleUnit("PJ5", 1, "PCT500", 1, "Strip", 999_000, "Harga Jual 1", 999_000)),
	}
}

func setupInvoiceRouter(t *testing.T, sales []models.Sale, role auth.Role) (*gin.Engine, *gorm.DB) {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open database: %s", err)
	}
	if err := db.AutoMigrate(&models.Sale{}, &models.SaleUnit{}, &models.SaleReturn{}, &models.SaleReturnUnit{}); err != nil {
		t.Fatalf("migrate database: %s", err)
	}
	if len(sales) > 0 {
		if err := db.Create(&sales).Error; err != nil {
			t.Fatalf("seed sales: %s", err)
		}
	}

	handler := sale.NewApiHandler(sale.NewService(db, nil, nil, nil))

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(apicontract.Middleware(t, "/api/v2"))
	router.Use(func(c *gin.Context) { auth.SetGinContext(c, auth.User{Role: role}) })

	// Mirrors the route registration in proxy/api.go, without the cache.
	router.GET("/sales/invoices", auth.AllowedRoles(auth.RoleAdmin), handler.GetInvoices)
	router.GET("/sales/invoices/*invoice_number", auth.AllowedRoles(auth.RoleAdmin), handler.GetInvoice)

	return router, db
}

func getInvoiceList(t *testing.T, router *gin.Engine, query string) cui.FilteredList {
	t.Helper()

	code, body := do(router, "GET", "/sales/invoices?from=2026-12-09&until=2026-12-09"+query)
	if code != 200 {
		t.Fatalf("sale invoices%s: got code %d, body %s", query, code, body)
	}

	return unmarshal[cui.FilteredList](t, body)
}

func invoiceNumbers(list cui.FilteredList) []string {
	numbers := make([]string, len(list.Table.Rows))
	for i, row := range list.Table.Rows {
		numbers[i] = row.ID
	}
	return numbers
}

func assertStrings(t *testing.T, what string, got []string, want []string) {
	t.Helper()

	if len(got) != len(want) {
		t.Fatalf("%s: got %q, want %q", what, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s: got %q, want %q", what, got, want)
		}
	}
}

// TestGetSaleInvoices checks the list of a day: newest first, the row
// columns, and that the summary and footer add up the listed invoices.
func TestGetSaleInvoices(t *testing.T) {
	router, _ := setupInvoiceRouter(t, invoiceFixtures(), auth.RoleAdmin)

	list := getInvoiceList(t, router, "")

	assertStrings(t, "invoice order", invoiceNumbers(list), []string{"PJ4", "PJ3", "PJ2", "PJ1"})

	if len(list.Table.Align) != len(list.Table.Header) || len(list.Table.Footer) != len(list.Table.Header) {
		t.Fatalf("align and footer must have a value per column: %+v", list.Table)
	}

	assertStrings(t, "row PJ1", list.Table.Rows[3].Columns, []string{
		"09 Des 2026 07:10", "PJ1", "PAGI", "andi", "Yola", "Budi Santoso", "dr. Ani", "TUNAI", "1", "Rp 20.000",
	})
	assertStrings(t, "row PJ2", list.Table.Rows[2].Columns, []string{
		"09 Des 2026 08:30", "PJ2", "PAGI", "andi", "—", "—", "—", "QRIS", "2", "Rp 35.000",
	})

	assertStrings(t, "footer", list.Table.Footer, []string{"Total", "4 faktur", "", "", "", "", "", "", "", "Rp 205.000"})

	assertStats(t, list.Summary, []cui.Stat{
		{Label: "Total Penjualan", Value: "Rp 205.000", Sub: "4 faktur"},
		{Label: "Retur", Value: "Rp 0", Sub: "0 retur"},
		{Label: "Penjualan Bersih", Value: "Rp 205.000", Sub: "penjualan − retur"},
		{Label: "Banyak Faktur", Value: "4", Sub: "rata-rata Rp 51.250 / faktur"},
		{Label: "Tunai", Value: "Rp 70.000", Sub: "2 faktur"},
		{Label: "Non-tunai", Value: "Rp 135.000", Sub: "2 faktur"},
		{Label: "Kartu (EDC + transfer)", Value: "Rp 0", Sub: "0 faktur"},
		{Label: "Kredit", Value: "Rp 0", Sub: "0 faktur"},
		{Label: "Non-tunai lainnya", Value: "Rp 135.000", Sub: "2 faktur"},
	})

	if list.Pagination != (cui.Pagination{Page: 1, PageSize: 50, Total: 4}) {
		t.Errorf("pagination: got %+v", list.Pagination)
	}

	// The options come from the whole day, the shift labelled by its parts.
	filters := map[string][]cui.Option{}
	for _, f := range list.Filters {
		filters[f.ID] = f.Options
	}
	assertStrings(t, "payment options", optionValues(filters["payment"]), []string{"DEBIT", "QRIS", "TUNAI"})
	assertStrings(t, "salesman options", optionValues(filters["salesman"]), []string{"Yola"})
	if got := filters["shift"]; len(got) != 2 || got[0] != (cui.Option{Value: "20261209-PAGI-andi", Label: "PAGI · andi · 09 Des 2026"}) {
		t.Errorf("shift options: got %+v", got)
	}
}

// TestGetSaleInvoicesNonCashBreakdown checks that the non-cash total is split
// into card and credit sales, without a card for other types when there are
// none, and that the split follows the filters.
func TestGetSaleInvoicesNonCashBreakdown(t *testing.T) {
	router, _ := setupInvoiceRouter(t, []models.Sale{
		invoiceSale("PJ1", "2026-12-09 07:10", "TUNAI", "", "andi", "", "", "", 20_000),
		invoiceSale("PJ2", "2026-12-09 08:30", "KARTU", "", "andi", "", "", "", 35_000),
		invoiceSale("PJ3", "2026-12-09 15:00", "KARTU", "", "citra", "", "", "", 50_000),
		invoiceSale("PJ4", "2026-12-09 16:45", "KREDIT", "", "citra", "", "", "", 100_000),
	}, auth.RoleAdmin)

	assertStats(t, getInvoiceList(t, router, "").Summary[4:], []cui.Stat{
		{Label: "Tunai", Value: "Rp 20.000", Sub: "1 faktur"},
		{Label: "Non-tunai", Value: "Rp 185.000", Sub: "3 faktur"},
		{Label: "Kartu (EDC + transfer)", Value: "Rp 85.000", Sub: "2 faktur"},
		{Label: "Kredit", Value: "Rp 100.000", Sub: "1 faktur"},
	})

	assertStats(t, getInvoiceList(t, router, "&cashier=andi").Summary[4:], []cui.Stat{
		{Label: "Tunai", Value: "Rp 20.000", Sub: "1 faktur"},
		{Label: "Non-tunai", Value: "Rp 35.000", Sub: "1 faktur"},
		{Label: "Kartu (EDC + transfer)", Value: "Rp 35.000", Sub: "1 faktur"},
		{Label: "Kredit", Value: "Rp 0", Sub: "0 faktur"},
	})
}

// TestGetSaleInvoicesFilters checks that each filter and the search narrow
// the list, and that the summary always covers exactly the matching invoices.
func TestGetSaleInvoicesFilters(t *testing.T) {
	router, _ := setupInvoiceRouter(t, invoiceFixtures(), auth.RoleAdmin)

	tests := []struct {
		name  string
		query url.Values
		want  []string
		total string
	}{
		{"payment", url.Values{"payment": {"TUNAI"}}, []string{"PJ3", "PJ1"}, "Rp 70.000"},
		{"payments", url.Values{"payment": {"TUNAI", "QRIS"}}, []string{"PJ3", "PJ2", "PJ1"}, "Rp 105.000"},
		{"shift", url.Values{"shift": {"20261209-PAGI-andi"}}, []string{"PJ2", "PJ1"}, "Rp 55.000"},
		{"shift and payment", url.Values{"shift": {"20261209-PAGI-andi"}, "payment": {"QRIS"}}, []string{"PJ2"}, "Rp 35.000"},
		{"cashier", url.Values{"cashier": {"citra"}}, []string{"PJ4", "PJ3"}, "Rp 150.000"},
		{"salesman", url.Values{"salesman": {"Yola"}}, []string{"PJ4", "PJ1"}, "Rp 120.000"},
		{"search invoice number", url.Values{"q": {"pj3"}}, []string{"PJ3"}, "Rp 50.000"},
		{"search patient", url.Values{"q": {"santoso"}}, []string{"PJ1"}, "Rp 20.000"},
		{"search doctor", url.Values{"q": {"BAMBANG"}}, []string{"PJ4"}, "Rp 100.000"},
		{"search drug name", url.Values{"q": {"drug amx"}}, []string{"PJ4", "PJ2"}, "Rp 135.000"},
		{"search drug code", url.Values{"q": {"mny60"}}, []string{"PJ3"}, "Rp 50.000"},
		{"search wildcard is literal", url.Values{"q": {"%"}}, []string{}, "Rp 0"},
		{"no match", url.Values{"payment": {"KREDIT"}}, []string{}, "Rp 0"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			list := getInvoiceList(t, router, "&"+tt.query.Encode())

			assertStrings(t, "invoices", invoiceNumbers(list), tt.want)

			if list.Summary[0].Value != tt.total || list.Table.Footer[len(list.Table.Footer)-1] != tt.total {
				t.Errorf("total: summary %q, footer %q, want %q", list.Summary[0].Value, list.Table.Footer[len(list.Table.Footer)-1], tt.total)
			}
			if list.Pagination.Total != int64(len(tt.want)) {
				t.Errorf("pagination total: got %d, want %d", list.Pagination.Total, len(tt.want))
			}
		})
	}
}

// TestGetSaleInvoicesPagination checks that pages split the list while the
// summary keeps covering every matching invoice.
func TestGetSaleInvoicesPagination(t *testing.T) {
	router, _ := setupInvoiceRouter(t, invoiceFixtures(), auth.RoleAdmin)

	first := getInvoiceList(t, router, "&pageSize=3")
	second := getInvoiceList(t, router, "&pageSize=3&page=2")

	assertStrings(t, "first page", invoiceNumbers(first), []string{"PJ4", "PJ3", "PJ2"})
	assertStrings(t, "second page", invoiceNumbers(second), []string{"PJ1"})

	for _, page := range []cui.FilteredList{first, second} {
		if page.Summary[0].Value != "Rp 205.000" || page.Pagination.Total != 4 {
			t.Errorf("each page must summarize all invoices: %+v %+v", page.Summary[0], page.Pagination)
		}
	}

	for _, query := range []string{"&page=0", "&pageSize=201", "&page=abc"} {
		if code, body := do(router, "GET", "/sales/invoices?from=2026-12-09"+query); code != 400 {
			t.Errorf("%s: got code %d, body %s", query, code, body)
		}
	}
}

// TestGetSaleInvoicesSort checks that the whole list, not only a page, can be
// sorted by time and by total either way, with the newest first among equal
// totals.
func TestGetSaleInvoicesSort(t *testing.T) {
	sales := append(invoiceFixtures(),
		invoiceSale("PJ6", "2026-12-09 18:00", "TUNAI", "20261209-SIANG-citra", "citra", "", "", "", 35_000))
	router, _ := setupInvoiceRouter(t, sales, auth.RoleAdmin)

	tests := []struct {
		query string
		want  []string
	}{
		{"", []string{"PJ6", "PJ4", "PJ3", "PJ2", "PJ1"}},
		{"&sort=total_desc", []string{"PJ4", "PJ3", "PJ6", "PJ2", "PJ1"}},
		{"&sort=total_asc", []string{"PJ1", "PJ6", "PJ2", "PJ3", "PJ4"}},
		{"&sort=total_desc&pageSize=3", []string{"PJ4", "PJ3", "PJ6"}},
		{"&sort=total_desc&pageSize=3&page=2", []string{"PJ2", "PJ1"}},
		{"&sort=total_asc&payment=TUNAI", []string{"PJ1", "PJ6", "PJ3"}},
		{"&sort=time_asc", []string{"PJ1", "PJ2", "PJ3", "PJ4", "PJ6"}},
		{"&sort=time_asc&pageSize=3&page=2", []string{"PJ4", "PJ6"}},
	}
	for _, tt := range tests {
		assertStrings(t, "invoices"+tt.query, invoiceNumbers(getInvoiceList(t, router, tt.query)), tt.want)
	}

	if code, body := do(router, "GET", "/sales/invoices?from=2026-12-09&sort=cashier"); code != 400 {
		t.Errorf("unknown sort: got code %d, body %s", code, body)
	}
}

// TestGetSaleInvoicesExcludesDeleted checks that a sale deleted in Vmedis
// (soft-deleted here) is neither listed nor counted.
func TestGetSaleInvoicesExcludesDeleted(t *testing.T) {
	router, db := setupInvoiceRouter(t, invoiceFixtures(), auth.RoleAdmin)

	if err := db.Where("invoice_number = ?", "PJ4").Delete(&models.Sale{}).Error; err != nil {
		t.Fatalf("delete sale: %s", err)
	}

	list := getInvoiceList(t, router, "")
	assertStrings(t, "invoices", invoiceNumbers(list), []string{"PJ3", "PJ2", "PJ1"})
	if list.Summary[0].Value != "Rp 105.000" {
		t.Errorf("total: got %q", list.Summary[0].Value)
	}

	if code, _ := do(router, "GET", "/sales/invoices/PJ4"); code != 404 {
		t.Errorf("deleted invoice detail: got code %d, want 404", code)
	}
}

// TestGetSaleInvoice checks the detail of one invoice, and that its total
// breakdown adds up to the invoice total.
func TestGetSaleInvoice(t *testing.T) {
	unit := newSaleUnit("PJ/12/1", 1, "OBT3", 2, "Ampul", 7_000, "Harga Jual 3", 16_500)
	unit.Tuslah = 2_000
	unit.Embalase = 500
	unit.Batch = "0489 (ED : 2028-06-01)"
	discounted := newSaleUnit("PJ/12/1", 2, "OBT2", 1, "Strip", 18_500, "Harga Jual 1", 17_700)
	discounted.Discount = 800

	// The invoice total is rounded up from the 34.200 its lines add up to.
	router, _ := setupInvoiceRouter(t, []models.Sale{
		invoiceSale("PJ/12/1", "2026-12-09 07:10", "TUNAI", "20261209-PAGI-andi", "andi", "Yola", "Budi", "", 34_500, unit, discounted),
	}, auth.RoleAdmin)

	code, body := do(router, "GET", "/sales/invoices/PJ/12/1")
	if code != 200 {
		t.Fatalf("sale invoice: got code %d, body %s", code, body)
	}

	record := unmarshal[cui.Record](t, body)
	if record.ID != "PJ/12/1" || record.Date != "2026-12-09" {
		t.Errorf("record: got id %q, date %q", record.ID, record.Date)
	}

	meta := map[string]string{}
	for _, m := range record.Meta {
		meta[m.Label] = m.Value
	}
	if meta["Shift"] != "PAGI" || meta["Kasir"] != "andi" || meta["Dokter"] != "—" || meta["Jenis Pembayaran"] != "TUNAI" {
		t.Errorf("meta: got %+v", record.Meta)
	}

	assertStrings(t, "first line", record.Items.Rows[0].Columns, []string{
		"Drug OBT3 (OBT3)", "0489 (ED : 2028-06-01)", "Harga Jual 3", "2 Ampul", "Rp 7.000", "Rp 0", "Rp 2.500", "Rp 16.500",
	})

	var totals []string
	for _, total := range record.Totals {
		totals = append(totals, total.Label+": "+total.Value)
	}
	assertStrings(t, "totals", totals, []string{
		"Subtotal obat: Rp 32.500",
		"Tuslah + Embalase: Rp 2.500",
		"Diskon: -Rp 800",
		"Lain-lain (pembulatan, diskon/biaya faktur): Rp 300",
		"Total Faktur: Rp 34.500",
	})
	if !record.Totals[len(record.Totals)-1].Emphasis {
		t.Errorf("the invoice total must be emphasized")
	}

	if code, _ := do(router, "GET", "/sales/invoices/NOPE"); code != 404 {
		t.Errorf("unknown invoice: got code %d, want 404", code)
	}
}

// TestSaleInvoicesAdminOnly checks that only admins can read invoices.
func TestSaleInvoicesAdminOnly(t *testing.T) {
	for _, role := range []auth.Role{auth.RoleStaff, auth.RoleReseller, auth.RoleGuest} {
		router, _ := setupInvoiceRouter(t, invoiceFixtures(), role)

		for _, path := range []string{"/sales/invoices?from=2026-12-09", "/sales/invoices/PJ1"} {
			if code, body := do(router, "GET", path); code != 403 {
				t.Errorf("%s as %s: got code %d, body %s", path, role, code, body)
			}
		}
	}
}

func assertStats(t *testing.T, got []cui.Stat, want []cui.Stat) {
	t.Helper()

	if len(got) != len(want) {
		t.Fatalf("stats: got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("stat %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func optionValues(options []cui.Option) []string {
	values := make([]string, len(options))
	for i, o := range options {
		values[i] = o.Value
	}
	return values
}

// TestGetSaleInvoiceWithoutDiscount checks that no discount shows as "Rp 0",
// not "-Rp 0".
func TestGetSaleInvoiceWithoutDiscount(t *testing.T) {
	router, _ := setupInvoiceRouter(t, invoiceFixtures(), auth.RoleAdmin)

	code, body := do(router, "GET", "/sales/invoices/PJ1")
	if code != 200 {
		t.Fatalf("sale invoice: got code %d, body %s", code, body)
	}

	for _, total := range unmarshal[cui.Record](t, body).Totals {
		if total.Label == "Diskon" && total.Value != "Rp 0" {
			t.Errorf("discount: got %q, want %q", total.Value, "Rp 0")
		}
	}
}
