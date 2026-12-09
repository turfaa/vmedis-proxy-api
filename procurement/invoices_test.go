package procurement_test

import (
	"net/url"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/auth"
	"github.com/turfaa/vmedis-proxy-api/cui"
	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/procurement"
)

func invoiceProcurement(invoiceNumber, invoiceDate, inputAt, supplier, paymentType, account, operator string, total float64, units ...models.ProcurementUnit) models.Procurement {
	p := newProcurement(invoiceNumber, invoiceDate, supplier, total)
	input, err := time.ParseInLocation("2006-01-02 15:04", inputAt, time.Local)
	if err != nil {
		panic(err)
	}
	p.InputDate = input
	p.PaymentType = paymentType
	p.PaymentAccount = account
	p.Operator = operator
	p.Warehouse = "GUDANG UTAMA"
	p.ProcurementUnits = units
	return p
}

func procurementUnit(invoiceNumber string, id int, drugCode string, amount float64, unit string, basePrice float64, total float64) models.ProcurementUnit {
	return models.ProcurementUnit{
		InvoiceNumber:   invoiceNumber,
		IDInProcurement: id,
		DrugCode:        drugCode,
		DrugName:        "Drug " + drugCode,
		Amount:          amount,
		Unit:            unit,
		UnitBasePrice:   basePrice,
		Total:           total,
	}
}

func procurementInvoiceFixtures() []models.Procurement {
	return []models.Procurement{
		invoiceProcurement("A-1", "2026-12-01", "2026-12-01 09:00", "PBF Alpha", "TUNAI", "Kas", "adi", 1_000_000,
			procurementUnit("A-1", 1, "PCT500", 10, "Box", 100_000, 1_000_000)),
		invoiceProcurement("A-2", "2026-12-03", "2026-12-04 10:00", "PBF Alpha", "HUTANG", "", "adi", 2_000_000,
			procurementUnit("A-2", 1, "AMX500", 20, "Box", 100_000, 2_000_000)),
		invoiceProcurement("B-1", "2026-12-05", "2026-12-05 11:00", "PBF Beta", "KONSINYASI", "", "budi", 500_000,
			procurementUnit("B-1", 1, "MNY60", 20, "Botol", 25_000, 500_000)),
		invoiceProcurement("B/2", "2026-12-05", "2026-12-06 08:00", "PBF Beta", "HUTANG", "", "budi", 300_000,
			procurementUnit("B/2", 1, "PCT500", 3, "Box", 100_000, 300_000)),
		// Outside of the tested range.
		invoiceProcurement("C-1", "2026-11-30", "2026-12-01 08:00", "PBF Gamma", "TUNAI", "Kas", "adi", 9_000_000),
	}
}

func setupInvoiceRouter(t *testing.T, procurements []models.Procurement, role auth.Role) *gin.Engine {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open database: %s", err)
	}
	if err := db.AutoMigrate(&models.Procurement{}, &models.ProcurementUnit{}); err != nil {
		t.Fatalf("migrate database: %s", err)
	}
	if len(procurements) > 0 {
		if err := db.Create(&procurements).Error; err != nil {
			t.Fatalf("seed procurements: %s", err)
		}
	}

	handler := procurement.NewApiHandler(procurement.NewService(db, nil, nil, nil, nil))

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) { auth.SetGinContext(c, auth.User{Role: role}) })

	// Mirrors the route registration in proxy/api.go, without the cache.
	router.GET("/procurements/invoices", auth.AllowedRoles(auth.RoleAdmin), handler.GetInvoices)
	router.GET("/procurements/invoices/*invoice_number", auth.AllowedRoles(auth.RoleAdmin), handler.GetInvoice)

	return router
}

func getProcurementInvoiceList(t *testing.T, router *gin.Engine, query string) cui.FilteredList {
	t.Helper()

	code, body := do(router, "GET", "/procurements/invoices?from=2026-12-01&until=2026-12-31"+query)
	if code != 200 {
		t.Fatalf("procurement invoices%s: got code %d, body %s", query, code, body)
	}

	return unmarshal[cui.FilteredList](t, body)
}

