package dumpstatus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
)

// finishRunScript deletes a run's key only if it still holds that run's
// start time, so a run that outlived its key can't end a later one.
var finishRunScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
	return redis.call("DEL", KEYS[1])
end
return 0
`)

// TryStartRun marks a run of the dump as started now, unless one is already
// running. The mark expires after ttl, so a run that dies without FinishRun
// doesn't block the next one forever. started is false, and startedAt is the
// running one's start, when another run holds it.
func (s *Store) TryStartRun(ctx context.Context, dump Dump, ttl time.Duration) (startedAt time.Time, started bool, err error) {
	now := time.Now().Truncate(time.Second)

	ok, err := s.redis.SetNX(ctx, runKey(dump), now.Format(time.RFC3339), ttl).Result()
	if err != nil {
		return time.Time{}, false, fmt.Errorf("start run of %s dump: %w", dump, err)
	}
	if ok {
		return now, true, nil
	}

	at, running, err := s.Running(ctx, dump)
	if err != nil {
		return time.Time{}, false, err
	}
	if !running {
		// It ended between the two calls: report it as just started by
		// someone else rather than racing for it again.
		return now, false, nil
	}

	return at, false, nil
}

// FinishRun ends the run that started at startedAt.
func (s *Store) FinishRun(ctx context.Context, dump Dump, startedAt time.Time) error {
	if err := finishRunScript.Run(ctx, s.redis, []string{runKey(dump)}, startedAt.Format(time.RFC3339)).Err(); err != nil {
		return fmt.Errorf("finish run of %s dump: %w", dump, err)
	}

	return nil
}

// Running tells whether a run of the dump started with TryStartRun is going
// on, and when it started.
func (s *Store) Running(ctx context.Context, dump Dump) (startedAt time.Time, running bool, err error) {
	raw, err := s.redis.Get(ctx, runKey(dump)).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return time.Time{}, false, nil
		}

		return time.Time{}, false, fmt.Errorf("get run of %s dump: %w", dump, err)
	}

	at, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("parse run of %s dump %q: %w", dump, raw, err)
	}

	return at, true, nil
}

func runKey(dump Dump) string {
	return "dump:running:" + string(dump)
}
