package sale_test

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/auth"
	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
	"github.com/turfaa/vmedis-proxy-api/pkg2/apicontract"
	"github.com/turfaa/vmedis-proxy-api/sale"
)

func setupNetDailyRouter(t *testing.T, role auth.Role) (*gin.Engine, *gorm.DB, *dumpstatus.Store) {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open database: %s", err)
	}
	if err := db.AutoMigrate(&models.Sale{}, &models.SaleUnit{}, &models.SaleReturn{}, &models.SaleReturnUnit{}); err != nil {
		t.Fatalf("migrate database: %s", err)
	}

	store := dumpstatus.NewStore(redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()}))
	handler := sale.NewApiHandler(sale.NewService(db, nil, nil, nil).WithSaleReturnsSince(returnsCoveredSince)).WithLastDumps(store)

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(apicontract.Middleware(t, "/api/v1"))
	router.Use(func(c *gin.Context) { auth.SetGinContext(c, auth.User{Role: role}) })
	router.GET("/sales/net-daily", auth.AllowedRoles(auth.RoleAdmin), handler.GetNetDaily)

	return router, db, store
}

func netAt(value string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04:05", value, time.Local)
	if err != nil {
		panic(err)
	}
	return t
}

// TestGetNetDaily checks the days: split at midnight, returns on their own
// day, deleted rows left out, days without sales included.
func TestGetNetDaily(t *testing.T) {
	router, db, store := setupNetDailyRouter(t, auth.RoleAdmin)

	sales := []models.Sale{
		{VmedisID: 1, InvoiceNumber: "PJ1", SoldAt: netAt("2026-12-09 00:00:00"), Total: 0.1},
		{VmedisID: 2, InvoiceNumber: "PJ2", SoldAt: netAt("2026-12-09 23:59:59"), Total: 0.2},
		{VmedisID: 3, InvoiceNumber: "PJ3", SoldAt: netAt("2026-12-10 00:00:00"), Total: 50_000},
		{VmedisID: 4, InvoiceNumber: "PJ4", SoldAt: netAt("2026-12-10 10:00:00"), Total: 99_000},
		{VmedisID: 5, InvoiceNumber: "PJ5", SoldAt: netAt("2026-12-13 00:00:00"), Total: 1},
	}
	returns := []models.SaleReturn{
		{VmedisID: 71, SaleVmedisID: 1, ReturnedAt: netAt("2026-12-11 09:00:00"), Total: 20_000},
		{VmedisID: 72, SaleVmedisID: 3, ReturnedAt: netAt("2026-12-10 09:00:00"), Total: 10_000},
		{VmedisID: 73, SaleVmedisID: 3, ReturnedAt: netAt("2026-12-10 09:30:00"), Total: 40_000},
	}
	for _, err := range []error{
		db.Create(&sales).Error,
		db.Create(&returns).Error,
		db.Delete(&sales[3]).Error,
		db.Delete(&returns[2]).Error,
		store.MarkSuccess(context.Background(), dumpstatus.Sales, netAt("2026-12-12 10:15:00")),
		store.ExtendFinal(context.Background(), netAt("2026-12-01 00:00:00"), netAt("2026-12-11 00:00:00")),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}

	got := get[sale.NetDailyResponse](t, router, "/sales/net-daily?from=2026-12-09&until=2026-12-12")

	want := []sale.NetDay{
		// 0.1 + 0.2, without the float's noise.
		{Date: "2026-12-09", Sales: 0.3, Returns: 0, Net: 0.3},
		{Date: "2026-12-10", Sales: 50_000, Returns: 10_000, Net: 40_000},
		{Date: "2026-12-11", Sales: 0, Returns: 20_000, Net: -20_000},
		{Date: "2026-12-12", Sales: 0, Returns: 0, Net: 0},
	}
	if len(got.Days) != len(want) {
		t.Fatalf("days = %+v, want %+v", got.Days, want)
	}
	for i := range want {
		if got.Days[i] != want[i] {
			t.Errorf("day %d = %+v, want %+v", i, got.Days[i], want[i])
		}
	}
	if got.SalesUpdatedAt == nil || !got.SalesUpdatedAt.Equal(netAt("2026-12-12 10:15:00")) {
		t.Errorf("salesUpdatedAt = %v", got.SalesUpdatedAt)
	}
	if got.ReturnsUpdatedAt != nil {
		t.Errorf("returnsUpdatedAt = %v, want null: never recorded", got.ReturnsUpdatedAt)
	}
	if got.FinalThrough == nil || *got.FinalThrough != "2026-12-11" {
		t.Errorf("finalThrough = %v, want 2026-12-11", got.FinalThrough)
	}
}

func TestGetNetDailyRefusals(t *testing.T) {
	router, _, _ := setupNetDailyRouter(t, auth.RoleAdmin)
	for _, query := range []string{
		"",
		"?from=2026-12-01",
		"?from=2026-12-01&until=x",
		"?from=2026-12-02&until=2026-12-01",
		"?from=2026-01-01&until=2027-01-02", // 367 days
		"?from=2025-12-31&until=2026-01-01", // returns unknown
	} {
		if code, body := do(router, "GET", "/sales/net-daily"+query); code != 400 {
			t.Errorf("%q: got %d %s, want 400", query, code, body)
		}
	}
	if code, body := do(router, "GET", "/sales/net-daily?from=2026-01-01&until=2027-01-01"); code != 200 {
		t.Errorf("366 days: got %d %s, want 200", code, body)
	}

	// Phase 1: admins only.
	for _, role := range []auth.Role{auth.RoleStaff, auth.RoleReseller, auth.RoleGuest} {
		router, _, _ := setupNetDailyRouter(t, role)
		if code, _ := do(router, "GET", "/sales/net-daily?from=2026-12-01&until=2026-12-02"); code != 403 {
			t.Errorf("as %s: got %d, want 403", role, code)
		}
	}
}
