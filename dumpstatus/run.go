package dumpstatus

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

// On-demand runs of a dump: at most one run of each dump goes at a time,
// across every replica. The running mark in Redis is a short lease that the
// run's goroutine renews, so a run whose process dies frees the dump within
// runLease. A stop request is a second key the run checks on each renewal.

const (
	// runLease is how long a running mark lives without being renewed.
	runLease = 30 * time.Second
	// runHeartbeat is how often a run renews its mark and checks for a stop.
	runHeartbeat = 2 * time.Second

	// runCooldown is how recent a successful run over the same dates (or,
	// for today alone, any success of the dump) can be for a request to
	// start none: the data is as fresh as a new run would make it.
	runCooldown = time.Minute

	// runBaseTimeout bounds a run of one day; each further day adds
	// runTimeoutPerDay, up to runMaxTimeout.
	runBaseTimeout   = 5 * time.Minute
	runTimeoutPerDay = time.Minute
	runMaxTimeout    = time.Hour

	// MaxRunDays is the longest date range one run may cover.
	MaxRunDays = 366
)

var (
	// ErrRunConflict is returned when another run of the dump, over dates
	// that don't cover the requested ones, is going on.
	ErrRunConflict = errors.New("another dump over other dates is running")
	// ErrInvalidRange is returned for a range that ends before it starts or
	// is longer than MaxRunDays.
	ErrInvalidRange = errors.New("invalid date range")
	// ErrUnavailable is returned when there is no store to run with.
	ErrUnavailable = errors.New("the on-demand dump is not available: the dump status store is not configured")

	errStopped = errors.New("stopped on request")
)

// Run is one on-demand run of a dump.
type Run struct {
	// ID tells runs apart: it is what owns the running mark.
	ID string `json:"id"`
	// From and Until are the dates the run dumps, inclusive (YYYY-MM-DD).
	From      string    `json:"from"`
	Until     string    `json:"until"`
	StartedAt time.Time `json:"startedAt"`
}

// Covers tells whether the run dumps every date from from to until.
func (r Run) Covers(from, until string) bool {
	return r.From <= from && until <= r.Until
}

// Outcome is how a run ended.
type Outcome string

const (
	OutcomeSucceeded Outcome = "succeeded"
	OutcomeFailed    Outcome = "failed"
	OutcomeStopped   Outcome = "stopped"
)

// RunResult is a finished run.
type RunResult struct {
	Run
	FinishedAt time.Time `json:"finishedAt"`
	Outcome    Outcome   `json:"outcome"`
	// Error tells why a failed run failed.
	Error string `json:"error,omitempty"`
}

// RunStatus is the state of a dump's on-demand runs, as the dump APIs
// answer it.
type RunStatus struct {
	Running bool `json:"running"`
	// From, Until and StartedAt describe the running run. Nil when none runs.
	From      *string    `json:"from"`
	Until     *string    `json:"until"`
	StartedAt *time.Time `json:"startedAt"`
	// StopRequested is true when the running run was asked to stop and
	// hasn't yet.
	StopRequested bool `json:"stopRequested"`
	// LastSyncedAt is when the dump (scheduled or on demand) last succeeded
	// over dates up to today. Nil when unknown.
	LastSyncedAt *time.Time `json:"lastSyncedAt"`
	// LastRun is the last finished on-demand run. Nil when none is recorded.
	LastRun *RunResult `json:"lastRun"`
}

// RunFunc dumps the dates from from to until (both at midnight). It must
// return soon after its context is done.
type RunFunc func(ctx context.Context, from, until time.Time) error

// renewRunScript renews the running mark only if the run still owns it, and
// tells whether a stop was requested for it: 0 lost, 1 renewed, 2 stop.
var renewRunScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) ~= ARGV[1] then
	return 0
end
redis.call("PEXPIRE", KEYS[1], ARGV[2])
if redis.call("GET", KEYS[2]) == ARGV[1] then
	return 2
