// Package dumpstatus records when each Vmedis dump last succeeded, so that
// pages built from the dumped data can tell how fresh it is.
package dumpstatus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"
)

// Dump names a dump whose last success is recorded.
type Dump string

const (
	Sales        Dump = "sales"
	Procurements Dump = "procurements"
)

// Store keeps the last successful run of each dump in Redis, without expiry.
type Store struct {
	redis redis.UniversalClient
}

func NewStore(redisClient redis.UniversalClient) *Store {
	return &Store{redis: redisClient}
}

// MarkSuccess records that the dump succeeded at the given time.
func (s *Store) MarkSuccess(ctx context.Context, dump Dump, at time.Time) error {
	if err := s.redis.Set(ctx, key(dump), at.Format(time.RFC3339), 0).Err(); err != nil {
		return fmt.Errorf("set last success of %s dump: %w", dump, err)
	}

	return nil
}

// LastSuccess returns when the dump last succeeded. ok is false when it has
// never been recorded.
func (s *Store) LastSuccess(ctx context.Context, dump Dump) (at time.Time, ok bool, err error) {
	raw, err := s.redis.Get(ctx, key(dump)).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return time.Time{}, false, nil
		}

		return time.Time{}, false, fmt.Errorf("get last success of %s dump: %w", dump, err)
	}

	at, err = time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("parse last success of %s dump %q: %w", dump, raw, err)
	}

	return at, true, nil
}

func key(dump Dump) string {
	return "dump:last_success:" + string(dump)
}

// Freshness returns when the dump last succeeded, and whether data up to
// until is stale: until is today or later and the last success is older than
// staleAfter. A dump never recorded, or a failure to read it, is reported as
// unknown (nil) and not stale, so a missing record doesn't raise an alarm.
func (s *Store) Freshness(ctx context.Context, dump Dump, until time.Time, staleAfter time.Duration) (lastUpdatedAt *time.Time, stale bool) {
	if s == nil {
		return nil, false
	}

	at, ok, err := s.LastSuccess(ctx, dump)
	if err != nil {
		slog.WarnContext(ctx, "Failed to read the last dump success", "dump", dump, "error", err)
		return nil, false
	}
	if !ok {
		return nil, false
	}

	now := time.Now()
	coversToday := !until.Before(time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()))

	return &at, coversToday && now.Sub(at) > staleAfter
}
