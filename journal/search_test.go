package journal

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/pkg2/apicontract"

	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

func seedSearchEntries(env *testEnv) {
	day := func(d int) time.Time { return time.Date(2026, 12, d, 9, 0, 0, 0, time.Local) }
	// Recorded in ID order; ID 4 is dated before ID 3, as vmedis allows.
	env.vmedis.entries = []vmedisv2.JournalEntry{
		{ID: 1, VoucherNo: "JRLM2612010001", Time: day(1), Description: "Transfer ke OCBC", Amount: 100, Username: "admin", Active: true},
		{ID: 2, VoucherNo: "JRLM2612020001", Time: day(2), Description: "Bagi hasil ocbc", Amount: 20.5, Username: "kasir", Active: true},
		{ID: 3, VoucherNo: "JRLM2612100001", Time: day(10), Description: "Beli ATK", Amount: 30, Username: "admin", Active: true},
		{ID: 4, VoucherNo: "JRLM2612050001", Time: day(5), Description: "Pajak OCBC", Amount: 4, Username: "admin", Active: true},
		{ID: 5, VoucherNo: "JRLM2612110001", Time: day(11), Description: "Batal", Amount: 5, Username: "admin", Active: false},
		{ID: 6, VoucherNo: "JRLM2611300001", Time: time.Date(2026, 11, 30, 9, 0, 0, 0, time.Local), Description: "OCBC bulan lalu", Amount: 6, Username: "admin", Active: true},
	}
	env.vmedis.users = []vmedisv2.JournalUser{{ID: 1001, Name: "admin"}, {ID: 1002, Name: "Kasir"}}
}

func ids(res SearchResponse) []int {
	out := []int{}
	for _, e := range res.Entries {
		out = append(out, e.VmedisID)
	}
	return out
}

