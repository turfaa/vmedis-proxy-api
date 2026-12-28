package drug

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"

	"github.com/redis/go-redis/v9"
	"github.com/turfaa/vmedis-proxy-api/pkg2/apicontract"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/database"
	"github.com/turfaa/vmedis-proxy-api/database/models"
)

// forEachSearchDatabase runs test on SQLite, and on Postgres if postgresDSNEnv
// is set. The Postgres database's drugs, units and stocks are emptied first.
func forEachSearchDatabase(t *testing.T, test func(t *testing.T, db *gorm.DB)) {
	t.Run("sqlite", func(t *testing.T) {
		db, err := database.SqliteDB(t.TempDir() + "/test.db")
		if err != nil {
			t.Fatalf("open database: %v", err)
		}
		test(t, db)
	})

	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv(postgresDSNEnv)
		if dsn == "" {
			t.Skip(postgresDSNEnv + " is not set")
		}
		db := openTestPostgres(t, dsn)
		if err := db.Exec("TRUNCATE drugs, drug_units, drug_stocks").Error; err != nil {
			t.Fatalf("empty drugs: %v", err)
		}
		test(t, db)
	})
}

type searchTestDrug struct {
	code, name string
	updated    time.Time
	minimum    models.Stock
	units      []models.DrugUnit
	stocks     []models.Stock
}

func seedSearchDrugs(t *testing.T, db *gorm.DB, drugs []searchTestDrug) {
	t.Helper()

	var dbDrugs []models.Drug
	var units []models.DrugUnit
	var stocks []models.DrugStock
	for i, d := range drugs {
		dbDrugs = append(dbDrugs, models.Drug{
			VmedisID: int64(i + 1), VmedisCode: d.code, Name: d.name, MinimumStock: d.minimum,
			CreatedAt: d.updated, UpdatedAt: d.updated,
		})
		for _, u := range d.units {
			u.DrugVmedisCode = d.code
			units = append(units, u)
		}
		for _, s := range d.stocks {
			stocks = append(stocks, models.DrugStock{DrugVmedisCode: d.code, Stock: s})
		}
	}

	if err := db.CreateInBatches(dbDrugs, 200).Error; err != nil {
		t.Fatalf("create drugs: %v", err)
	}
	if len(units) > 0 {
		if err := db.Create(&units).Error; err != nil {
			t.Fatalf("create units: %v", err)
		}
	}
	if len(stocks) > 0 {
		if err := db.Create(&stocks).Error; err != nil {
			t.Fatalf("create stocks: %v", err)
		}
	}
}

func tabletUnits() []models.DrugUnit {
	return []models.DrugUnit{
		{Unit: "Tablet", UnitOrder: 0, PriceOne: 1000},
		{Unit: "Strip", ParentUnit: "Tablet", ConversionToParentUnit: 10, UnitOrder: 1, PriceOne: 9000},
		{Unit: "Box", ParentUnit: "Strip", ConversionToParentUnit: 10, UnitOrder: 2, PriceOne: 85000},
	}
}

