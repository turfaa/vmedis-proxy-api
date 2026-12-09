package drug

import (
	"context"
	"errors"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/database"
	"github.com/turfaa/vmedis-proxy-api/database/models"
)

type queueTest struct {
	t        *testing.T
	db       *gorm.DB
	queue    *Queue
	consumer *UpdatedDrugConsumer
	now      time.Time
}

// postgresDSNEnv names a Postgres database the tests also run against, e.g.
// "host=localhost user=postgres password=pw dbname=vmedis". Its
// drug_refresh_jobs table is emptied by every test.
const postgresDSNEnv = "VMEDIS_TEST_POSTGRES_DSN"

// forEachDatabase runs test on SQLite, and on Postgres if postgresDSNEnv is set.
func forEachDatabase(t *testing.T, test func(t *testing.T, qt *queueTest)) {
	t.Run("sqlite", func(t *testing.T) {
		db, err := database.SqliteDB(t.TempDir() + "/test.db")
		if err != nil {
			t.Fatalf("open database: %v", err)
		}
		test(t, newQueueTest(t, db, ""))
	})

	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv(postgresDSNEnv)
		if dsn == "" {
			t.Skip(postgresDSNEnv + " is not set")
		}
		test(t, newQueueTest(t, openTestPostgres(t, dsn), dsn))
	})
}

func openTestPostgres(t *testing.T, dsn string) *gorm.DB {
	t.Helper()

	db, err := database.PostgresDB(dsn)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	if err := db.Exec("TRUNCATE drug_refresh_jobs").Error; err != nil {
		t.Fatalf("empty drug_refresh_jobs: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			sqlDB.Close()
		}
	})
	return db
}

func newQueueTest(t *testing.T, db *gorm.DB, postgresDSN string) *queueTest {
	t.Helper()

	redisClient := redis.NewClient(&redis.Options{Addr: miniredis.RunT(t).Addr()})

	qt := &queueTest{t: t, db: db, now: time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)}
	clock := func() time.Time { return qt.now }

	qt.queue = NewQueue(db, NewCache(redisClient))
	qt.queue.now = clock

	qt.consumer = NewUpdatedDrugsConsumer(ConsumerConfig{DB: db, RedisClient: redisClient, PostgresDSN: postgresDSN, Concurrency: 1})
	qt.consumer.now = clock

	return qt
}

func (qt *queueTest) jobs() []models.DrugRefreshJob {
	qt.t.Helper()

	var jobs []models.DrugRefreshJob
	if err := qt.db.Order("id").Find(&jobs).Error; err != nil {
		qt.t.Fatalf("list jobs: %v", err)
	}
	return jobs
}

func (qt *queueTest) claim() *models.DrugRefreshJob {
	qt.t.Helper()

	job, err := qt.consumer.claim(context.Background())
	if err != nil {
		qt.t.Fatalf("claim: %v", err)
	}
	return job
}

func (qt *queueTest) enqueueCodes(requests ...RefreshByVmedisCode) {
	qt.t.Helper()

	if err := qt.queue.EnqueueRefreshByVmedisCode(context.Background(), requests); err != nil {
		qt.t.Fatalf("enqueue: %v", err)
	}
}

func TestEnqueueRefreshByVmedisCode_OneJobPerPendingDrug(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, qt *queueTest) {

		qt.enqueueCodes(
			RefreshByVmedisCode{RequestKey: "sale:INV1:OBT1", VmedisCode: "OBT1"},
			RefreshByVmedisCode{RequestKey: "sale:INV2:OBT1", VmedisCode: "OBT1"},
			RefreshByVmedisCode{RequestKey: "sale:INV2:OBT2", VmedisCode: "OBT2"},
		)
		// A later dump: OBT1 is still pending, OBT3 is new.
		qt.enqueueCodes(
			RefreshByVmedisCode{RequestKey: "sale:INV3:OBT1", VmedisCode: "OBT1"},
			RefreshByVmedisCode{RequestKey: "sale:INV3:OBT3", VmedisCode: "OBT3"},
		)

		jobs := qt.jobs()
		var keys []string
		for _, j := range jobs {
			keys = append(keys, j.Key)
		}
		if want := []string{"OBT1", "OBT2", "OBT3"}; !equalStrings(keys, want) {
			t.Fatalf("pending drugs = %v, want %v", keys, want)
		}
		if jobs[0].RequestKey != "sale:INV1:OBT1" {
			t.Errorf("OBT1 request key = %q, want the first one", jobs[0].RequestKey)
		}
	})
}

