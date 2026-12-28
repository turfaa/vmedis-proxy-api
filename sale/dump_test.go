package sale

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"

	"github.com/redis/go-redis/v9"
	"github.com/turfaa/vmedis-proxy-api/pkg2/apicontract"

	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
)

type dumpFixture struct {
	router *gin.Engine
	store  *dumpstatus.Store
	// calls receives the dates of each dump; release lets it finish with
	// the given error.
	calls   chan [2]string
	release chan error
}

func newDumpFixture(t *testing.T) *dumpFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)

	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	f := &dumpFixture{
		store:   dumpstatus.NewStore(client),
		calls:   make(chan [2]string, 10),
		release: make(chan error, 10),
	}
	service := NewService(nil, nil, nil, nil).WithLastDumps(f.store)
	service.dumpSales = func(ctx context.Context, from, until time.Time) error {
		f.calls <- [2]string{from.Format(time.DateOnly), until.Format(time.DateOnly)}
		select {
		case err := <-f.release:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	handler := NewApiHandler(service)

	f.router = gin.New()
	f.router.Use(apicontract.Middleware(t, "/api/v1"))
	f.router.GET("/sales/dump", handler.GetSalesDump)
	f.router.POST("/sales/dump", handler.DumpSales)
	f.router.DELETE("/sales/dump", handler.StopSalesDump)
	return f
}

func (f *dumpFixture) do(t *testing.T, method, query string) (int, dumpstatus.RunStatus) {
	t.Helper()
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, httptest.NewRequest(method, "/sales/dump"+query, nil))

	var status dumpstatus.RunStatus
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
		t.Fatalf("%s /sales/dump%s: decode %q: %s", method, query, w.Body.String(), err)
	}
	return w.Code, status
}

func (f *dumpFixture) waitStopped(t *testing.T) dumpstatus.RunStatus {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if code, status := f.do(t, http.MethodGet, ""); code == http.StatusOK && !status.Running {
			return status
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the dump is still running")
	return dumpstatus.RunStatus{}
}

// Without dates, the dump is of today's sales, as the ED sales page wants it;
// a second request joins it, and a success records the sales dump.
func TestDumpSalesDefaultsToToday(t *testing.T) {
	f := newDumpFixture(t)
	today := time.Now().Format(time.DateOnly)

	code, status := f.do(t, http.MethodPost, "")
	if code != http.StatusAccepted || !status.Running || status.StartedAt == nil {
		t.Fatalf("first dump: got %d %+v, want 202 running", code, status)
	}
	if got := <-f.calls; got != [2]string{today, today} {
		t.Fatalf("dumped %v, want today", got)
	}

	code, second := f.do(t, http.MethodPost, "")
	if code != http.StatusAccepted || !second.StartedAt.Equal(*status.StartedAt) {
		t.Fatalf("second dump: got %d %+v, want 202 joining the first", code, second)
	}

	f.release <- nil
	done := f.waitStopped(t)
	if done.LastSyncedAt == nil || done.LastSyncedAt.Before(status.StartedAt.Add(-time.Second)) {
		t.Fatalf("after the dump: %+v, want a recent lastSyncedAt", done)
	}

	// Right after, a request starts nothing.
	if code, got := f.do(t, http.MethodPost, ""); code != http.StatusOK || got.Running {
		t.Fatalf("within the cooldown: got %d %+v, want 200 not running", code, got)
	}
}

// The dates of the list page are dumped; a request for other dates while it
// runs conflicts, and DELETE stops it.
func TestDumpSalesOfDatesAndStop(t *testing.T) {
	f := newDumpFixture(t)

	code, status := f.do(t, http.MethodPost, "?from=2026-11-01&until=2026-11-30")
	if code != http.StatusAccepted || *status.From != "2026-11-01" || *status.Until != "2026-11-30" {
		t.Fatalf("dump: got %d %+v", code, status)
	}
	if got := <-f.calls; got != [2]string{"2026-11-01", "2026-11-30"} {
		t.Fatalf("dumped %v", got)
	}

	if code, got := f.do(t, http.MethodPost, ""); code != http.StatusConflict || *got.From != "2026-11-01" {
		t.Fatalf("today while November runs: got %d %+v, want 409 showing November", code, got)
	}

	code, stopping := f.do(t, http.MethodDelete, "")
	if code != http.StatusAccepted || !stopping.StopRequested {
		t.Fatalf("stop: got %d %+v, want 202 with the stop requested", code, stopping)
	}

	done := f.waitStopped(t)
	if done.LastRun == nil || done.LastRun.Outcome != dumpstatus.OutcomeStopped || done.LastSyncedAt != nil {
		t.Fatalf("after the stop: %+v", done)
	}
}

func TestDumpSalesRejectsBadDates(t *testing.T) {
	f := newDumpFixture(t)

	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sales/dump?from=2026-12-10&until=2026-12-01", nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("backwards range: got %d, want 400", w.Code)
	}

	w = httptest.NewRecorder()
	f.router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sales/dump?from=nope", nil))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad date: got %d, want 400", w.Code)
	}
}

func TestDumpSalesWithoutStore(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(apicontract.Middleware(t, "/api/v1"))
	h := NewApiHandler(NewService(nil, nil, nil, nil))
	router.POST("/sales/dump", h.DumpSales)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sales/dump", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", w.Code)
	}
}
