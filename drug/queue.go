package drug

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/turfaa/vmedis-proxy-api/database/models"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

const (
	KeyKindVmedisID   = "vmedis_id"
	KeyKindVmedisCode = "vmedis_code"

	// refreshJobsChannel is the Postgres NOTIFY channel that wakes the
	// consumers when jobs are enqueued.
	refreshJobsChannel = "drug_refresh_jobs"

	enqueueBatchSize = 500
)

// RefreshByVmedisID asks for the drug with this Vmedis ID to be refreshed.
type RefreshByVmedisID struct {
	RequestKey string
	VmedisID   int64
}

// RefreshByVmedisCode asks for the drug with this Vmedis code to be refreshed.
type RefreshByVmedisCode struct {
	RequestKey string
	VmedisCode string
}

// Queue enqueues drug refresh jobs in the drug_refresh_jobs table, which the
// drug refresh consumer works through.
type Queue struct {
	db    *gorm.DB
	cache *Cache
	now   func() time.Time
}

// EnqueueRefreshByVmedisID enqueues a refresh of each drug. A drug that is
// already pending is not enqueued again.
func (q *Queue) EnqueueRefreshByVmedisID(ctx context.Context, requests []RefreshByVmedisID) error {
	jobs := make([]models.DrugRefreshJob, 0, len(requests))
	for _, r := range requests {
		jobs = append(jobs, q.newJob(ctx, KeyKindVmedisID, strconv.FormatInt(r.VmedisID, 10), r.RequestKey))
	}

	return q.insert(ctx, jobs)
}

// EnqueueRefreshByVmedisCode enqueues a refresh of each drug whose request key
// was not enqueued before, so dumps that read the same sale again don't
// refresh its drugs again. A drug that is already pending is not enqueued
// again.
func (q *Queue) EnqueueRefreshByVmedisCode(ctx context.Context, requests []RefreshByVmedisCode) error {
	if len(requests) == 0 {
		return nil
	}

	requestKeys := make([]string, len(requests))
	for i, r := range requests {
		requestKeys[i] = r.RequestKey
	}

	unqueued := requestKeys
	if q.cache != nil {
		var err error
		unqueued, err = q.cache.UnqueuedVmedisCodeRequestKeys(ctx, requestKeys)
		if err != nil {
			return fmt.Errorf("filter queued request keys: %w", err)
		}
	}

	isUnqueued := make(map[string]bool, len(unqueued))
	for _, k := range unqueued {
		isUnqueued[k] = true
	}

	jobs := make([]models.DrugRefreshJob, 0, len(unqueued))
	for _, r := range requests {
		if isUnqueued[r.RequestKey] {
			jobs = append(jobs, q.newJob(ctx, KeyKindVmedisCode, r.VmedisCode, r.RequestKey))
		}
	}

	if err := q.insert(ctx, jobs); err != nil {
		return err
	}

	// After the insert, and not an error: if marking fails, the next dump
	// enqueues them again, which is harmless.
	if q.cache != nil && len(unqueued) > 0 {
		if err := q.cache.MarkVmedisCodeRequestKeysQueued(ctx, unqueued); err != nil {
			telemetry.Printf(ctx, "Marking %d request keys queued: %s", len(unqueued), err)
		}
	}

	return nil
}

func (q *Queue) newJob(ctx context.Context, keyKind, key, requestKey string) models.DrugRefreshJob {
	carrier := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, carrier)

	now := q.now()
	return models.DrugRefreshJob{
		KeyKind:     keyKind,
		Key:         key,
		RequestKey:  requestKey,
		Traceparent: carrier.Get("traceparent"),
		EnqueuedAt:  now,
		AvailableAt: now,
	}
}

// insert adds the jobs, skipping drugs that are already pending, and wakes the
// consumers.
func (q *Queue) insert(ctx context.Context, jobs []models.DrugRefreshJob) error {
	jobs = uniqueJobs(jobs)
	if len(jobs) == 0 {
		return nil
	}

	err := q.db.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns:     []clause.Column{{Name: "key_kind"}, {Name: "key"}},
			TargetWhere: clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: "failed_at IS NULL"}}},
			DoNothing:   true,
		}).
		CreateInBatches(&jobs, enqueueBatchSize).
		Error
	if err != nil {
		return fmt.Errorf("insert %d drug refresh jobs: %w", len(jobs), err)
	}

	if isPostgres(q.db) {
		if err := q.db.WithContext(ctx).Exec("SELECT pg_notify(?, '')", refreshJobsChannel).Error; err != nil {
			// Not an error: the consumers poll as well, so they only pick
			// the jobs up later.
			telemetry.Printf(ctx, "Notifying %s: %s", refreshJobsChannel, err)
		}
	}

	return nil
}

// uniqueJobs keeps the first job of each drug: a dump often names a drug many
// times, and one refresh covers them all.
func uniqueJobs(jobs []models.DrugRefreshJob) []models.DrugRefreshJob {
	type drugKey struct{ kind, key string }

	seen := make(map[drugKey]bool, len(jobs))
	unique := jobs[:0]
	for _, j := range jobs {
		k := drugKey{j.KeyKind, j.Key}
		if seen[k] {
			continue
		}
		seen[k] = true
		unique = append(unique, j)
	}

	return unique
}

func isPostgres(db *gorm.DB) bool {
	return db.Dialector.Name() == "postgres"
}

// NewQueue creates a Queue. cache may be nil, then every request is enqueued.
func NewQueue(db *gorm.DB, cache *Cache) *Queue {
	return &Queue{
		db:    db,
		cache: cache,
		now:   time.Now,
	}
}