func rowIDs(list cui.FilteredList) []string {
	ids := make([]string, len(list.Table.Rows))
	for i, row := range list.Table.Rows {
		ids[i] = row.ID
	}
	return ids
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

// TestGetProcurementInvoices checks the list of a month: latest invoice date
// first, the columns, and the Tunai / Hutang / Konsinyasi split.
func TestGetProcurementInvoices(t *testing.T) {
	router := setupInvoiceRouter(t, procurementInvoiceFixtures(), auth.RoleAdmin)

	list := getProcurementInvoiceList(t, router, "")

	// Same invoice date: the later input first.
	assertStrings(t, "invoice order", rowIDs(list), []string{"B/2", "B-1", "A-2", "A-1"})

	assertStrings(t, "row A-1", list.Table.Rows[3].Columns, []string{
		"01 Des 2026", "A-1", "PBF Alpha", "TUNAI", "Kas", "adi", "01 Des 2026 09:00", "1", "Rp 1.000.000",
	})
	assertStrings(t, "footer", list.Table.Footer, []string{"Total", "4 faktur", "", "", "", "", "", "", "Rp 3.800.000"})

	want := []cui.Stat{
		{Label: "Total Pembelian", Value: "Rp 3.800.000", Sub: "4 faktur"},
		{Label: "Tunai", Value: "Rp 1.000.000", Sub: "1 faktur"},
		{Label: "Hutang", Value: "Rp 2.300.000", Sub: "2 faktur"},
		{Label: "Konsinyasi", Value: "Rp 500.000", Sub: "1 faktur"},
	}
	for i := range want {
		if list.Summary[i] != want[i] {
			t.Errorf("stat %d: got %+v, want %+v", i, list.Summary[i], want[i])
		}
	}
}

// TestGetProcurementInvoicesFilters checks that each filter and the search
// narrow the list, and that the totals cover exactly the matching invoices.
func TestGetProcurementInvoicesFilters(t *testing.T) {
	router := setupInvoiceRouter(t, procurementInvoiceFixtures(), auth.RoleAdmin)

	tests := []struct {
		name  string
		query url.Values
		want  []string
		total string
	}{
		{"supplier", url.Values{"supplier": {"PBF Beta"}}, []string{"B/2", "B-1"}, "Rp 800.000"},
		{"payment type", url.Values{"paymentType": {"HUTANG"}}, []string{"B/2", "A-2"}, "Rp 2.300.000"},
		{"supplier and payment type", url.Values{"supplier": {"PBF Beta"}, "paymentType": {"HUTANG"}}, []string{"B/2"}, "Rp 300.000"},
		{"account", url.Values{"account": {"Kas"}}, []string{"A-1"}, "Rp 1.000.000"},
		{"operator", url.Values{"operator": {"budi"}}, []string{"B/2", "B-1"}, "Rp 800.000"},
		{"search invoice number", url.Values{"q": {"a-2"}}, []string{"A-2"}, "Rp 2.000.000"},
		{"search supplier", url.Values{"q": {"alpha"}}, []string{"A-2", "A-1"}, "Rp 3.000.000"},
		{"search drug name", url.Values{"q": {"Drug PCT"}}, []string{"B/2", "A-1"}, "Rp 1.300.000"},
		{"search drug code", url.Values{"q": {"mny60"}}, []string{"B-1"}, "Rp 500.000"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			list := getProcurementInvoiceList(t, router, "&"+tt.query.Encode())

			assertStrings(t, "invoices", rowIDs(list), tt.want)
			if list.Summary[0].Value != tt.total || list.Table.Footer[8] != tt.total {
				t.Errorf("total: summary %q, footer %q, want %q", list.Summary[0].Value, list.Table.Footer[8], tt.total)
			}
			if list.Pagination.Total != int64(len(tt.want)) {
				t.Errorf("pagination total: got %d, want %d", list.Pagination.Total, len(tt.want))
			}
		})
	}
}

// TestGetProcurementInvoice checks the detail of one invoice, including one
// whose number has a slash, and that the breakdown adds up to the total.
func TestGetProcurementInvoice(t *testing.T) {
	unit := procurementUnit("INV/12/7", 1, "PCT500", 10, "Box", 100_000, 970_000)
	unit.DiscountPercentage = 2
	unit.DiscountTwoPercentage = 1
	unit.BatchNumber = "B123"
	unit.ExpiryDate = time.Date(2028, 6, 1, 0, 0, 0, 0, time.Local)

	p := invoiceProcurement("INV/12/7", "2026-12-05", "2026-12-06 08:00", "PBF Beta", "HUTANG", "", "budi", 1_064_000, unit)
	p.DiscountPercentage = 1
	p.DiscountAmount = 9_700
	p.TaxPercentage = 11
	p.TaxAmount = 105_633
	p.MiscellaneousCost = 0

	router := setupInvoiceRouter(t, []models.Procurement{p}, auth.RoleAdmin)

	code, body := do(router, "GET", "/procurements/invoices/INV/12/7")
	if code != 200 {
		t.Fatalf("procurement invoice: got code %d, body %s", code, body)
	}

	record := unmarshal[cui.Record](t, body)
	if record.ID != "INV/12/7" || record.Date != "2026-12-05" {
		t.Errorf("record: got id %q, date %q", record.ID, record.Date)
	}

	assertStrings(t, "line", record.Items.Rows[0].Columns, []string{
		"Drug PCT500 (PCT500)", "B123 · ED 01 Jun 2028", "10 Box", "Rp 100.000", "2% / 1% / 0%", "Rp 970.000",
	})

	var totals []string
	for _, total := range record.Totals {
		totals = append(totals, total.Label+": "+total.Value)
	}
	assertStrings(t, "totals", totals, []string{
		"Subtotal obat: Rp 970.000",
		"Diskon faktur (1%): -Rp 9.700",
		"Pajak (11%): Rp 105.633",
		"Biaya lain-lain: Rp 0",
		"Selisih (pembulatan): -Rp 1.933",
		"Total Faktur: Rp 1.064.000",
	})

	if code, _ := do(router, "GET", "/procurements/invoices/NOPE"); code != 404 {
		t.Errorf("unknown invoice: got code %d, want 404", code)
	}
}

// TestProcurementInvoicesAdminOnly checks that only admins can read invoices.
func TestProcurementInvoicesAdminOnly(t *testing.T) {
	for _, role := range []auth.Role{auth.RoleStaff, auth.RoleReseller, auth.RoleGuest} {
		router := setupInvoiceRouter(t, procurementInvoiceFixtures(), role)

		for _, path := range []string{"/procurements/invoices", "/procurements/invoices/A-1"} {
			if code, body := do(router, "GET", path); code != 403 {
				t.Errorf("%s as %s: got code %d, body %s", path, role, code, body)
			}
		}
	}
}
