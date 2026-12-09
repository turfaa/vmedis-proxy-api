package drug

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

const (
	// maxAttempts is how often a job is tried before it is parked as failed.
	maxAttempts = 5
	// Retries wait 1m, 2m, 4m, 8m, ..., at most 30m.
	minRetryBackoff = time.Minute
	maxRetryBackoff = 30 * time.Minute

	// claimLease is how long a claimed job stays hidden from other workers.
	// A worker that dies mid-job leaves it to be claimed again after this.
	claimLease = 5 * time.Minute
	// jobTimeout bounds one job, well within the lease.
	jobTimeout = 2 * time.Minute

	// pollInterval is how often idle workers look for jobs without a NOTIFY,
	// e.g. for jobs whose retry backoff has passed.
	pollInterval = 30 * time.Second

	purgeInterval   = time.Hour
	failedRetention = 30 * 24 * time.Hour
	purgeBatchSize  = 1000

	listenRetryInterval = 5 * time.Second
)

// UpdatedDrugConsumer works through the drug refresh jobs: it re-fetches each
// drug's details from Vmedis and upserts them. Several consumers, in one
// process or many, can run at once: each job is claimed by one of them.
type UpdatedDrugConsumer struct {
	db          *gorm.DB
	service     *Service
	postgresDSN string
	concurrency int
	now         func() time.Time

	wake *broadcaster
}

// Run works until ctx is done, then waits for the jobs in flight.
func (c *UpdatedDrugConsumer) Run(ctx context.Context) {
	unregister, err := registerQueueGauges(c.db)
	if err != nil {
		telemetry.Printf(ctx, "Registering queue gauges: %s", err)
	} else {
		defer unregister()
	}

	var wg sync.WaitGroup

	if c.postgresDSN != "" && isPostgres(c.db) {
		wg.Go(func() { c.listen(ctx) })
	}

	wg.Go(func() { c.purgeLoop(ctx) })

	for range max(c.concurrency, 1) {
		wg.Go(func() { c.work(ctx) })
	}

	wg.Wait()
}

// work claims and processes jobs one at a time until ctx is done.
func (c *UpdatedDrugConsumer) work(ctx context.Context) {
	for ctx.Err() == nil {
		// Taken before claiming, so a NOTIFY during the claim isn't missed.
		woken := c.wake.wait()

		job, err := c.claim(ctx)
		if err != nil && ctx.Err() == nil {
			telemetry.Printf(ctx, "Claiming a drug refresh job: %s", err)
		}

		if job == nil {
			select {
			case <-ctx.Done():
			case <-woken:
			case <-time.After(pollInterval):
			}
			continue
		}

		c.handle(*job)
	}
}

// claim takes the next available job, if any, for claimLease.
func (c *UpdatedDrugConsumer) claim(ctx context.Context) (*models.DrugRefreshJob, error) {
	lock := ""
	if isPostgres(c.db) {
		lock = "FOR UPDATE SKIP LOCKED"
	}

	now := c.now()

	var jobs []models.DrugRefreshJob
	err := c.db.WithContext(ctx).Raw(`
		UPDATE drug_refresh_jobs
		SET available_at = ?, attempts = attempts + 1
		WHERE id = (
			SELECT id FROM drug_refresh_jobs
			WHERE failed_at IS NULL AND available_at <= ?
			ORDER BY available_at, id
			LIMIT 1
			`+lock+`
		)
		RETURNING *`,
		now.Add(claimLease), now,
	).Scan(&jobs).Error
	if err != nil {
		return nil, err
	}

	if len(jobs) == 0 {
		return nil, nil
	}

	return &jobs[0], nil
}

// handle processes a claimed job, then deletes it, retries it later or parks
// it. It runs to the end even when the consumer is stopping, within
// jobTimeout.
func (c *UpdatedDrugConsumer) handle(job models.DrugRefreshJob) {
	if job.Attempts > maxAttempts {
		// Its last attempt never finished, e.g. the pod was killed mid-job.
		c.park(context.Background(), job, errors.New("no attempt finished"))
		return
	}

	err := processJob(job, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, jobTimeout)
		defer cancel()

		return c.process(ctx, job)
	})

	ctx := context.Background()
	if err == nil {
		c.ack(ctx, job, outcomeOK)
	} else if errors.Is(err, ErrDrugNotFound) {
		// Nothing to refresh, e.g. a service ("jasa") on a sale.
		c.ack(ctx, job, outcomeSkipped)
	} else if job.Attempts >= maxAttempts {
		c.park(ctx, job, err)
	} else {
		c.retry(ctx, job, err)
	}
}

func (c *UpdatedDrugConsumer) process(ctx context.Context, job models.DrugRefreshJob) error {
	switch job.KeyKind {
	case KeyKindVmedisCode:
		return c.service.DumpDrugDetailsFromVmedisToDBByVmedisCode(ctx, job.Key)

	case KeyKindVmedisID:
		vmedisID, err := strconv.ParseInt(job.Key, 10, 64)
		if err != nil {
			return fmt.Errorf("parse vmedis id %q: %w", job.Key, err)
		}
		return c.service.DumpDrugDetailsFromVmedisToDBByVmedisID(ctx, vmedisID)

	default:
		return fmt.Errorf("unknown key kind %q", job.KeyKind)
	}
}

// The updates below only apply while the job is still this claim
// (attempts unchanged): if the lease ran out and another worker claimed it,
// that worker owns it now.

