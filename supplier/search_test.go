package supplier

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/pkg2/apicontract"

	"github.com/turfaa/vmedis-proxy-api/database"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

func TestGetSuppliersSearch(t *testing.T) {
	gin.SetMode(gin.TestMode)

	db, err := database.SqliteDB(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	d := NewDatabase(db)
	if err := d.UpsertVmedisSuppliers(context.Background(), []vmedisv2.Supplier{
		{ID: 1, Code: "SUP-A", Name: "PT Anugerah Farma"},
		{ID: 2, Code: "SUP-B", Name: "CV Bintang 100%"},
		{ID: 3, Code: "SUP-C", Name: "PT Cahaya Farma"},
		{ID: 4, Code: "SUP-D", Name: "PT Dulu Farma"},
	}); err != nil {
		t.Fatalf("upsert suppliers: %v", err)
	}
	if _, err := d.SoftDeleteSuppliersNotIn(context.Background(), []int{1, 2, 3}); err != nil {
		t.Fatalf("soft-delete: %v", err)
	}

	router := gin.New()
	router.Use(apicontract.Middleware(t, "/api/v1"))
	router.GET("/suppliers", NewApiHandler(&Service{db: d}).GetSuppliers)
	get := func(t *testing.T, query string) (int, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/suppliers?"+query, nil))
		return rec.Code, rec.Body.String()
	}
	search := func(t *testing.T, query string) (SuppliersSearchResponse, []string) {
		t.Helper()
		code, body := get(t, query)
		if code != http.StatusOK {
			t.Fatalf("GET /suppliers?%s = %d: %s", query, code, body)
		}
		var res SuppliersSearchResponse
		if err := json.Unmarshal([]byte(body), &res); err != nil {
			t.Fatal(err)
		}
		var codes []string
		for _, s := range res.Suppliers {
			codes = append(codes, s.Code)
		}
		return res, codes
	}

	t.Run("without parameters, unchanged", func(t *testing.T) {
		suppliers, err := (&Service{db: d}).GetSuppliers(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		want, _ := json.Marshal(SuppliersResponse{Suppliers: suppliers})
		if _, body := get(t, ""); body != string(want) {
			t.Errorf("body = %s, want %s", body, want)
		}
	})

	t.Run("q matches name or code", func(t *testing.T) {
		res, codes := search(t, "q=farma")
		if !slices.Equal(codes, []string{"SUP-A", "SUP-C"}) || res.Total != 2 || res.Page != 1 || res.PageSize != 50 {
			t.Errorf("farma: %v, %+v", codes, res)
		}
		if _, codes := search(t, "q=sup-b"); !slices.Equal(codes, []string{"SUP-B"}) {
			t.Errorf("by code: %v", codes)
		}
		if _, codes := search(t, "q=%25"); !slices.Equal(codes, []string{"SUP-B"}) {
			t.Errorf("percent: %v", codes)
		}
	})

	t.Run("paging", func(t *testing.T) {
		res, codes := search(t, "pageSize=2&page=2")
		if !slices.Equal(codes, []string{"SUP-C"}) || res.Total != 3 {
			t.Errorf("page 2: %v total %d", codes, res.Total)
		}
		if code, _ := get(t, "pageSize=500"); code != http.StatusBadRequest {
			t.Errorf("pageSize=500: %d", code)
		}
	})
}
