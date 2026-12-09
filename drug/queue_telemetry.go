package drug

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/gorm"

	"github.com/turfaa/vmedis-proxy-api/database/models"
)

const telemetryScope = "github.com/turfaa/vmedis-proxy-api/drug"

const (
	outcomeOK      = "ok"
	outcomeSkipped = "skipped"
	outcomeRetry   = "retry"
	outcomeFailed  = "failed"
)

var (
	queueTracer = otel.Tracer(telemetryScope)
	queueMeter  = otel.Meter(telemetryScope)

	processedJobs, _ = queueMeter.Int64Counter(
		"vmedis.drug_refresh.jobs.processed",
		metric.WithDescription("Drug refresh jobs the consumer finished, by key kind and outcome: ok, skipped (not a drug in the DB, e.g. a service on a sale), retry (failed, tried again later) or failed (parked)."),
		metric.WithUnit("{job}"),
	)
	processDuration, _ = queueMeter.Float64Histogram(
		"vmedis.drug_refresh.job.process.duration",
		metric.WithDescription("Time spent processing one drug refresh job."),
		metric.WithUnit("s"),
	)
)

// processJob runs process for job in a consumer span of its own, linked to the
// span that enqueued it. One dump enqueues thousands of jobs, so they are
// linked rather than added to the dump's trace.
func processJob(job models.DrugRefreshJob, process func(context.Context) error) error {
	enqueuerCtx := otel.GetTextMapPropagator().Extract(
		context.Background(),
		propagation.MapCarrier{"traceparent": job.Traceparent},
	)

	ctx, span := queueTracer.Start(context.Background(), "process drug refresh",
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithLinks(trace.LinkFromContext(enqueuerCtx)),
		trace.WithAttributes(
			attribute.Int64("drug_refresh.job.id", int64(job.ID)),
			attribute.String("drug_refresh.key_kind", job.KeyKind),
			attribute.String("drug_refresh.key", job.Key),
			attribute.String("drug_refresh.request_key", job.RequestKey),
			attribute.Int("drug_refresh.attempt", job.Attempts),
		),
	)
	defer span.End()

	start := time.Now()
	err := process(ctx)
	processDuration.Record(ctx, time.Since(start).Seconds(),
		metric.WithAttributes(attribute.String("drug_refresh.key_kind", job.KeyKind)))

	if errors.Is(err, ErrDrugNotFound) {
		span.SetAttributes(attribute.Bool("drug_refresh.skipped", true))
		slog.InfoContext(ctx, "Skipping drug refresh job: not a drug in the DB",
			"key_kind", job.KeyKind, "key", job.Key)
	} else if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		slog.ErrorContext(ctx, "Processing drug refresh job",
			"key_kind", job.KeyKind, "key", job.Key, "attempt", job.Attempts, "error", err)
	}

	return err
}

func recordOutcome(job models.DrugRefreshJob, outcome string) {
	processedJobs.Add(context.Background(), 1, metric.WithAttributes(
		attribute.String("drug_refresh.key_kind", job.KeyKind),
		attribute.String("outcome", outcome),
	))
}

// registerQueueGauges reports the queue's state each time metrics are
// collected. Every consumer reports the same values: aggregate with max.
func registerQueueGauges(db *gorm.DB) (unregister func() error, err error) {
	pending, err := queueMeter.Int64ObservableGauge(
		"vmedis.drug_refresh.jobs.pending",
		metric.WithDescription("Drug refresh jobs waiting or in progress."),
		metric.WithUnit("{job}"),
	)
	if err != nil {
		return nil, err
	}

	failed, err := queueMeter.Int64ObservableGauge(
		"vmedis.drug_refresh.jobs.failed",
		metric.WithDescription("Drug refresh jobs parked after too many failed attempts, kept for 30 days."),
		metric.WithUnit("{job}"),
	)
	if err != nil {
		return nil, err
	}

	oldestAge, err := queueMeter.Float64ObservableGauge(
		"vmedis.drug_refresh.oldest_pending.age",
		metric.WithDescription("Time since the oldest pending drug refresh job was enqueued; 0 when none is pending."),
		metric.WithUnit("s"),
	)
	if err != nil {
		return nil, err
	}

	reg, err := queueMeter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		stats, err := queueStats(ctx, db)
		if err != nil {
			return err
		}

		o.ObserveInt64(pending, stats.pending)
		o.ObserveInt64(failed, stats.failed)
		o.ObserveFloat64(oldestAge, stats.oldestPendingAge.Seconds())
		return nil
	}, pending, failed, oldestAge)
	if err != nil {
		return nil, err
	}

	return reg.Unregister, nil
}

type queueStatistics struct {
	pending          int64
	failed           int64
	oldestPendingAge time.Duration
}

func queueStats(ctx context.Context, db *gorm.DB) (queueStatistics, error) {
	var stats queueStatistics
	jobs := func() *gorm.DB { return db.WithContext(ctx).Model(&models.DrugRefreshJob{}) }

	if err := jobs().Where("failed_at IS NULL").Count(&stats.pending).Error; err != nil {
		return stats, err
	}

	if err := jobs().Where("failed_at IS NOT NULL").Count(&stats.failed).Error; err != nil {
		return stats, err
	}

	if stats.pending > 0 {
		var oldest models.DrugRefreshJob
		err := jobs().Where("failed_at IS NULL").Order("enqueued_at").Limit(1).Find(&oldest).Error
		if err != nil {
			return stats, err
		}
		if !oldest.EnqueuedAt.IsZero() {
			stats.oldestPendingAge = time.Since(oldest.EnqueuedAt)
		}
	}

	return stats, nil
}
