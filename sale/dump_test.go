package sale

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"

	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
)

type dumpFixture struct {
	router  *gin.Engine
	store   *dumpstatus.Store
	handler *ApiHandler
	// calls receives the time of each dump; release lets it finish with
	// the given error.
	calls   chan time.Time
	release chan error
	done    chan struct{}
}

func newDumpFixture(t *testing.T) *dumpFixture {
	t.Helper()
	gin.SetMode(gin.TestMode)

	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })

	f := &dumpFixture{
		store:   dumpstatus.NewStore(client),
		calls:   make(chan time.Time, 10),
		release: make(chan error),
		done:    make(chan struct{}, 10),
	}
	service := NewService(nil, nil, nil, nil).WithLastDumps(f.store)
	f.handler = NewApiHandler(service)
	service.dumpToday = func(ctx context.Context) error {
		f.calls <- time.Now()
		err := <-f.release
		// Signal after the deferred FinishRun has had a chance: the test
		// waits on Running instead of on this.
		f.done <- struct{}{}
		return err
	}

	f.router = gin.New()
	f.router.GET("/sales/dump", f.handler.GetTodaySalesDump)
	f.router.POST("/sales/dump", f.handler.DumpTodaySales)
	return f
}

func (f *dumpFixture) do(t *testing.T, method string) (int, TodaySalesDumpStatus) {
	t.Helper()
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, httptest.NewRequest(method, "/sales/dump", nil))

	var status TodaySalesDumpStatus
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil {
		t.Fatalf("%s /sales/dump: decode %q: %s", method, w.Body.String(), err)
	}
	return w.Code, status
}

func (f *dumpFixture) waitStopped(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, running, _ := f.store.Running(context.Background(), dumpstatus.Sales); !running {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the sync is still running")
}

// A sync starts one background dump of today's sales, a second request joins
// it, and the status reports it running until it ends and records the dump.
func TestDumpTodaySalesRunsOnceAndRecordsSuccess(t *testing.T) {
	f := newDumpFixture(t)

	code, status := f.do(t, http.MethodPost)
	if code != http.StatusAccepted || !status.Running || status.StartedAt == nil {
		t.Fatalf("first sync: got %d %+v, want 202 running", code, status)
	}

	<-f.calls

	code, second := f.do(t, http.MethodPost)
	if code != http.StatusAccepted || !second.Running || !second.StartedAt.Equal(*status.StartedAt) {
		t.Fatalf("second sync: got %d %+v, want 202 joining the first", code, second)
	}

	code, got := f.do(t, http.MethodGet)
	if code != http.StatusOK || !got.Running || got.LastSyncedAt != nil {
		t.Fatalf("status while running: got %d %+v", code, got)
	}

	f.release <- nil
	<-f.done
	f.waitStopped(t)

	select {
	case <-f.calls:
		t.Fatal("the second request started another dump")
	default:
	}

	code, got = f.do(t, http.MethodGet)
	if code != http.StatusOK || got.Running || got.LastSyncedAt == nil || got.LastSyncedAt.Before(status.StartedAt.Add(-time.Second)) {
		t.Fatalf("status after the sync: got %d %+v, want stopped with a recent lastSyncedAt", code, got)
	}

	// Right after a dump, a sync starts nothing.
	code, got = f.do(t, http.MethodPost)
	if code != http.StatusOK || got.Running || got.LastSyncedAt == nil {
		t.Fatalf("sync within the cooldown: got %d %+v, want 200 not running", code, got)
	}
	select {
	case <-f.calls:
		t.Fatal("a sync within the cooldown started a dump")
	default:
	}
}

// A failed sync stops running without recording a dump, and the next request
// can start again.
func TestDumpTodaySalesFailureRecordsNothing(t *testing.T) {
	f := newDumpFixture(t)

	if code, _ := f.do(t, http.MethodPost); code != http.StatusAccepted {
		t.Fatalf("sync: got %d, want 202", code)
	}
	<-f.calls
	f.release <- errors.New("vmedis is down")
	<-f.done
	f.waitStopped(t)

	code, got := f.do(t, http.MethodGet)
	if code != http.StatusOK || got.Running || got.LastSyncedAt != nil {
		t.Fatalf("status after a failure: got %d %+v, want stopped and never synced", code, got)
	}

	if code, _ := f.do(t, http.MethodPost); code != http.StatusAccepted {
		t.Fatalf("sync after a failure: got %d, want 202", code)
	}
	<-f.calls
	f.release <- nil
	<-f.done
	f.waitStopped(t)
}

// An old dump doesn't hold a sync back.
func TestDumpTodaySalesAfterCooldown(t *testing.T) {
	f := newDumpFixture(t)

	old := time.Now().Add(-todayDumpCooldown - time.Minute)
	if err := f.store.MarkSuccess(context.Background(), dumpstatus.Sales, old); err != nil {
		t.Fatal(err)
	}

	code, got := f.do(t, http.MethodPost)
	if code != http.StatusAccepted || !got.Running || got.LastSyncedAt == nil {
		t.Fatalf("sync after an old dump: got %d %+v, want 202 running with the old lastSyncedAt", code, got)
	}
	<-f.calls
	f.release <- nil
	<-f.done
	f.waitStopped(t)
}

func TestDumpTodaySalesWithoutStore(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	h := NewApiHandler(NewService(nil, nil, nil, nil))
	router.POST("/sales/dump", h.DumpTodaySales)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/sales/dump", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", w.Code)
	}
}
