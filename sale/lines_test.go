package sale_test

import (
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/auth"
	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/sale"
)

func discountedUnit(invoiceNumber string, idInSale int, drugCode string, amount, unitPrice, discount float64) models.SaleUnit {
	u := newSaleUnit(invoiceNumber, idInSale, drugCode, amount, "Strip", unitPrice, "Harga Jual 1", amount*unitPrice-discount)
	u.Discount = discount
	u.Batch = "B1 (ED : 2027-01-31)"
	return u
}

func saleLineFixtures() []models.Sale {
	return []models.Sale{
		invoiceSale("PJ10", "2026-12-09 07:10", "TUNAI", "", "kasir1", "Sales Satu", "", "", 16_000,
			discountedUnit("PJ10", 1, "PCT500", 2, 10_000, 4_000),
			newSaleUnit("PJ10", 2, "AMX500", 1, "Strip", 5_000, "Harga Jual 1", 5_000)),
		invoiceSale("PJ11", "2026-12-10 09:00", "QRIS", "", "kasir2", "", "", "", 9_000,
			discountedUnit("PJ11", 1, "MNY60", 1, 10_000, 1_000)),
		// Outside the searched range.
		invoiceSale("PJ12", "2026-11-01 09:00", "TUNAI", "", "kasir3", "Sales Lama", "", "", 9_000,
			discountedUnit("PJ12", 1, "PCT500", 1, 10_000, 1_000)),
	}
}

func setupSaleLineRouter(t *testing.T, role auth.Role) *gin.Engine {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open database: %s", err)
	}
	if err := db.AutoMigrate(&models.Sale{}, &models.SaleUnit{}); err != nil {
		t.Fatalf("migrate database: %s", err)
	}
	sales := saleLineFixtures()
	if err := db.Create(&sales).Error; err != nil {
		t.Fatalf("seed sales: %s", err)
	}

	handler := sale.NewApiHandler(sale.NewService(db, nil, nil, nil))

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(func(c *gin.Context) { auth.SetGinContext(c, auth.User{Role: role}) })

	// Mirrors the route registration in proxy/api.go.
	lines := router.Group("/sales", auth.AllowedRoles(auth.RoleAdmin, auth.RoleStaff))
	lines.GET("/units", handler.SearchSaleLines)
	lines.GET("/units/lookup", handler.LookupSaleLines)
	lines.GET("/accounts", handler.GetSalesAccounts)

	return router
}

func searchLines(t *testing.T, router *gin.Engine, query string) []sale.SaleLine {
	t.Helper()

	code, body := do(router, "GET", "/sales/units?"+query)
	if code != 200 {
		t.Fatalf("search sale lines %s: got code %d, body %s", query, code, body)
	}
	return unmarshal[sale.SaleLinesResponse](t, body).Lines
}

func lineKeys(lines []sale.SaleLine) []string {
	keys := make([]string, len(lines))
	for i, l := range lines {
		keys[i] = l.InvoiceNumber + "/" + string(rune('0'+l.IDInSale))
	}
	return keys
}

func TestSearchSaleLines(t *testing.T) {
	router := setupSaleLineRouter(t, auth.RoleStaff)

	all := searchLines(t, router, "from=2026-12-01&until=2026-12-31")
	assertStrings(t, "all lines", lineKeys(all), []string{"PJ11/1", "PJ10/1", "PJ10/2"})

	discounted := searchLines(t, router, "from=2026-12-01&until=2026-12-31&discounted=true")
	assertStrings(t, "discounted lines", lineKeys(discounted), []string{"PJ11/1", "PJ10/1"})

	line := discounted[1]
	if line.Salesman != "Sales Satu" || line.Cashier != "kasir1" || line.Discount != 4_000 ||
		line.UnitPrice != 10_000 || line.Amount != 2 || line.Batch != "B1 (ED : 2027-01-31)" || line.DrugName != "Drug PCT500" {
		t.Fatalf("unexpected line: %+v", line)
	}

	byDrug := searchLines(t, router, "from=2026-12-01&until=2026-12-31&q=drug%20mny")
	assertStrings(t, "lines by drug name", lineKeys(byDrug), []string{"PJ11/1"})

	byInvoice := searchLines(t, router, "from=2026-12-01&until=2026-12-31&q=pj10&discounted=true")
	assertStrings(t, "lines by invoice", lineKeys(byInvoice), []string{"PJ10/1"})

	limited := searchLines(t, router, "from=2026-12-01&until=2026-12-31&limit=1")
	assertStrings(t, "limited lines", lineKeys(limited), []string{"PJ11/1"})
}

func TestSearchSaleLinesRejectsBadRequests(t *testing.T) {
	router := setupSaleLineRouter(t, auth.RoleAdmin)

	for _, query := range []string{
		"from=2026-11-01&until=2026-12-31",
		"from=2026-12-10&until=2026-12-01",
		"from=2026-12-01&until=2026-12-31&limit=0",
		"from=2026-12-01&until=2026-12-31&limit=201",
		"from=2026-12-01&until=2026-12-31&discounted=maybe",
	} {
		if code, body := do(router, "GET", "/sales/units?"+query); code != 400 {
			t.Errorf("%s: got code %d, body %s, want 400", query, code, body)
		}
	}
}

func TestSaleLinesNeedAdminOrStaff(t *testing.T) {
	for _, role := range []auth.Role{auth.RoleReseller, auth.RoleGuest} {
		router := setupSaleLineRouter(t, role)
		for _, path := range []string{"/sales/units", "/sales/units/lookup?line=1:PJ10", "/sales/accounts"} {
			if code, _ := do(router, "GET", path); code != 401 && code != 403 {
				t.Errorf("%s as %s: got code %d, want 401 or 403", path, role, code)
			}
		}
	}
}

func TestLookupSaleLines(t *testing.T) {
	router := setupSaleLineRouter(t, auth.RoleStaff)

	code, body := do(router, "GET", "/sales/units/lookup?line=1:PJ10&line=1:PJ11&line=9:PJ10&line=1:NOPE")
	if code != 200 {
		t.Fatalf("lookup: got code %d, body %s", code, body)
	}

	lines := unmarshal[sale.SaleLinesResponse](t, body).Lines
	if len(lines) != 2 {
		t.Fatalf("lookup: want the 2 lines that exist, got %+v", lines)
	}
	for _, l := range lines {
		if l.IDInSale != 1 || (l.InvoiceNumber != "PJ10" && l.InvoiceNumber != "PJ11") {
			t.Fatalf("lookup: unexpected line %+v", l)
		}
	}

	for _, query := range []string{"", "?line=PJ10", "?line=x:PJ10", "?line=1:"} {
		if code, body := do(router, "GET", "/sales/units/lookup"+query); code != 400 {
			t.Errorf("lookup %q: got code %d, body %s, want 400", query, code, body)
		}
	}
}

func TestGetSalesAccounts(t *testing.T) {
	router := setupSaleLineRouter(t, auth.RoleAdmin)

	code, body := do(router, "GET", "/sales/accounts?since=2026-12-01")
	if code != 200 {
		t.Fatalf("accounts: got code %d, body %s", code, body)
	}

	accounts := unmarshal[sale.SalesAccounts](t, body)
	assertStrings(t, "salesmen", accounts.Salesmen, []string{"Sales Satu"})
	assertStrings(t, "cashiers", accounts.Cashiers, []string{"kasir1", "kasir2"})
}
