package sale

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/database"
	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/drug"
)

// fakeDrugsGetter returns a drug for every code it is asked for, and records
// the codes.
type fakeDrugsGetter struct {
	calls [][]string
}

func (g *fakeDrugsGetter) GetDrugsByVmedisCodes(_ context.Context, codes []string) ([]drug.Drug, error) {
	g.calls = append(g.calls, codes)

	drugs := make([]drug.Drug, len(codes))
	for i, code := range codes {
		drugs[i] = drug.Drug{VmedisCode: code, Name: "Drug " + code}
	}
	return drugs, nil
}

func TestGetSoldDrugsBetweenTime(t *testing.T) {
	ctx := context.Background()

	db, err := database.SqliteDB(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	day := time.Date(2026, 11, 12, 10, 0, 0, 0, time.Local)
	from, to := day.Add(-time.Hour), day.Add(time.Hour)

	sales := []models.Sale{
		{InvoiceNumber: "PJ1", SoldAt: day, SaleUnits: []models.SaleUnit{
			{IDInSale: 1, DrugCode: "A", Total: 100},
			{IDInSale: 2, DrugCode: "B", Total: 50},
		}},
		{InvoiceNumber: "PJ2", SoldAt: day, SaleUnits: []models.SaleUnit{
			{IDInSale: 1, DrugCode: "A", Total: 200},
			// Soft-deleted below, so it is not counted.
			{IDInSale: 2, DrugCode: "C", Total: 1000},
		}},
		// Outside the time range.
		{InvoiceNumber: "PJ3", SoldAt: day.Add(-2 * time.Hour), SaleUnits: []models.SaleUnit{
			{IDInSale: 1, DrugCode: "A", Total: 999},
		}},
		// Soft-deleted below, so none of its units are counted.
		{InvoiceNumber: "PJ4", SoldAt: day, SaleUnits: []models.SaleUnit{
			{IDInSale: 1, DrugCode: "B", Total: 999},
		}},
	}
	if err := db.Create(&sales).Error; err != nil {
		t.Fatalf("create sales: %v", err)
	}
	if err := db.Where("invoice_number = ? AND drug_code = ?", "PJ2", "C").Delete(&models.SaleUnit{}).Error; err != nil {
		t.Fatalf("soft-delete sale unit: %v", err)
	}
	if err := db.Where("invoice_number = ?", "PJ4").Delete(&models.Sale{}).Error; err != nil {
		t.Fatalf("soft-delete sale: %v", err)
	}

	drugs := &fakeDrugsGetter{}
	s := NewService(db, nil, drugs, nil)

	got, err := s.GetSoldDrugsBetweenTime(ctx, from, to)
	if err != nil {
		t.Fatalf("GetSoldDrugsBetweenTime: %v", err)
	}

	want := []SoldDrug{
		{Drug: drug.Drug{VmedisCode: "A", Name: "Drug A"}, Occurrences: 2, TotalAmount: 300},
		{Drug: drug.Drug{VmedisCode: "B", Name: "Drug B"}, Occurrences: 1, TotalAmount: 50},
	}
	if !slices.EqualFunc(got, want, func(a, b SoldDrug) bool {
		return a.Drug.VmedisCode == b.Drug.VmedisCode && a.Drug.Name == b.Drug.Name && a.Occurrences == b.Occurrences && a.TotalAmount == b.TotalAmount
	}) {
		t.Errorf("got %+v, want %+v", got, want)
	}

	if len(drugs.calls) != 1 || len(drugs.calls[0]) != 2 {
		t.Errorf("got drug lookups %v, want one lookup of the 2 distinct codes", drugs.calls)
	}
}

// TestGetSoldDrugsBetweenTimeManySaleUnits checks that a time range with more
// sales and sale units than a query can have parameters still works.
func TestGetSoldDrugsBetweenTimeManySaleUnits(t *testing.T) {
	ctx := context.Background()

	db, err := database.SqliteDB(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	const (
		numSales     = 35_000
		unitsPerSale = 2
		numDrugs     = 1_500
	)

	day := time.Date(2026, 11, 12, 10, 0, 0, 0, time.Local)

	// Generate the rows in SQL; creating them one by one through GORM takes
	// minutes under the race detector.
	if err := db.Exec(`
		WITH RECURSIVE seq(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM seq WHERE i + 1 < ?)
		INSERT INTO sales (invoice_number, sold_at) SELECT 'PJ' || i, ? FROM seq`,
		numSales, day,
	).Error; err != nil {
		t.Fatalf("create sales: %v", err)
	}
	if err := db.Exec(`
		WITH RECURSIVE seq(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM seq WHERE i + 1 < ?)
		INSERT INTO sale_units (invoice_number, id_in_sale, drug_code, total)
		SELECT 'PJ' || (i / ?), (i % ?) + 1, 'D' || (i % ?), 10 FROM seq`,
		numSales*unitsPerSale, unitsPerSale, unitsPerSale, numDrugs,
	).Error; err != nil {
		t.Fatalf("create sale units: %v", err)
	}

	drugs := &fakeDrugsGetter{}
	s := NewService(db, nil, drugs, nil)

	got, err := s.GetSoldDrugsBetweenTime(ctx, day.Add(-time.Hour), day.Add(time.Hour))
	if err != nil {
		t.Fatalf("GetSoldDrugsBetweenTime: %v", err)
	}

	if len(got) != numDrugs {
		t.Errorf("got %d sold drugs, want %d", len(got), numDrugs)
	}

	var occurrences int
	for _, d := range got {
		occurrences += d.Occurrences
	}
	if occurrences != numSales*unitsPerSale {
		t.Errorf("got %d occurrences in total, want %d", occurrences, numSales*unitsPerSale)
	}
}

// listedDrugsGetter knows only the given codes, like the drugs table: a
// service on a sale isn't in it.
type listedDrugsGetter []string

func (g listedDrugsGetter) GetDrugsByVmedisCodes(_ context.Context, codes []string) ([]drug.Drug, error) {
	var drugs []drug.Drug
	for _, code := range codes {
		if slices.Contains(g, code) {
			drugs = append(drugs, drug.Drug{VmedisCode: code, Name: "Drug " + code})
		}
	}
	return drugs, nil
}

// TestGetSoldDrugsNotInDrugs checks that sale lines whose drug isn't in the
// drugs table can be told apart with saleLineNames, and that the response
// without it stays as it was.
func TestGetSoldDrugsNotInDrugs(t *testing.T) {
	gin.SetMode(gin.TestMode)

	db, err := database.SqliteDB(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	day := time.Date(2026, 11, 12, 10, 0, 0, 0, time.Local)
	sales := []models.Sale{
		{InvoiceNumber: "PJ1", SoldAt: day, SaleUnits: []models.SaleUnit{
			{IDInSale: 1, DrugCode: "A", DrugName: "Drug A", Total: 100},
			{IDInSale: 2, DrugCode: "SVC", DrugName: "Service B", Total: 50},
			{IDInSale: 3, DrugCode: "SVC", DrugName: "Service A", Total: 50},
			{IDInSale: 4, DrugCode: "", DrugName: "No code", Total: 0},
		}},
		{InvoiceNumber: "PJ2", SoldAt: day, SaleUnits: []models.SaleUnit{
			{IDInSale: 1, DrugCode: "SVC", DrugName: "Service A", Total: 50},
			{IDInSale: 2, DrugCode: "BARE", Total: 5},
		}},
		// Outside the time range.
		{InvoiceNumber: "PJ3", SoldAt: day.AddDate(0, 0, -2), SaleUnits: []models.SaleUnit{
			{IDInSale: 1, DrugCode: "SVC", DrugName: "Old name", Total: 9},
		}},
	}
	if err := db.Create(&sales).Error; err != nil {
		t.Fatalf("create sales: %v", err)
	}

	router := gin.New()
	router.GET("/sales/drugs", NewApiHandler(NewService(db, nil, listedDrugsGetter{"A"}, nil)).GetSoldDrugs)
	get := func(query string) (int, []map[string]any) {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("GET", "/sales/drugs?date=2026-11-12"+query, nil))
		var res struct {
			Drugs []map[string]any `json:"drugs"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &res)
		return w.Code, res.Drugs
	}

	status, rows := get("&saleLineNames=true")
	if status != 200 || len(rows) != 4 {
		t.Fatalf("got %d with %d rows, want 200 with 4", status, len(rows))
	}
	got := map[string]string{}
	for _, row := range rows {
		if d := row["drug"].(map[string]any); d["vmedisCode"] == "A" {
			if row["saleLine"] != nil {
				t.Errorf("a drug in the drugs table has saleLine %v", row["saleLine"])
			}
			continue
		}
		line, ok := row["saleLine"].(map[string]any)
		if !ok {
			t.Fatalf("no saleLine in %v", row)
		}
		got[line["drugCode"].(string)] = fmt.Sprint(line["drugNames"], row["occurrences"], row["totalAmount"])
	}
	want := map[string]string{"SVC": "[Service A Service B] 3 150", "": "[No code] 1 0", "BARE": "[] 1 5"}
	if !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	status, rows = get("")
	if status != 200 || len(rows) != 4 {
		t.Fatalf("without saleLineNames: got %d with %d rows, want 200 with 4", status, len(rows))
	}
	for _, row := range rows {
		if _, ok := row["saleLine"]; ok {
			t.Errorf("without saleLineNames the row has a saleLine: %v", row)
		}
	}

	if status, _ = get("&saleLineNames=x"); status != 400 {
		t.Errorf("saleLineNames=x: got %d, want 400", status)
	}
}
