package sale

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/turfaa/vmedis-proxy-api/dumpstatus"
	vmedisv2 "github.com/turfaa/vmedis-proxy-api/vmedis/v2"
)

type finalizeFixture struct {
	*returnsDumpFixture
	lastDumps *dumpstatus.Store
	// sales is what the fake Vmedis has; failSalesOn makes that date fail.
	sales       []vmedisv2.Sale
	failSalesOn time.Time
}

func newFinalizeFixture(t *testing.T) *finalizeFixture {
	t.Helper()

	f := &finalizeFixture{
		returnsDumpFixture: newReturnsDumpFixture(t),
		lastDumps:          dumpstatus.NewStore(redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})),
	}
	f.service.WithLastDumps(f.lastDumps)
	f.service.getSales = func(_ context.Context, from, until time.Time) ([]vmedisv2.Sale, error) {
		if from.Equal(f.failSalesOn) {
			return nil, errors.New("vmedis is down")
		}
		var got []vmedisv2.Sale
		for _, s := range f.sales {
			if !s.Date.Before(from) && s.Date.Before(beginningOfDay(until).AddDate(0, 0, 1)) {
				got = append(got, s)
			}
		}
		return got, nil
	}
	return f
}

func (f *finalizeFixture) finalThrough(t *testing.T) string {
	t.Helper()
	date, ok, err := f.lastDumps.FinalThrough(context.Background())
	if err != nil {
		t.Fatalf("final through: %v", err)
	}
	if !ok {
		return ""
	}
	return date.Format(time.DateOnly)
}

func finalizeSale(id int, number string, at time.Time, total float64) vmedisv2.Sale {
	return vmedisv2.Sale{ID: id, InvoiceNumber: number, Date: at, Total: total, SaleUnits: []vmedisv2.SaleUnit{
		{IDInSale: 1, DrugCode: "OBT1", Amount: 1, Unit: "Strip", UnitPrice: total, Total: total},
	}}
}

// TestFinalizeSales checks a run adds the sales missed on their day, removes
// those Vmedis no longer has, and copies the returns.
func TestFinalizeSales(t *testing.T) {
	f := newFinalizeFixture(t)
	// The DB has PJ-A and PJ-B on 3 December; Vmedis deleted PJ-B, and PJ-C
	// was missed on its own day.
	f.sales = []vmedisv2.Sale{
		finalizeSale(501, "PJ-A", day(3).Add(9*time.Hour), 50_000),
		finalizeSale(503, "PJ-C", day(4).Add(20*time.Hour), 7_000),
	}
	f.vmedis = []vmedisv2.SaleReturn{
		testReturn(1, 501, "PJ-A", day(4).Add(8*time.Hour), testReturnUnit(11, "OBT1", 1, 10_000)),
	}

	if err := f.service.FinalizeSales(context.Background(), day(3), day(4), day(5), DefaultDayFinalAfter); err != nil {
		t.Fatalf("finalize: %v", err)
	}

	days, err := f.service.GetNetDaily(context.Background(), day(3), day(4))
	if err != nil {
		t.Fatalf("net daily: %v", err)
	}
	want := []NetDay{
		{Date: "2026-12-03", Sales: 50_000, Returns: 0, Net: 50_000},
		{Date: "2026-12-04", Sales: 7_000, Returns: 10_000, Net: -3_000},
	}
	if len(days) != 2 || days[0] != want[0] || days[1] != want[1] {
		t.Errorf("days = %+v, want %+v", days, want)
	}
	if got := f.finalThrough(t); got != "2026-12-04" {
		t.Errorf("finalThrough = %s, want 2026-12-04", got)
	}
}

// TestFinalizeSalesToday checks when today becomes final: only in a run
// started once the pharmacy has closed.
func TestFinalizeSalesToday(t *testing.T) {
	for _, tt := range []struct {
		startedAt time.Time
		want      string
	}{
		{day(5).Add(21*time.Hour + 29*time.Minute + 59*time.Second), "2026-12-04"},
		{day(5).Add(21*time.Hour + 30*time.Minute), "2026-12-05"},
		{day(5).Add(23*time.Hour + 35*time.Minute), "2026-12-05"},
	} {
		f := newFinalizeFixture(t)
		if err := f.service.FinalizeSales(context.Background(), day(1), day(5), tt.startedAt, DefaultDayFinalAfter); err != nil {
			t.Fatalf("finalize at %s: %v", tt.startedAt, err)
		}
		if got := f.finalThrough(t); got != tt.want {
			t.Errorf("run at %s: finalThrough = %s, want %s", tt.startedAt.Format(time.TimeOnly), got, tt.want)
		}
	}
}

// TestFinalizeSalesOnlyTodayTooEarly checks a run over today alone, before
// closing, finalizes nothing.
func TestFinalizeSalesOnlyTodayTooEarly(t *testing.T) {
	f := newFinalizeFixture(t)
	if err := f.service.FinalizeSales(context.Background(), day(5), day(5), day(5).Add(10*time.Hour), DefaultDayFinalAfter); err != nil {
		t.Fatalf("finalize: %v", err)
	}
	if got := f.finalThrough(t); got != "" {
		t.Errorf("finalThrough = %s, want none", got)
	}
}

// TestFinalizeSalesFailures checks that nothing becomes final when a step
// fails or the dates don't join on to the final ones.
func TestFinalizeSalesFailures(t *testing.T) {
	ctx := context.Background()

	t.Run("sales fail", func(t *testing.T) {
		f := newFinalizeFixture(t)
		f.failSalesOn = day(2)
		if err := f.service.FinalizeSales(ctx, day(1), day(3), day(4), DefaultDayFinalAfter); err == nil {
			t.Error("finalize succeeded, want an error")
		}
		if got := f.finalThrough(t); got != "" {
			t.Errorf("finalThrough = %s, want none", got)
		}
	})

	t.Run("returns fail", func(t *testing.T) {
		f := newFinalizeFixture(t)
		f.incomplete = true
		if err := f.service.FinalizeSales(ctx, day(1), day(3), day(4), DefaultDayFinalAfter); err == nil {
			t.Error("finalize succeeded, want an error")
		}
		if got := f.finalThrough(t); got != "" {
			t.Errorf("finalThrough = %s, want none", got)
		}
	})

	t.Run("gap", func(t *testing.T) {
		f := newFinalizeFixture(t)
		if err := f.service.FinalizeSales(ctx, day(1), day(2), day(4), DefaultDayFinalAfter); err != nil {
			t.Fatalf("first run: %v", err)
		}
		if err := f.service.FinalizeSales(ctx, day(5), day(6), day(7), DefaultDayFinalAfter); !errors.Is(err, dumpstatus.ErrFinalGap) {
			t.Errorf("err = %v, want ErrFinalGap", err)
		}
		if got := f.finalThrough(t); got != "2026-12-02" {
			t.Errorf("finalThrough = %s, want 2026-12-02", got)
		}
	})
}