func TestEnqueueRefreshByVmedisCode_SkipsRequestKeysQueuedBefore(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, qt *queueTest) {

		qt.enqueueCodes(RefreshByVmedisCode{RequestKey: "sale:INV1:OBT1", VmedisCode: "OBT1"})

		job := qt.claim()
		qt.consumer.ack(context.Background(), *job, outcomeOK)

		// The next sales dump reads the same sale again.
		qt.enqueueCodes(RefreshByVmedisCode{RequestKey: "sale:INV1:OBT1", VmedisCode: "OBT1"})

		if jobs := qt.jobs(); len(jobs) != 0 {
			t.Fatalf("got %d jobs, want none: the sale was enqueued before", len(jobs))
		}

		// A new sale of the same drug is enqueued.
		qt.enqueueCodes(RefreshByVmedisCode{RequestKey: "sale:INV2:OBT1", VmedisCode: "OBT1"})

		if jobs := qt.jobs(); len(jobs) != 1 {
			t.Fatalf("got %d jobs, want 1", len(jobs))
		}
	})
}

func TestConsumer_RetriesWithBackoffThenParks(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, qt *queueTest) {
		ctx := context.Background()

		if err := qt.queue.EnqueueRefreshByVmedisID(ctx, []RefreshByVmedisID{{RequestKey: "dump:1", VmedisID: 1}}); err != nil {
			t.Fatalf("enqueue: %v", err)
		}

		for attempt := 1; attempt <= maxAttempts; attempt++ {
			job := qt.claim()
			if job == nil {
				t.Fatalf("attempt %d: no job to claim", attempt)
			}
			if job.Attempts != attempt {
				t.Fatalf("attempts = %d, want %d", job.Attempts, attempt)
			}

			// Claimed jobs are hidden from other workers.
			if other := qt.claim(); other != nil {
				t.Fatalf("attempt %d: claimed job %d twice", attempt, other.ID)
			}

			if attempt < maxAttempts {
				qt.consumer.retry(ctx, *job, errors.New("vmedis down"))

				// Not before the backoff has passed.
				qt.now = qt.now.Add(retryBackoff(attempt) - time.Second)
				if other := qt.claim(); other != nil {
					t.Fatalf("attempt %d: claimed before the backoff passed", attempt)
				}
				qt.now = qt.now.Add(time.Second)
			} else {
				qt.consumer.park(ctx, *job, errors.New("vmedis down"))
			}
		}

		jobs := qt.jobs()
		if len(jobs) != 1 || jobs[0].FailedAt == nil || jobs[0].LastError != "vmedis down" {
			t.Fatalf("jobs = %+v, want one parked job", jobs)
		}

		qt.now = qt.now.Add(24 * time.Hour)
		if job := qt.claim(); job != nil {
			t.Fatalf("claimed parked job %d", job.ID)
		}

		// A parked job doesn't stop the drug from being enqueued again.
		if err := qt.queue.EnqueueRefreshByVmedisID(ctx, []RefreshByVmedisID{{RequestKey: "dump:2", VmedisID: 1}}); err != nil {
			t.Fatalf("enqueue again: %v", err)
		}
		if jobs := qt.jobs(); len(jobs) != 2 {
			t.Fatalf("got %d jobs, want the parked one and a new one", len(jobs))
		}
	})
}

func TestConsumer_ReclaimsAfterTheLease(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, qt *queueTest) {
		ctx := context.Background()

		qt.enqueueCodes(RefreshByVmedisCode{RequestKey: "sale:INV1:OBT1", VmedisCode: "OBT1"})

		first := qt.claim()

		// The first worker died mid-job.
		qt.now = qt.now.Add(claimLease)
		second := qt.claim()
		if second == nil || second.ID != first.ID {
			t.Fatalf("job was not claimed again after the lease")
		}

		// The first worker's late result doesn't touch the new claim.
		qt.consumer.retry(ctx, *first, errors.New("late"))
		if jobs := qt.jobs(); jobs[0].LastError != "" {
			t.Fatalf("stale claim updated the job: %+v", jobs[0])
		}

		qt.consumer.ack(ctx, *second, outcomeOK)
		if jobs := qt.jobs(); len(jobs) != 0 {
			t.Fatalf("got %d jobs after ack, want none", len(jobs))
		}
	})
}

func TestConsumer_ParksJobsWhoseLastAttemptNeverFinished(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, qt *queueTest) {

		qt.enqueueCodes(RefreshByVmedisCode{RequestKey: "sale:INV1:OBT1", VmedisCode: "OBT1"})

		var job *models.DrugRefreshJob
		for range maxAttempts + 1 {
			job = qt.claim()
			qt.now = qt.now.Add(claimLease)
		}

		qt.consumer.handle(*job)

		jobs := qt.jobs()
		if len(jobs) != 1 || jobs[0].FailedAt == nil {
			t.Fatalf("jobs = %+v, want one parked job", jobs)
		}
	})
}

func TestConsumer_DropsJobsForCodesNotInTheDB(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, qt *queueTest) {
		// A service ("jasa") on a sale: it is not a drug in the DB.
		qt.enqueueCodes(RefreshByVmedisCode{RequestKey: "sale:INV1:JASA1", VmedisCode: "JASA1"})

		qt.consumer.handle(*qt.claim())

		if jobs := qt.jobs(); len(jobs) != 0 {
			t.Fatalf("jobs = %+v, want none: not found is not retried", jobs)
		}
	})
}

