package journal

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// entryOutcomes counts journal entry requests by how their attempt ended:
// succeeded, failed (nothing was saved) or unknown (Vmedis may have saved it,
// which needs a person to check).
var entryOutcomes, _ = otel.Meter("github.com/turfaa/vmedis-proxy-api/journal").Int64Counter(
	"vmedis.journal.entries",
	metric.WithDescription("Journal entry requests sent to Vmedis, by outcome."),
	metric.WithUnit("{entry}"),
)

func recordOutcome(ctx context.Context, status string) {
	entryOutcomes.Add(ctx, 1, metric.WithAttributes(attribute.String("status", status)))
}
