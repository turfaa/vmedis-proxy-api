// Package vmetrics records the requests the vmedis clients send to Vmedis.
package vmetrics

import (
	"context"
	"net/http"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const scope = "github.com/turfaa/vmedis-proxy-api/vmedis"

// Outcomes of a request attempt.
const (
	OutcomeOK           = "ok"
	OutcomeInvalidToken = "invalid_token"
	OutcomeRedirected   = "redirected"
	OutcomeHTTPError    = "http_error"
	OutcomeNetworkError = "network_error"
	OutcomeAPIError     = "api_error"
)

var (
	meter = otel.Meter(scope)

	requests, _ = meter.Int64Counter(
		"vmedis.requests",
		metric.WithDescription("Request attempts sent to Vmedis, retries included, by outcome."),
		metric.WithUnit("{request}"),
	)

	limiterWait, _ = meter.Float64Histogram(
		"vmedis.rate_limiter.wait",
		metric.WithDescription("Time requests waited for the Vmedis rate limiter."),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0, 0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60),
	)
)

// Tracer is the tracer of the vmedis clients' own spans.
func Tracer() trace.Tracer { return otel.Tracer(scope) }

// RecordRequest records one request attempt. api is "v1" (the web UI) or "v2"
// (the API gateway); target is the v1 path without its query, or the v2
// gateway target.
func RecordRequest(ctx context.Context, api, target, outcome string) {
	requests.Add(ctx, 1, metric.WithAttributes(
		attribute.String("vmedis.api", api),
		attribute.String("vmedis.target", target),
		attribute.String("outcome", outcome),
	))
}

// RecordLimiterWait records how long a request waited for the rate limiter.
func RecordLimiterWait(ctx context.Context, api string, waited time.Duration) {
	limiterWait.Record(ctx, waited.Seconds(), metric.WithAttributes(attribute.String("vmedis.api", api)))
}

// Transport is the instrumented transport of the vmedis clients. Spans are
// named "vmedis <api> <METHOD> <path>". Headers, which carry session cookies,
// are not recorded.
func Transport(api string) http.RoundTripper {
	return otelhttp.NewTransport(http.DefaultTransport,
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			return "vmedis " + api + " " + r.Method + " " + r.URL.Path
		}),
	)
}