func TestConsumer_PurgesOldParkedJobs(t *testing.T) {
	forEachDatabase(t, func(t *testing.T, qt *queueTest) {
		ctx := context.Background()

		old := qt.now.Add(-failedRetention - time.Hour)
		recent := qt.now.Add(-time.Hour)

		var jobs []models.DrugRefreshJob
		for i := range purgeBatchSize + 5 {
			jobs = append(jobs, models.DrugRefreshJob{KeyKind: KeyKindVmedisID, Key: "old", RequestKey: strconv.Itoa(i), EnqueuedAt: old, AvailableAt: old, FailedAt: &old})
		}
		jobs = append(jobs,
			models.DrugRefreshJob{KeyKind: KeyKindVmedisID, Key: "recent", EnqueuedAt: recent, AvailableAt: recent, FailedAt: &recent},
			models.DrugRefreshJob{KeyKind: KeyKindVmedisID, Key: "pending", EnqueuedAt: old, AvailableAt: old},
		)
		if err := qt.db.CreateInBatches(&jobs, 200).Error; err != nil {
			t.Fatalf("insert jobs: %v", err)
		}

		deleted, err := qt.consumer.purge(ctx)
		if err != nil {
			t.Fatalf("purge: %v", err)
		}
		if deleted != purgeBatchSize+5 {
			t.Errorf("deleted %d, want %d", deleted, purgeBatchSize+5)
		}

		var keys []string
		for _, j := range qt.jobs() {
			keys = append(keys, j.Key)
		}
		if want := []string{"recent", "pending"}; !equalStrings(keys, want) {
			t.Errorf("left %v, want %v", keys, want)
		}

		stats, err := queueStats(ctx, qt.db)
		if err != nil {
			t.Fatalf("queue stats: %v", err)
		}
		if stats.pending != 1 || stats.failed != 1 || stats.oldestPendingAge <= 0 {
			t.Errorf("stats = %+v, want 1 pending, 1 failed and an age", stats)
		}
	})
}

func TestRetryBackoff(t *testing.T) {
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 16 * time.Minute, 30 * time.Minute, 30 * time.Minute}
	for i, w := range want {
		if got := retryBackoff(i + 1); got != w {
			t.Errorf("retryBackoff(%d) = %s, want %s", i+1, got, w)
		}
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestConsumer_ConcurrentClaimsOnPostgres checks that workers in parallel
// never claim the same job, which SQLite can't show.
func TestConsumer_ConcurrentClaimsOnPostgres(t *testing.T) {
	dsn := os.Getenv(postgresDSNEnv)
	if dsn == "" {
		t.Skip(postgresDSNEnv + " is not set")
	}
	qt := newQueueTest(t, openTestPostgres(t, dsn), dsn)
	ctx := context.Background()

	const jobs = 200
	var requests []RefreshByVmedisID
	for i := range jobs {
		requests = append(requests, RefreshByVmedisID{RequestKey: "dump", VmedisID: int64(i)})
	}
	if err := qt.queue.EnqueueRefreshByVmedisID(ctx, requests); err != nil {
		t.Fatalf("enqueue: %v", err)
	}

	var (
		mu      sync.Mutex
		claimed = map[uint64]int{}
		wg      sync.WaitGroup
	)
	for range 10 {
		wg.Go(func() {
			for {
				job, err := qt.consumer.claim(ctx)
				if err != nil {
					t.Errorf("claim: %v", err)
					return
				}
				if job == nil {
					return
				}
				mu.Lock()
				claimed[job.ID]++
				mu.Unlock()
			}
		})
	}
	wg.Wait()

	if len(claimed) != jobs {
		t.Errorf("claimed %d jobs, want %d", len(claimed), jobs)
	}
	for id, n := range claimed {
		if n != 1 {
			t.Errorf("job %d claimed %d times", id, n)
		}
	}
}

// TestConsumer_WakesOnNotify checks that an enqueue wakes idle workers
// through LISTEN/NOTIFY, well before the poll interval.
func TestConsumer_WakesOnNotify(t *testing.T) {
	dsn := os.Getenv(postgresDSNEnv)
	if dsn == "" {
		t.Skip(postgresDSNEnv + " is not set")
	}
	qt := newQueueTest(t, openTestPostgres(t, dsn), dsn)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	woken := qt.consumer.wake.wait()
	go qt.consumer.listen(ctx)

	// The first broadcast is the catch-up once listening.
	select {
	case <-woken:
	case <-time.After(5 * time.Second):
		t.Fatal("not listening after 5s")
	}

	woken = qt.consumer.wake.wait()
	qt.enqueueCodes(RefreshByVmedisCode{RequestKey: "sale:INV1:OBT1", VmedisCode: "OBT1"})

	select {
	case <-woken:
	case <-time.After(5 * time.Second):
		t.Fatal("enqueue did not wake the workers")
	}
}
