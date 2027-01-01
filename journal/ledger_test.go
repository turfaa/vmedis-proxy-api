package journal

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/turfaa/vmedis-proxy-api/pkg2/apicontract"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

func TestHandlerLedger(t *testing.T) {
	gin.SetMode(gin.TestMode)
	env := newTestEnv(t)
	env.vmedis.ledger = []vmedisv2.LedgerEntry{
		{VoucherNo: "JRLM2612080004", Time: time.Date(2026, 12, 8, 14, 46, 9, 0, time.Local), Description: "Kasbon Budi", Username: "kasir", Debit: 500000},
		{VoucherNo: "JRLM2612090001", Time: time.Date(2026, 12, 9, 9, 0, 0, 0, time.Local), Description: "Budi bayar", Username: "kasir", Credit: 1250.5},
	}
	router := gin.New()
	router.Use(apicontract.Middleware(t, "/api/v1/vmedis"))
	router.GET("/ledger-entries", NewApiHandler(env.service).Ledger)

	get := func(query string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ledger-entries?"+query, nil))
		return rec
	}

	rec := get("accountCode=171001&from=2026-12-01&until=2026-12-31")
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	var res LedgerResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Entries) != 2 || res.Entries[0].Debit != "500000" || res.Entries[0].Credit != "0" || res.Entries[1].Credit != "1250.5" ||
		res.Entries[0].VoucherNo != "JRLM2612080004" || res.Entries[0].Description != "Kasbon Budi" || res.Entries[0].Username != "kasir" {
		t.Errorf("got %+v", res.Entries)
	}
	if env.vmedis.ledgerAccount != "171001" || env.vmedis.ledgerFrom.Format(time.DateOnly) != "2026-12-01" || env.vmedis.ledgerUntil.Format(time.DateOnly) != "2026-12-31" {
		t.Errorf("asked vmedis for %s %s %s", env.vmedis.ledgerAccount, env.vmedis.ledgerFrom, env.vmedis.ledgerUntil)
	}

	env.vmedis.ledger = nil
	if rec := get("accountCode=171001&from=2026-12-01&until=2026-12-31"); rec.Body.String() != `{"entries":[]}` {
		t.Errorf("without entries: got %s", rec.Body)
	}

	for name, query := range map[string]string{
		"no account":     "from=2026-12-01&until=2026-12-31",
		"not a code":     "accountCode=17100%25&from=2026-12-01&until=2026-12-31",
		"no from":        "accountCode=171001&until=2026-12-31",
		"until first":    "accountCode=171001&from=2026-12-02&until=2026-12-01",
		"over 366 days":  "accountCode=171001&from=2025-12-30&until=2026-12-31",
		"malformed date": "accountCode=171001&from=2026-12-01&until=31-12-2026",
	} {
		if rec := get(query); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400", name, rec.Code)
		}
	}

	env.vmedis.ledgerErr = errors.New("timeout")
	if rec := get("accountCode=171001&from=2026-12-01&until=2026-12-31"); rec.Code != http.StatusBadGateway {
		t.Errorf("vmedis down: got %d, want 502", rec.Code)
	}
}

func (f *fakeVmedis) ListLedgerEntries(_ context.Context, accountCode string, from, until time.Time) ([]vmedisv2.LedgerEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ledgerAccount, f.ledgerFrom, f.ledgerUntil = accountCode, from, until
	return f.ledger, f.ledgerErr
}
