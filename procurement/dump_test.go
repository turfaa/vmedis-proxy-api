package procurement

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
)

// The procurements dump takes the list page's dates as query parameters, or
// the older startDate/endDate body, and can be stopped.
func TestDumpProcurementsOfDatesAndStop(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	calls := make(chan [2]string, 10)
	service := (&Service{}).WithLastDumps(dumpstatus.NewStore(client))
	service.dumpProcurements = func(ctx context.Context, from, until time.Time) error {
		calls <- [2]string{from.Format(time.DateOnly), until.Format(time.DateOnly)}
		<-ctx.Done()
		return ctx.Err()
	}
	h := NewApiHandler(service)
	router := gin.New()
	router.GET("/procurements/dump", h.GetProcurementsDump)
	router.POST("/procurements/dump", h.DumpProcurements)
	router.DELETE("/procurements/dump", h.StopProcurementsDump)

	do := func(method, target, body string) (int, dumpstatus.RunStatus) {
		t.Helper()
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(method, target, strings.NewReader(body)))
		var status dumpstatus.RunStatus
		if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
			t.Fatalf("%s %s: decode %q: %s", method, target, w.Body.String(), err)
		}
		return w.Code, status
	}
	stop := func() dumpstatus.RunStatus {
		t.Helper()
		if code, _ := do(http.MethodDelete, "/procurements/dump", ""); code != http.StatusAccepted {
			t.Fatalf("stop: got %d, want 202", code)
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, status := do(http.MethodGet, "/procurements/dump", ""); !status.Running {
				return status
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("the dump is still running")
		return dumpstatus.RunStatus{}
	}

	if code, _ := do(http.MethodPost, "/procurements/dump?from=2026-11-01&until=2026-11-07", ""); code != http.StatusAccepted {
		t.Fatalf("query dates: got %d, want 202", code)
	}
	if got := <-calls; got != [2]string{"2026-11-01", "2026-11-07"} {
		t.Fatalf("dumped %v", got)
	}
	if done := stop(); done.LastRun == nil || done.LastRun.Outcome != dumpstatus.OutcomeStopped {
		t.Fatalf("after the stop: %+v", done.LastRun)
	}

	if code, _ := do(http.MethodPost, "/procurements/dump", `{"startDate":"2026-10-01","endDate":"2026-10-31"}`); code != http.StatusAccepted {
		t.Fatalf("body dates: got %d, want 202", code)
	}
	if got := <-calls; got != [2]string{"2026-10-01", "2026-10-31"} {
		t.Fatalf("dumped %v", got)
	}
	stop()
}
