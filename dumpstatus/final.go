package dumpstatus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"

	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

// finalThroughKey holds the last date whose sales and returns are final.
const finalThroughKey = "dump:final_through:sales"

// ErrFinalGap is returned when finalized dates don't join on to the dates
// already final: a date in between was never finalized.
var ErrFinalGap = errors.New("the dates don't join on to the dates already final")

// FinalThrough returns the last date whose sales and returns are final: every
// date up to it was copied in full after it ended. ok is false when no date
// was ever finalized.
func (s *Store) FinalThrough(ctx context.Context) (date time.Time, ok bool, err error) {
	ctx, span := telemetry.StartSpan(ctx, "dumpstatus.Store.FinalThrough")
	defer telemetry.EndSpan(span, &err)

	raw, err := s.redis.Get(ctx, finalThroughKey).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return time.Time{}, false, nil
		}
		return time.Time{}, false, fmt.Errorf("get final date: %w", err)
	}

	date, err = time.ParseInLocation(time.DateOnly, raw, time.Local)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("parse final date %q: %w", raw, err)
	}

	return date, true, nil
}

// ExtendFinal records that the sales and returns of the dates from from to
// until are final. The record starts with the first call's dates, never moves
// back, and fails with ErrFinalGap when from is after the day following the
// last final date.
func (s *Store) ExtendFinal(ctx context.Context, from, until time.Time) (err error) {
	ctx, span := telemetry.StartSpan(ctx, "dumpstatus.Store.ExtendFinal", telemetry.DateRange(from.Format(time.DateOnly), until.Format(time.DateOnly))...)
	defer telemetry.EndSpan(span, &err)

	current, ok, err := s.FinalThrough(ctx)
	if err != nil {
		return err
	}

	if ok {
		span.SetAttributes(attribute.String("apotek.dump.final_through", current.Format(time.DateOnly)))

		next := current.AddDate(0, 0, 1)
		if from.After(next) {
			return fmt.Errorf("%w: %s to %s, while the next date to finalize is %s", ErrFinalGap, from.Format(time.DateOnly), until.Format(time.DateOnly), next.Format(time.DateOnly))
		}
		if !until.After(current) {
			return nil
		}
	}

	if err := s.redis.Set(ctx, finalThroughKey, until.Format(time.DateOnly), 0).Err(); err != nil {
		return fmt.Errorf("set final date: %w", err)
	}

	return nil
}
