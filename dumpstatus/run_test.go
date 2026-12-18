package dumpstatus_test

import (
	"context"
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

func TestRunIsExclusiveUntilFinished(t *testing.T) {
	ctx := context.Background()
	store, _ := newStore(t)

	first, started, err := store.TryStartRun(ctx, dumpstatus.Sales, time.Minute)
	if err != nil || !started {
		t.Fatalf("first start: started=%v err=%v", started, err)
	}

	at, started, err := store.TryStartRun(ctx, dumpstatus.Sales, time.Minute)
	if err != nil || started || !at.Equal(first) {
		t.Fatalf("second start: at=%s started=%v err=%v, want the first run's start", at, started, err)
	}

	// Another dump has its own run.
	if _, started, err := store.TryStartRun(ctx, dumpstatus.Procurements, time.Minute); err != nil || !started {
		t.Fatalf("procurements start: started=%v err=%v", started, err)
	}

	if err := store.FinishRun(ctx, dumpstatus.Sales, first); err != nil {
		t.Fatal(err)
	}
	if _, running, err := store.Running(ctx, dumpstatus.Sales); err != nil || running {
		t.Fatalf("after finish: running=%v err=%v", running, err)
	}
	if _, started, err := store.TryStartRun(ctx, dumpstatus.Sales, time.Minute); err != nil || !started {
		t.Fatalf("start after finish: started=%v err=%v", started, err)
	}
}

// A run that outlived its mark can't end the run that started after it.
func TestFinishRunLeavesALaterRun(t *testing.T) {
	ctx := context.Background()
	store, mr := newStore(t)

	stale, _, err := store.TryStartRun(ctx, dumpstatus.Sales, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	mr.FastForward(2 * time.Minute)

	// Make the later run's start differ from the stale one.
	if err := mr.Set("dump:running:sales", stale.Add(time.Hour).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}

	if err := store.FinishRun(ctx, dumpstatus.Sales, stale); err != nil {
		t.Fatal(err)
	}
	if _, running, err := store.Running(ctx, dumpstatus.Sales); err != nil || !running {
		t.Fatalf("the later run was ended: running=%v err=%v", running, err)
	}
}

func TestRunExpires(t *testing.T) {
	ctx := context.Background()
	store, mr := newStore(t)

	if _, started, err := store.TryStartRun(ctx, dumpstatus.Sales, time.Minute); err != nil || !started {
		t.Fatalf("start: started=%v err=%v", started, err)
	}
	mr.FastForward(2 * time.Minute)

	if _, running, err := store.Running(ctx, dumpstatus.Sales); err != nil || running {
		t.Fatalf("after expiry: running=%v err=%v", running, err)
	}
}