end
return 1
`)

// finishRunScript records a run's result and deletes its running mark and
// stop request, only if the run still owns the mark.
var finishRunScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
	redis.call("SET", KEYS[3], ARGV[2])
	redis.call("DEL", KEYS[1])
	redis.call("DEL", KEYS[2])
	return 1
end
return 0
`)

// stopRunScript asks the running run to stop, if it is the given one.
var stopRunScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
	redis.call("SET", KEYS[2], ARGV[1], "PX", ARGV[2])
	return 1
end
return 0
`)

// StartRun starts dumping the dates from from to until in the background
// with fn, unless the data is already fresh or another run goes on:
//   - another run covering these dates is joined: its status is returned;
//   - another run over other dates fails with ErrRunConflict (and the
//     status, to show which);
//   - a run over the same dates that succeeded within runCooldown, or for
//     today alone any success of the dump in that time, starts nothing.
//
// A successful run over dates up to today records the dump's success.
func (s *Store) StartRun(ctx context.Context, dump Dump, from, until time.Time, fn RunFunc) (_ RunStatus, err error) {
	ctx, span := telemetry.StartSpan(ctx, "dumpstatus.Store.StartRun", append(telemetry.DateRange(from.Format(time.DateOnly), until.Format(time.DateOnly)), dumpAttr(dump))...)
	defer telemetry.EndSpan(span, &err)

	if s == nil {
		return RunStatus{}, ErrUnavailable
	}

	from, until = dateOf(from), dateOf(until)
	if until.Before(from) {
		return RunStatus{}, fmt.Errorf("%w: %s is before %s", ErrInvalidRange, until.Format(time.DateOnly), from.Format(time.DateOnly))
	}
	days := daysBetween(from, until) + 1
	if days > MaxRunDays {
		return RunStatus{}, fmt.Errorf("%w: %d days, at most %d", ErrInvalidRange, days, MaxRunDays)
	}

	fromDate, untilDate := from.Format(time.DateOnly), until.Format(time.DateOnly)

	running, ok, err := s.running(ctx, dump)
	if err != nil {
		return RunStatus{}, err
	}
	if ok {
		return s.joinOrConflict(ctx, dump, running, fromDate, untilDate)
	}

	fresh, err := s.isFresh(ctx, dump, fromDate, untilDate)
	if err != nil {
		return RunStatus{}, err
	}
	if fresh {
		return s.RunStatus(ctx, dump)
	}

	run := Run{
		ID:        newRunID(),
		From:      fromDate,
		Until:     untilDate,
		StartedAt: time.Now().Truncate(time.Second),
	}
	token, err := json.Marshal(run)
	if err != nil {
		return RunStatus{}, fmt.Errorf("encode run of %s dump: %w", dump, err)
	}

	started, err := s.redis.SetNX(ctx, runKey(dump), string(token), runLease).Result()
	if err != nil {
		return RunStatus{}, fmt.Errorf("start run of %s dump: %w", dump, err)
	}
	if !started {
		// Another run started in between.
		running, ok, err := s.running(ctx, dump)
		if err != nil {
			return RunStatus{}, err
		}
		if !ok {
			return s.RunStatus(ctx, dump)
		}
		return s.joinOrConflict(ctx, dump, running, fromDate, untilDate)
	}

	span.SetAttributes(attribute.String("apotek.dump.run_id", run.ID), attribute.Bool("apotek.dump.started", true))

	// The run outlives the request: keep its trace, not its cancellation.
	go s.run(context.WithoutCancel(ctx), dump, run, string(token), from, until, runTimeout(days), fn)

	return s.RunStatus(ctx, dump)
}

func (s *Store) joinOrConflict(ctx context.Context, dump Dump, running Run, from, until string) (_ RunStatus, err error) {
	ctx, span := telemetry.StartSpan(ctx, "dumpstatus.Store.joinOrConflict", dumpAttr(dump), attribute.String("apotek.dump.run_id", running.ID))
	defer telemetry.EndSpan(span, &err)

	status, err := s.RunStatus(ctx, dump)
	if err != nil {
		return RunStatus{}, err
	}
	if running.Covers(from, until) && !status.StopRequested {
		span.SetAttributes(attribute.Bool("apotek.dump.joined", true))
		return status, nil
	}
	return status, ErrRunConflict
}

func (s *Store) isFresh(ctx context.Context, dump Dump, from, until string) (fresh bool, err error) {
	ctx, span := telemetry.StartSpan(ctx, "dumpstatus.Store.isFresh", append(telemetry.DateRange(from, until), dumpAttr(dump))...)
	defer func() {
		span.SetAttributes(attribute.Bool("apotek.dump.fresh", fresh))
		telemetry.EndSpan(span, &err)
	}()

	today := time.Now().Format(time.DateOnly)
	if from == today && until == today {
		last, ok, err := s.LastSuccess(ctx, dump)
		if err != nil {
			return false, err
		}
		if ok && time.Since(last) < runCooldown {
			return true, nil
		}
	}

	last, ok, err := s.LastRun(ctx, dump)
	if err != nil {
		return false, err
	}
	return ok && last.Outcome == OutcomeSucceeded && last.Covers(from, until) && time.Since(last.FinishedAt) < runCooldown, nil
}

// StopRun asks the running run to stop, and returns the status. Asking when
// none runs does nothing. The run stops within runHeartbeat, or as soon as
// its dump notices that its context is done.
func (s *Store) StopRun(ctx context.Context, dump Dump) (_ RunStatus, err error) {
	ctx, span := telemetry.StartSpan(ctx, "dumpstatus.Store.StopRun", dumpAttr(dump))
	defer telemetry.EndSpan(span, &err)

	if s == nil {
		return RunStatus{}, ErrUnavailable
	}

	raw, err := s.redis.Get(ctx, runKey(dump)).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return RunStatus{}, fmt.Errorf("get run of %s dump: %w", dump, err)
	}
	if err == nil {
		if err := stopRunScript.Run(ctx, s.redis, []string{runKey(dump), stopKey(dump)}, raw, runLease.Milliseconds()).Err(); err != nil && !errors.Is(err, redis.Nil) {
			return RunStatus{}, fmt.Errorf("stop run of %s dump: %w", dump, err)
		}
	}

	return s.RunStatus(ctx, dump)
}

// RunStatus reports the running run, if any, the last finished one and when
// the dump last succeeded.
func (s *Store) RunStatus(ctx context.Context, dump Dump) (status RunStatus, err error) {
	ctx, span := telemetry.StartSpan(ctx, "dumpstatus.Store.RunStatus", dumpAttr(dump))
	defer func() {
		span.SetAttributes(attribute.Bool("apotek.dump.running", status.Running), attribute.Bool("apotek.dump.stop_requested", status.StopRequested))
		telemetry.EndSpan(span, &err)
	}()

	if s == nil {
		return RunStatus{}, ErrUnavailable
	}

	raw, err := s.redis.Get(ctx, runKey(dump)).Result()
	if err != nil && !errors.Is(err, redis.Nil) {
		return RunStatus{}, fmt.Errorf("get run of %s dump: %w", dump, err)
	}
	err = nil
	if raw != "" {
		var run Run
		if err := json.Unmarshal([]byte(raw), &run); err != nil {
			return RunStatus{}, fmt.Errorf("decode run of %s dump: %w", dump, err)
		}
		status.Running = true
		status.From = &run.From
		status.Until = &run.Until
		status.StartedAt = &run.StartedAt

		stop, err := s.redis.Get(ctx, stopKey(dump)).Result()
		if err != nil && !errors.Is(err, redis.Nil) {
			return RunStatus{}, fmt.Errorf("get stop request of %s dump: %w", dump, err)
		}
		status.StopRequested = err == nil && stop == raw
		err = nil
	}

	last, ok, err := s.LastSuccess(ctx, dump)
	if err != nil {
		return RunStatus{}, err
	}
	if ok {
		status.LastSyncedAt = &last
	}

	lastRun, ok, err := s.LastRun(ctx, dump)
	if err != nil {
		return RunStatus{}, err
	}
	if ok {
		status.LastRun = &lastRun
	}

	return status, nil
}

// LastRun returns the last finished on-demand run of the dump.
func (s *Store) LastRun(ctx context.Context, dump Dump) (_ RunResult, _ bool, err error) {
	ctx, span := telemetry.StartSpan(ctx, "dumpstatus.Store.LastRun", dumpAttr(dump))
	defer telemetry.EndSpan(span, &err)

	raw, err := s.redis.Get(ctx, lastRunKey(dump)).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return RunResult{}, false, nil
		}
		return RunResult{}, false, fmt.Errorf("get last run of %s dump: %w", dump, err)
	}

	var result RunResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		return RunResult{}, false, fmt.Errorf("decode last run of %s dump: %w", dump, err)
	}
	return result, true, nil
}

func (s *Store) running(ctx context.Context, dump Dump) (_ Run, ok bool, err error) {
	ctx, span := telemetry.StartSpan(ctx, "dumpstatus.Store.running", dumpAttr(dump))
	defer func() {
		span.SetAttributes(attribute.Bool("apotek.dump.running", ok))
		telemetry.EndSpan(span, &err)
	}()

	raw, err := s.redis.Get(ctx, runKey(dump)).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return Run{}, false, nil
		}
		return Run{}, false, fmt.Errorf("get run of %s dump: %w", dump, err)
	}

	var run Run
	if err := json.Unmarshal([]byte(raw), &run); err != nil {
		return Run{}, false, fmt.Errorf("decode run of %s dump: %w", dump, err)
	}
	return run, true, nil
}

func (s *Store) run(ctx context.Context, dump Dump, run Run, token string, from, until time.Time, timeout time.Duration, fn RunFunc) {
	// A new trace linked to the request's: the run outlives the request.
	ctx, span := telemetry.Tracer().Start(context.WithoutCancel(ctx), "dumpstatus.Store.run",
		trace.WithNewRoot(),
		trace.WithLinks(trace.LinkFromContext(ctx)),
		trace.WithAttributes(append(telemetry.DateRange(run.From, run.Until),
			dumpAttr(dump),
			attribute.String("apotek.dump.run_id", run.ID),
			attribute.Int64("apotek.dump.timeout_ms", timeout.Milliseconds()),
		)...),
	)
	var runErr error
	defer telemetry.EndSpan(span, &runErr)

	telemetry.Printf(ctx, "Dumping %s from %s to %s on request", dump, run.From, run.Until)

	dumpCtx, cancelTimeout := context.WithTimeout(ctx, timeout)
	defer cancelTimeout()
	dumpCtx, cancel := context.WithCancelCause(dumpCtx)
	defer cancel(nil)

	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		s.heartbeat(dumpCtx, dump, token, cancel)
	}()

	err := fn(dumpCtx, from, until)
	runErr = err
	cause := context.Cause(dumpCtx)
	cancel(nil)
	<-heartbeatDone

	result := RunResult{Run: run, FinishedAt: time.Now(), Outcome: OutcomeSucceeded}
	defer func() { span.SetAttributes(attribute.String("apotek.dump.outcome", string(result.Outcome))) }()
	switch {
	case errors.Is(cause, errStopped):
		result.Outcome = OutcomeStopped
		runErr = nil
		telemetry.Printf(ctx, "Stopped the %s dump from %s to %s on request", dump, run.From, run.Until)
	case err != nil:
		result.Outcome = OutcomeFailed
		result.Error = err.Error()
		if errors.Is(cause, context.DeadlineExceeded) {
			result.Error = fmt.Sprintf("timed out after %s: %s", timeout, err)
		}
		telemetry.Printf(ctx, "Failed to dump %s from %s to %s on request: %s", dump, run.From, run.Until, err)
	default:
		telemetry.Printf(ctx, "Dumped %s from %s to %s on request", dump, run.From, run.Until)
		if !until.Before(dateOf(time.Now())) {
			if err := s.MarkSuccess(ctx, dump, result.FinishedAt); err != nil {
				telemetry.Printf(ctx, "Failed to record the %s dump success: %s", dump, err)
			}
		}
	}

	encoded, err := json.Marshal(result)
	if err != nil {
		telemetry.Printf(ctx, "Failed to encode the %s dump result: %s", dump, err)
		return
	}
	if err := finishRunScript.Run(ctx, s.redis, []string{runKey(dump), stopKey(dump), lastRunKey(dump)}, token, string(encoded)).Err(); err != nil && !errors.Is(err, redis.Nil) {
		telemetry.Printf(ctx, "Failed to finish the %s dump run: %s", dump, err)
	}
}

// heartbeat renews the run's mark until ctx is done, and cancels the run
// when a stop is requested or the mark is lost.
func (s *Store) heartbeat(ctx context.Context, dump Dump, token string, cancel context.CancelCauseFunc) {
	ticker := time.NewTicker(runHeartbeat)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}

		res, err := renewRunScript.Run(context.WithoutCancel(ctx), s.redis, []string{runKey(dump), stopKey(dump)}, token, runLease.Milliseconds()).Int()
		if err != nil {
			// A blip: the lease outlives a few missed renewals.
			telemetry.Printf(ctx, "Failed to renew the %s dump run: %s", dump, err)
			continue
		}

		switch res {
		case 0:
			cancel(errors.New("lost the running mark"))
			return
		case 2:
			cancel(errStopped)
			return
		}
	}
}

func runTimeout(days int) time.Duration {
	return min(runBaseTimeout+time.Duration(days-1)*runTimeoutPerDay, runMaxTimeout)
}

func dateOf(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

func daysBetween(from, until time.Time) int {
	return int(time.Date(until.Year(), until.Month(), until.Day(), 12, 0, 0, 0, time.UTC).
		Sub(time.Date(from.Year(), from.Month(), from.Day(), 12, 0, 0, 0, time.UTC)).Hours() / 24)
}

func newRunID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func runKey(dump Dump) string {
	return "dump:running:" + string(dump)
}

func stopKey(dump Dump) string {
	return "dump:stop:" + string(dump)
}

func lastRunKey(dump Dump) string {
	return "dump:last_run:" + string(dump)
}

// RespondRun answers a dump API call with the run status: 202 while a run
// goes on, 200 otherwise; 409 with the status for ErrRunConflict, 400 for
// ErrInvalidRange, 503 for ErrUnavailable.
func RespondRun(c *gin.Context, status RunStatus, err error) {
	switch {
	case errors.Is(err, ErrRunConflict):
		_ = c.Error(err)
		c.JSON(http.StatusConflict, runConflict{RunStatus: status, Error: err.Error()})
	case errors.Is(err, ErrInvalidRange):
		gin2.RespondError(c, http.StatusBadRequest, err)
	case errors.Is(err, ErrUnavailable):
		gin2.RespondError(c, http.StatusServiceUnavailable, err)
	case err != nil:
		gin2.RespondError(c, http.StatusInternalServerError, err)
	case status.Running:
		c.JSON(http.StatusAccepted, status)
	default:
		c.JSON(http.StatusOK, status)
	}
}

type runConflict struct {
	RunStatus
	Error string `json:"error"`
}

func dumpAttr(dump Dump) attribute.KeyValue {
	return attribute.String("apotek.dump", string(dump))
}