func (c *UpdatedDrugConsumer) ack(ctx context.Context, job models.DrugRefreshJob, outcome string) {
	err := c.db.WithContext(ctx).
		Where("id = ? AND attempts = ?", job.ID, job.Attempts).
		Delete(&models.DrugRefreshJob{}).
		Error
	if err != nil {
		// It runs again after the lease, which is harmless.
		telemetry.Printf(ctx, "Deleting drug refresh job %d: %s", job.ID, err)
	}
	recordOutcome(job, outcome)
}

func (c *UpdatedDrugConsumer) retry(ctx context.Context, job models.DrugRefreshJob, cause error) {
	c.update(ctx, job, map[string]any{
		"available_at": c.now().Add(retryBackoff(job.Attempts)),
		"last_error":   cause.Error(),
	})
	recordOutcome(job, outcomeRetry)
}

func (c *UpdatedDrugConsumer) park(ctx context.Context, job models.DrugRefreshJob, cause error) {
	c.update(ctx, job, map[string]any{
		"failed_at":  c.now(),
		"last_error": cause.Error(),
	})
	recordOutcome(job, outcomeFailed)
}

func (c *UpdatedDrugConsumer) update(ctx context.Context, job models.DrugRefreshJob, values map[string]any) {
	err := c.db.WithContext(ctx).
		Model(&models.DrugRefreshJob{}).
		Where("id = ? AND attempts = ?", job.ID, job.Attempts).
		Updates(values).
		Error
	if err != nil {
		// It is claimed again after the lease.
		telemetry.Printf(ctx, "Updating drug refresh job %d: %s", job.ID, err)
	}
}

// retryBackoff is the wait after the given failed attempt.
func retryBackoff(attempt int) time.Duration {
	backoff := minRetryBackoff
	for i := 1; i < attempt && backoff < maxRetryBackoff; i++ {
		backoff *= 2
	}
	return min(backoff, maxRetryBackoff)
}

// purgeLoop deletes old parked jobs now and every purgeInterval. Every
// consumer does it; deleting is idempotent.
func (c *UpdatedDrugConsumer) purgeLoop(ctx context.Context) {
	ticker := time.NewTicker(purgeInterval)
	defer ticker.Stop()

	for {
		deleted, err := c.purge(ctx)
		if err != nil && ctx.Err() == nil {
			telemetry.Printf(ctx, "Purging failed drug refresh jobs: %s", err)
		} else if deleted > 0 {
			telemetry.Printf(ctx, "Purged %d failed drug refresh jobs", deleted)
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// purge deletes the jobs parked more than failedRetention ago, in batches.
func (c *UpdatedDrugConsumer) purge(ctx context.Context) (int64, error) {
	cutoff := c.now().Add(-failedRetention)

	var total int64
	for {
		res := c.db.WithContext(ctx).Exec(`
			DELETE FROM drug_refresh_jobs
			WHERE id IN (
				SELECT id FROM drug_refresh_jobs
				WHERE failed_at IS NOT NULL AND failed_at < ?
				LIMIT ?
			)`,
			cutoff, purgeBatchSize,
		)
		if res.Error != nil {
			return total, res.Error
		}

		total += res.RowsAffected
		if res.RowsAffected < purgeBatchSize {
			return total, nil
		}
	}
}

// listen wakes the workers on every NOTIFY of refreshJobsChannel, so jobs are
// picked up within moments of being enqueued. It reconnects until ctx is done.
func (c *UpdatedDrugConsumer) listen(ctx context.Context) {
	for {
		err := c.listenOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		telemetry.Printf(ctx, "Listening on %s, reconnecting: %s", refreshJobsChannel, err)

		select {
		case <-ctx.Done():
			return
		case <-time.After(listenRetryInterval):
		}
	}
}

func (c *UpdatedDrugConsumer) listenOnce(ctx context.Context) error {
	conn, err := pgx.Connect(ctx, c.postgresDSN)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer conn.Close(context.Background())

	if _, err := conn.Exec(ctx, "LISTEN "+refreshJobsChannel); err != nil {
		return fmt.Errorf("listen: %w", err)
	}

	// Jobs may have been enqueued while not listening.
	c.wake.broadcast()

	for {
		if _, err := conn.WaitForNotification(ctx); err != nil {
			return fmt.Errorf("wait for notification: %w", err)
		}
		c.wake.broadcast()
	}
}

// broadcaster wakes every goroutine waiting on it.
type broadcaster struct {
	mu sync.Mutex
	ch chan struct{}
}

func newBroadcaster() *broadcaster {
	return &broadcaster{ch: make(chan struct{})}
}

// wait returns a channel that is closed at the next broadcast.
func (b *broadcaster) wait() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ch
}

func (b *broadcaster) broadcast() {
	b.mu.Lock()
	defer b.mu.Unlock()
	close(b.ch)
	b.ch = make(chan struct{})
}

// NewUpdatedDrugsConsumer creates the drug refresh consumer.
func NewUpdatedDrugsConsumer(config ConsumerConfig) *UpdatedDrugConsumer {
	return &UpdatedDrugConsumer{
		db:          config.DB,
		service:     NewService(config.RedisClient, config.DB, config.VmedisClient),
		postgresDSN: config.PostgresDSN,
		concurrency: config.Concurrency,
		now:         time.Now,
		wake:        newBroadcaster(),
	}
}
