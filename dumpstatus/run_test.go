package dumpstatus_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
)

func newStore(t *testing.T) (*dumpstatus.Store, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	return dumpstatus.NewStore(client), mr
}

// fakeDump is a RunFunc that reports its calls and ends when released, or
// when its context is done.
type fakeDump struct {
	calls   chan [2]string
	release chan error
}

func newFakeDump() *fakeDump {
	return &fakeDump{calls: make(chan [2]string, 10), release: make(chan error, 10)}
}

func (f *fakeDump) run(ctx context.Context, from, until time.Time) error {
	f.calls <- [2]string{from.Format(time.DateOnly), until.Format(time.DateOnly)}
	select {
	case err := <-f.release:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func date(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.ParseInLocation(time.DateOnly, s, time.Local)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func waitFinished(t *testing.T, store *dumpstatus.Store, dump dumpstatus.Dump) dumpstatus.RunStatus {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		status, err := store.RunStatus(context.Background(), dump)
		if err != nil {
			t.Fatal(err)
		}
		if !status.Running {
			return status
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the run is still going")
	return dumpstatus.RunStatus{}
}

// A run covering the requested dates is joined; one over other dates
// conflicts; another dump has its own run.
func TestStartRunJoinsOrConflicts(t *testing.T) {
	ctx := context.Background()
	store, _ := newStore(t)
	f := newFakeDump()

	status, err := store.StartRun(ctx, dumpstatus.Sales, date(t, "2026-12-01"), date(t, "2026-12-10"), f.run)
	if err != nil || !status.Running || *status.From != "2026-12-01" || *status.Until != "2026-12-10" {
		t.Fatalf("first start: %+v %v", status, err)
	}
	if got := <-f.calls; got != [2]string{"2026-12-01", "2026-12-10"} {
		t.Fatalf("dumped %v", got)
	}

	joined, err := store.StartRun(ctx, dumpstatus.Sales, date(t, "2026-12-03"), date(t, "2026-12-04"), f.run)
	if err != nil || !joined.Running || !joined.StartedAt.Equal(*status.StartedAt) {
		t.Fatalf("covered start: %+v %v, want joining the first", joined, err)
	}

	conflict, err := store.StartRun(ctx, dumpstatus.Sales, date(t, "2026-12-05"), date(t, "2026-12-15"), f.run)
	if !errors.Is(err, dumpstatus.ErrRunConflict) || !conflict.Running || *conflict.From != "2026-12-01" {
		t.Fatalf("other dates: %+v %v, want a conflict showing the running run", conflict, err)
	}

	other := newFakeDump()
	if status, err := store.StartRun(ctx, dumpstatus.Procurements, date(t, "2026-12-05"), date(t, "2026-12-15"), other.run); err != nil || !status.Running {
		t.Fatalf("procurements start: %+v %v", status, err)
	}
	other.release <- nil
	waitFinished(t, store, dumpstatus.Procurements)

	f.release <- nil
	done := waitFinished(t, store, dumpstatus.Sales)
	if done.LastRun == nil || done.LastRun.Outcome != dumpstatus.OutcomeSucceeded || done.LastRun.From != "2026-12-01" {
		t.Fatalf("after the run: %+v", done.LastRun)
	}
	// Past dates don't make today's data fresh.
	if done.LastSyncedAt != nil {
		t.Fatalf("a run over past dates recorded the dump's success at %s", done.LastSyncedAt)
	}
	select {
	case got := <-f.calls:
		t.Fatalf("another dump ran: %v", got)
	default:
	}
}

// A successful run up to today records the dump's success; a request for the
// same dates right after starts nothing.
func TestStartRunRecordsSuccessAndCoolsDown(t *testing.T) {
	ctx := context.Background()
	store, _ := newStore(t)
	f := newFakeDump()
	today := time.Now()

	if _, err := store.StartRun(ctx, dumpstatus.Sales, today, today, f.run); err != nil {
		t.Fatal(err)
	}
	<-f.calls
	f.release <- nil
	done := waitFinished(t, store, dumpstatus.Sales)
	if done.LastSyncedAt == nil || done.LastRun == nil || done.LastRun.Outcome != dumpstatus.OutcomeSucceeded {
		t.Fatalf("after the run: %+v", done)
	}

	again, err := store.StartRun(ctx, dumpstatus.Sales, today, today, f.run)
	if err != nil || again.Running {
		t.Fatalf("within the cooldown: %+v %v, want nothing started", again, err)
	}
	select {
	case <-f.calls:
		t.Fatal("a request within the cooldown started a dump")
	default:
	}

	// Other dates aren't fresh.
	yesterday := today.AddDate(0, 0, -1)
	if status, err := store.StartRun(ctx, dumpstatus.Sales, yesterday, today, f.run); err != nil || !status.Running {
		t.Fatalf("other dates: %+v %v", status, err)
	}
	<-f.calls
	f.release <- nil
	waitFinished(t, store, dumpstatus.Sales)
}

func TestStartRunFailure(t *testing.T) {
	ctx := context.Background()
	store, _ := newStore(t)
	f := newFakeDump()
	today := time.Now()

	if _, err := store.StartRun(ctx, dumpstatus.Sales, today, today, f.run); err != nil {
		t.Fatal(err)
	}
	<-f.calls
	f.release <- errors.New("vmedis is down")
	done := waitFinished(t, store, dumpstatus.Sales)
	if done.LastSyncedAt != nil || done.LastRun == nil || done.LastRun.Outcome != dumpstatus.OutcomeFailed || done.LastRun.Error != "vmedis is down" {
		t.Fatalf("after a failure: %+v %+v", done, done.LastRun)
	}

	// The next request starts again.
	if status, err := store.StartRun(ctx, dumpstatus.Sales, today, today, f.run); err != nil || !status.Running {
		t.Fatalf("after a failure: %+v %v", status, err)
	}
	<-f.calls
	f.release <- nil
	waitFinished(t, store, dumpstatus.Sales)
}

// A stop request cancels the run's context; the run ends as stopped and
// records no success.
func TestStopRun(t *testing.T) {
	ctx := context.Background()
	store, _ := newStore(t)
	f := newFakeDump()
	today := time.Now()

	// Stopping when nothing runs does nothing.
	if status, err := store.StopRun(ctx, dumpstatus.Sales); err != nil || status.Running {
		t.Fatalf("stop with nothing running: %+v %v", status, err)
	}

	if _, err := store.StartRun(ctx, dumpstatus.Sales, today.AddDate(0, 0, -3), today, f.run); err != nil {
		t.Fatal(err)
	}
	<-f.calls

	status, err := store.StopRun(ctx, dumpstatus.Sales)
	if err != nil || !status.Running || !status.StopRequested {
		t.Fatalf("stop: %+v %v, want running with the stop requested", status, err)
	}

	// A run being stopped isn't joined, even for dates it covers.
	if _, err := store.StartRun(ctx, dumpstatus.Sales, today, today, f.run); !errors.Is(err, dumpstatus.ErrRunConflict) {
		t.Fatalf("start while stopping: %v, want a conflict", err)
	}

	done := waitFinished(t, store, dumpstatus.Sales)
	if done.StopRequested || done.LastSyncedAt != nil || done.LastRun == nil || done.LastRun.Outcome != dumpstatus.OutcomeStopped {
		t.Fatalf("after the stop: %+v %+v", done, done.LastRun)
	}

	// The next request starts again.
	if status, err := store.StartRun(ctx, dumpstatus.Sales, today, today, f.run); err != nil || !status.Running {
		t.Fatalf("after a stop: %+v %v", status, err)
	}
	<-f.calls
	f.release <- nil
	waitFinished(t, store, dumpstatus.Sales)
}

// A run whose process died frees the dump once its lease expires.
func TestRunLeaseExpires(t *testing.T) {
	ctx := context.Background()
	store, mr := newStore(t)
	if err := mr.Set("dump:running:sales", `{"id":"dead","from":"2026-12-01","until":"2026-12-01","startedAt":"2026-12-01T10:00:00+07:00"}`); err != nil {
		t.Fatal(err)
	}
	mr.SetTTL("dump:running:sales", 30*time.Second)

	if status, err := store.RunStatus(ctx, dumpstatus.Sales); err != nil || !status.Running {
		t.Fatalf("before expiry: %+v %v", status, err)
	}
	mr.FastForward(time.Minute)
	if status, err := store.RunStatus(ctx, dumpstatus.Sales); err != nil || status.Running {
		t.Fatalf("after expiry: %+v %v", status, err)
	}
}

func TestStartRunRejectsInvalidRanges(t *testing.T) {
	ctx := context.Background()
	store, _ := newStore(t)
	f := newFakeDump()

	if _, err := store.StartRun(ctx, dumpstatus.Sales, date(t, "2026-12-10"), date(t, "2026-12-01"), f.run); !errors.Is(err, dumpstatus.ErrInvalidRange) {
		t.Fatalf("backwards range: %v", err)
	}
	if _, err := store.StartRun(ctx, dumpstatus.Sales, date(t, "2024-01-01"), date(t, "2026-12-01"), f.run); !errors.Is(err, dumpstatus.ErrInvalidRange) {
		t.Fatalf("too long range: %v", err)
	}

	var nilStore *dumpstatus.Store
	if _, err := nilStore.StartRun(ctx, dumpstatus.Sales, time.Now(), time.Now(), f.run); !errors.Is(err, dumpstatus.ErrUnavailable) {
		t.Fatalf("nil store: %v", err)
	}
}
