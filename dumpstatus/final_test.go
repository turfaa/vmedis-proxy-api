package dumpstatus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func jan(d int) time.Time { return time.Date(2027, 1, d, 0, 0, 0, 0, time.Local) }

func finalThrough(t *testing.T, s *Store) string {
	t.Helper()
	date, ok, err := s.FinalThrough(context.Background())
	if err != nil {
		t.Fatalf("FinalThrough: %v", err)
	}
	if !ok {
		return ""
	}
	return date.Format(time.DateOnly)
}

// TestExtendFinal checks that finalThrough only moves forward, and only over
// dates that join on to the ones already final.
func TestExtendFinal(t *testing.T) {
	ctx := context.Background()
	s := NewStore(redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()}))

	if got := finalThrough(t, s); got != "" {
		t.Fatalf("finalThrough before any run = %q, want none", got)
	}

	steps := []struct {
		name        string
		from, until time.Time
		gap         bool
		want        string
	}{
		{"first run starts the record", jan(1), jan(5), false, "2027-01-05"},
		{"the next day joins on", jan(6), jan(6), false, "2027-01-06"},
		{"an overlap extends", jan(3), jan(8), false, "2027-01-08"},
		{"an older range doesn't move it back", jan(1), jan(2), false, "2027-01-08"},
		{"a gap is refused", jan(10), jan(12), true, "2027-01-08"},
		{"a repair from the missing date joins on", jan(9), jan(12), false, "2027-01-12"},
	}
	for _, step := range steps {
		err := s.ExtendFinal(ctx, step.from, step.until)
		if errors.Is(err, ErrFinalGap) != step.gap || (err != nil && !step.gap) {
			t.Errorf("%s: err = %v, want gap %v", step.name, err, step.gap)
		}
		if got := finalThrough(t, s); got != step.want {
			t.Errorf("%s: finalThrough = %s, want %s", step.name, got, step.want)
		}
	}
}