func TestGetDrugsSearch(t *testing.T) {
	gin.SetMode(gin.TestMode)

	forEachSearchDatabase(t, func(t *testing.T, db *gorm.DB) {
		now := time.Now()
		drugs := []searchTestDrug{
			// 200 tablets, minimum 100: not below.
			{code: "PCT01", name: "Paracetamol 500mg", updated: now, minimum: models.Stock{Unit: "Tablet", Quantity: 100},
				units: tabletUnits(), stocks: []models.Stock{{Unit: "Box", Quantity: 2}}},
			// 1 strip and 5 tablets (15 tablets), minimum 20: below.
			{code: "PCT02", name: "Paracetamol Sirup", updated: now, minimum: models.Stock{Unit: "Tablet", Quantity: 20},
				units: tabletUnits(), stocks: []models.Stock{{Unit: "Strip", Quantity: 1}, {Unit: "Tablet", Quantity: 5}}},
			// No stock, minimum 10: out and below.
			{code: "AMX01", name: "Amoxicillin", updated: now, minimum: models.Stock{Unit: "Kapsul", Quantity: 10},
				units: []models.DrugUnit{{Unit: "Kapsul"}}},
			// Stock in a unit the drug doesn't have: below, flagged.
			{code: "ANT01", name: "Antasida 50%_x", updated: now, minimum: models.Stock{Unit: "Tablet", Quantity: 1},
				units: tabletUnits(), stocks: []models.Stock{{Unit: "Sachet", Quantity: 100}}},
			// No minimum and no stock: out, not below. An empty stock row
			// doesn't count as stock.
			{code: "VTC01", name: "Vitamin C", updated: now,
				units: []models.DrugUnit{{Unit: "Tablet"}}, stocks: []models.Stock{{Unit: "Tablet", Quantity: 0}}},
			// Two units without a parent: Tablet (order 0) is the smallest,
			// so the stock in Botol is unconvertible.
			{code: "TWO01", name: "Obat Dua Akar", updated: now, minimum: models.Stock{Unit: "Tablet", Quantity: 10},
				units:  []models.DrugUnit{{Unit: "Tablet", UnitOrder: 0}, {Unit: "Botol", UnitOrder: 1}},
				stocks: []models.Stock{{Unit: "Botol", Quantity: 5}, {Unit: "Tablet", Quantity: 50}}},
			// Updated 10 days ago, outside the window the 1000 fillers set.
			{code: "PCT99", name: "Paracetamol Lama", updated: now.Add(-10 * 24 * time.Hour)},
		}
		for i := range searchMinimumDrugs {
			drugs = append(drugs, searchTestDrug{code: fmt.Sprintf("FILL%04d", i), name: fmt.Sprintf("Zz Filler %04d", i), updated: now,
				stocks: []models.Stock{{Unit: "Tablet", Quantity: 1}}})
		}
		seedSearchDrugs(t, db, drugs)

		handler := NewApiHandler(ApiHandlerConfig{
			Service: NewService(redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()}), db, nil),
		})
		router := gin.New()
		router.Use(apicontract.Middleware(t, "/api/v1"))
		router.GET("/drugs", handler.GetDrugs)

		get := func(t *testing.T, query string) (int, map[string]json.RawMessage) {
			t.Helper()
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/drugs?"+query, nil))
			var body map[string]json.RawMessage
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode %s: %v", rec.Body, err)
			}
			return rec.Code, body
		}
		search := func(t *testing.T, query string) DrugSearchResponse {
			t.Helper()
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/drugs?"+query, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /drugs?%s = %d: %s", query, rec.Code, rec.Body)
			}
			var res DrugSearchResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
				t.Fatalf("decode: %v", err)
			}
			return res
		}
		codes := func(res DrugSearchResponse) []string {
			out := make([]string, len(res.Drugs))
			for i, d := range res.Drugs {
				out[i] = d.VmedisCode
			}
			return out
		}

		t.Run("without parameters, unchanged", func(t *testing.T) {
			code, body := get(t, "")
			if code != http.StatusOK {
				t.Fatalf("status = %d", code)
			}
			if len(body) != 1 || body["drugs"] == nil {
				t.Fatalf("keys = %v, want only drugs", slices.Collect(maps.Keys(body)))
			}

			// The same as the list was built before searching was added.
			want, err := getDrugsFromDB(t.Context(), NewDatabase(db).GetDrugsUpdatedAfter, 1000)
			if err != nil {
				t.Fatal(err)
			}
			for i, d := range want {
				d.Units = filterUnits(d.Units)
				want[i] = d
			}
			wantJSON, _ := json.Marshal(DrugsResponse{Drugs: want})
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/drugs", nil))
			if rec.Body.String() != string(wantJSON) {
				t.Errorf("unfiltered response changed")
			}
			if len(want) != searchMinimumDrugs+6 {
				t.Errorf("unfiltered list has %d drugs, want %d", len(want), searchMinimumDrugs+6)
			}
		})

		t.Run("q matches part of the name or code, ignoring case, in the window", func(t *testing.T) {
			res := search(t, "q=paraCETamol")
			if got := codes(res); !slices.Equal(got, []string{"PCT01", "PCT02"}) || res.Total != 2 {
				t.Errorf("codes = %v, total %d", got, res.Total)
			}
			if res.Page != 1 || res.PageSize != 50 {
				t.Errorf("page %d size %d", res.Page, res.PageSize)
			}

			if got := codes(search(t, "q=amx")); !slices.Equal(got, []string{"AMX01"}) {
				t.Errorf("by code: %v", got)
			}
			// LIKE's wildcards are matched literally.
			if got := codes(search(t, "q=50%25_")); !slices.Equal(got, []string{"ANT01"}) {
				t.Errorf("wildcards: %v", got)
			}
			if got := codes(search(t, "q=%25")); !slices.Equal(got, []string{"ANT01"}) {
				t.Errorf("percent: %v", got)
			}
		})

		t.Run("exact codes", func(t *testing.T) {
			res := search(t, "code=PCT01&code=AMX01&code=PCT")
			if got := codes(res); !slices.Equal(got, []string{"AMX01", "PCT01"}) {
				t.Errorf("codes = %v", got)
			}
			// Units are filtered like the unfiltered list, and stocks come along.
			pct := res.Drugs[1]
			if len(pct.Stocks) != 1 || pct.Stocks[0].Unit != "Box" || len(pct.Units) != 2 {
				t.Errorf("PCT01 units %v stocks %v", pct.Units, pct.Stocks)
			}
		})

		t.Run("stock", func(t *testing.T) {
			if got := codes(search(t, "stock=out")); !slices.Equal(got, []string{"AMX01", "VTC01"}) {
				t.Errorf("out: %v", got)
			}

			res := search(t, "stock=below_minimum")
			if got := codes(res); !slices.Equal(got, []string{"AMX01", "ANT01", "TWO01", "PCT02"}) {
				t.Errorf("below_minimum: %v", got)
			}
			for _, d := range res.Drugs {
				if d.StockUnconvertible != (d.VmedisCode == "ANT01" || d.VmedisCode == "TWO01") {
					t.Errorf("%s stockUnconvertible = %v", d.VmedisCode, d.StockUnconvertible)
				}
			}

			if got := codes(search(t, "stock=below_minimum&q=paracetamol")); !slices.Equal(got, []string{"PCT02"}) {
				t.Errorf("below_minimum and q: %v", got)
			}
		})

		t.Run("paging", func(t *testing.T) {
			res := search(t, "q=filler&pageSize=200&page=6")
			if res.Total != searchMinimumDrugs || len(res.Drugs) != 0 {
				t.Errorf("page 6: total %d, %d drugs", res.Total, len(res.Drugs))
			}
			res = search(t, "q=filler&pageSize=200&page=5")
			if len(res.Drugs) != 200 || res.Drugs[0].VmedisCode != "FILL0800" || res.Drugs[199].VmedisCode != "FILL0999" {
				t.Errorf("page 5: %d drugs from %s", len(res.Drugs), res.Drugs[0].VmedisCode)
			}
			// Paging alone is a search over every drug in the window.
			if res := search(t, "page=1"); res.Total != searchMinimumDrugs+6 || len(res.Drugs) != 50 {
				t.Errorf("page=1: total %d, %d drugs", res.Total, len(res.Drugs))
			}
		})

		t.Run("invalid parameters", func(t *testing.T) {
			for _, query := range []string{"stock=low", "page=0", "pageSize=201"} {
				if code, _ := get(t, query); code != http.StatusBadRequest {
					t.Errorf("GET /drugs?%s = %d, want 400", query, code)
				}
			}
		})
	})
}