func TestSearch(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	seedSearchEntries(env)
	dec := SearchRequest{From: "2026-12-01", Until: "2026-12-31", Page: 1, PageSize: 50}

	t.Run("newest recorded first, active by default, with the period", func(t *testing.T) {
		res, err := env.service.Search(ctx, dec)
		if err != nil {
			t.Fatal(err)
		}
		if got := ids(res); !slices.Equal(got, []int{4, 3, 2, 1}) || res.Total != 4 {
			t.Errorf("got %v total %d", got, res.Total)
		}
		if res.From != "2026-12-01" || res.Until != "2026-12-31" || res.Page != 1 || res.PageSize != 50 {
			t.Errorf("got %+v", res)
		}
		if e := res.Entries[2]; e.Amount != "20.5" || e.Status != StatusActive || e.Username != "kasir" {
			t.Errorf("entry 2: %+v", e)
		}
	})

	t.Run("pages", func(t *testing.T) {
		for page, want := range map[int][]int{1: {4, 3}, 2: {2, 1}, 3: {}} {
			req := dec
			req.Page, req.PageSize = page, 2
			res, err := env.service.Search(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			if got := ids(res); !slices.Equal(got, want) || res.Total != 4 {
				t.Errorf("page %d: got %v total %d, want %v", page, got, res.Total, want)
			}
		}
		req := dec
		req.PageSize = 3
		req.Page = 2
		if res, _ := env.service.Search(ctx, req); !slices.Equal(ids(res), []int{1}) {
			t.Errorf("partial last page: %v", ids(res))
		}
	})

	t.Run("filters go to vmedis", func(t *testing.T) {
		req := dec
		req.Query, req.VoucherNo, req.Username, req.Status = "ocbc", "jrlm26120", "ADMIN", "all"
		res, err := env.service.Search(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		if got := ids(res); !slices.Equal(got, []int{4, 1}) {
			t.Errorf("got %v", got)
		}
		last := env.vmedis.searches[len(env.vmedis.searches)-1]
		if last.Description != "ocbc" || last.VoucherNo != "jrlm26120" || last.UserID != 1001 || last.Status != vmedisv2.JournalStatusAll {
			t.Errorf("vmedis search %+v", last)
		}

		req = dec
		req.Status = "inactive"
		if res, _ := env.service.Search(ctx, req); !slices.Equal(ids(res), []int{5}) || res.Entries[0].Status != StatusInactive {
			t.Errorf("inactive: %v", ids(res))
		}
	})

	t.Run("a whole year", func(t *testing.T) {
		req := SearchRequest{From: "2026-01-01", Until: "2026-12-31", Query: "ocbc", Page: 1, PageSize: 50}
		if res, err := env.service.Search(ctx, req); err != nil || !slices.Equal(ids(res), []int{6, 4, 2, 1}) {
			t.Errorf("got %v, %v", ids(res), err)
		}
	})

	t.Run("invalid", func(t *testing.T) {
		for name, req := range map[string]SearchRequest{
			"no from":        {Until: "2026-12-31"},
			"bad until":      {From: "2026-12-01", Until: "31-12-2026"},
			"until first":    {From: "2026-12-02", Until: "2026-12-01"},
			"over a year":    {From: "2025-12-30", Until: "2026-12-31"},
			"bad status":     {From: "2026-12-01", Until: "2026-12-31", Status: "deleted"},
			"unknown person": {From: "2026-12-01", Until: "2026-12-31", Username: "nobody"},
		} {
			req.Page, req.PageSize = 1, 50
			var validationErr *ValidationError
			if _, err := env.service.Search(ctx, req); !errors.As(err, &validationErr) {
				t.Errorf("%s: got %v, want a ValidationError", name, err)
			}
		}
		// 366 days, a leap year's worth, is allowed.
		if _, err := env.service.Search(ctx, SearchRequest{From: "2026-01-01", Until: "2027-01-01", Page: 1, PageSize: 50}); err != nil {
			t.Errorf("366 days: %v", err)
		}
	})
}

func TestGet(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	env.vmedis.details = map[int]vmedisv2.JournalEntryDetail{
		7: {
			JournalEntry:  vmedisv2.JournalEntry{ID: 7, VoucherNo: "JRLM2612010007", Description: "Gaji", Amount: 2500000, Username: "admin", Active: true},
			DebitAccount:  vmedisv2.JournalAccount{ID: 501, Code: "610001", Name: "Beban Gaji"},
			CreditAccount: vmedisv2.JournalAccount{ID: 502, Code: "111004", Name: "Bank Contoh"},
			Lines: []vmedisv2.JournalLine{
				{Account: vmedisv2.JournalAccount{ID: 502, Code: "111004", Name: "Bank Contoh"}, Debit: "0.00", Credit: "2500000.00"},
				{Account: vmedisv2.JournalAccount{ID: 501, Code: "610001", Name: "Beban Gaji"}, Debit: "2500000.00", Credit: "0.00"},
			},
		},
	}

	res, err := env.service.Get(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	if res.VmedisID != 7 || res.Amount != "2500000" || res.Status != StatusActive ||
		res.DebitAccount != (Account{Code: "610001", Name: "Beban Gaji"}) ||
		res.CreditAccount != (Account{Code: "111004", Name: "Bank Contoh"}) ||
		len(res.Lines) != 2 || res.Lines[0].Credit != "2500000.00" {
		t.Errorf("got %+v", res)
	}

	if _, err := env.service.Get(ctx, 8); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing: got %v, want ErrNotFound", err)
	}
}

func TestHandlerFind(t *testing.T) {
	gin.SetMode(gin.TestMode)
	env := newTestEnv(t)
	seedSearchEntries(env)
	h := NewApiHandler(env.service)
	router := gin.New()
	router.Use(apicontract.Middleware(t, "/api/v1/vmedis"))
	router.GET("/journal-entries", h.Find)
	router.GET("/journal-entries/:id", h.Get)

	get := func(url string) (int, map[string]json.RawMessage) {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, url, nil))
		var body map[string]json.RawMessage
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return rec.Code, body
	}

	t.Run("date and q: the one-day lookup, unchanged", func(t *testing.T) {
		searchesBefore := len(env.vmedis.searches)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/journal-entries?date=2026-12-01&q=OCBC", nil))

		want, err := env.service.Find(context.Background(), "2026-12-01", "OCBC")
		if err != nil {
			t.Fatal(err)
		}
		wantJSON, _ := json.Marshal(want)
		if rec.Code != http.StatusOK || rec.Body.String() != string(wantJSON) {
			t.Errorf("got %d %s, want %s", rec.Code, rec.Body, wantJSON)
		}
		if len(want.Entries) != 1 || want.Entries[0].VmedisID != 1 {
			t.Errorf("found %+v", want.Entries)
		}
		if len(env.vmedis.searches) != searchesBefore {
			t.Error("the one-day lookup used the period search")
		}

		if code, _ := get("/journal-entries?q=OCBC"); code != http.StatusBadRequest {
			t.Errorf("without date: %d, want 400", code)
		}
	})

	t.Run("period search", func(t *testing.T) {
		code, body := get("/journal-entries?from=2026-12-01&until=2026-12-31&q=ocbc&pageSize=2")
		if code != http.StatusOK {
			t.Fatalf("status %d", code)
		}
		var res SearchResponse
		b, _ := json.Marshal(body)
		_ = json.Unmarshal(b, &res)
		if !slices.Equal(ids(res), []int{4, 2}) || res.Total != 3 || res.PageSize != 2 {
			t.Errorf("got %+v", res)
		}

		// date alone with a search parameter is a one-day period.
		if code, body := get("/journal-entries?date=2026-12-02&status=active"); code != http.StatusOK || string(body["total"]) != "1" {
			t.Errorf("date and status: %d %s", code, body["total"])
		}

		for _, url := range []string{
			"/journal-entries?from=2026-12-01",
			"/journal-entries?from=2026-12-01&until=2026-12-31&pageSize=500",
			"/journal-entries?from=2026-12-01&until=2026-12-31&username=nobody",
		} {
			if code, _ := get(url); code != http.StatusBadRequest {
				t.Errorf("%s: %d, want 400", url, code)
			}
		}
	})

	t.Run("get", func(t *testing.T) {
		env.vmedis.details = map[int]vmedisv2.JournalEntryDetail{1: {JournalEntry: env.vmedis.entries[0]}}
		if code, body := get("/journal-entries/1"); code != http.StatusOK || body["debitAccount"] == nil {
			t.Errorf("got %d %v", code, body)
		}
		if code, _ := get("/journal-entries/2"); code != http.StatusNotFound {
			t.Errorf("missing: %d", code)
		}
		if code, _ := get("/journal-entries/x"); code != http.StatusBadRequest {
			t.Errorf("bad id: %d", code)
		}
	})
}
