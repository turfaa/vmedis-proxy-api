package telemetry

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
)

// TraceIDHeader is the response header carrying the request's trace ID, so a
// failed request seen in the dashboard can be looked up in Grafana.
const TraceIDHeader = "X-Trace-Id"

// HTTPHandler wraps the server handler with OpenTelemetry: a server span per
// request, continuing the caller's trace, and the http.server.* metrics.
// Use GinMiddleware inside it to name spans and metrics by route. The docs
// and the /health probe are neither traced nor measured.
func HTTPHandler(h http.Handler) http.Handler {
	return otelhttp.NewHandler(h, "http.server",
		otelhttp.WithFilter(func(r *http.Request) bool {
			return r.URL.Path != "/health" && !strings.HasPrefix(r.URL.Path, "/docs")
		}),
	)
}

// HTTPTransport wraps an outgoing transport (nil means
// http.DefaultTransport) with a client span per request, trace context
// propagation and the http.client.* metrics.
func HTTPTransport(base http.RoundTripper, opts ...otelhttp.Option) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}

	return otelhttp.NewTransport(base, opts...)
}

// GinRecovery answers 500 to a request whose handler panicked, and logs the
// panic and its stack as JSON with the request's trace ID, where
// gin.Recovery would print plain text.
func GinRecovery() gin.HandlerFunc {
	return gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, recovered any) {
		ctx := c.Request.Context()
		err := fmt.Errorf("panic: %v", recovered)

		span := trace.SpanFromContext(ctx)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())

		slog.ErrorContext(ctx, "Handler panicked", "error", err, "stack", string(debug.Stack()))
		c.AbortWithStatus(http.StatusInternalServerError)
	})
}

// GinMiddleware names the request's span and metrics after its route
// (e.g. "GET /api/v1/drugs/:code"), returns the trace ID in X-Trace-Id and
// logs the request.
func GinMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		ctx := c.Request.Context()
		span := trace.SpanFromContext(ctx)

		if sc := span.SpanContext(); sc.IsValid() {
			c.Header(TraceIDHeader, sc.TraceID().String())
		}

		c.Next()

		route := c.FullPath()
		if route == "" {
			route = "unmatched"
		}

		method := c.Request.Method
		status := c.Writer.Status()

		span.SetName(method + " " + route)
		span.SetAttributes(semconv.HTTPRoute(route))
		if labeler, ok := otelhttp.LabelerFromContext(ctx); ok {
			labeler.Add(semconv.HTTPRoute(route))
		}

		for _, err := range c.Errors {
			span.RecordError(err.Err)
		}

		level := slog.LevelInfo
		switch {
		case status >= http.StatusInternalServerError:
			level = slog.LevelError
		case status >= http.StatusBadRequest:
			level = slog.LevelWarn
		}

		attrs := []slog.Attr{
			slog.String("http.method", method),
			slog.String("http.route", route),
			slog.String("url.path", c.Request.URL.Path),
			slog.Int("http.status_code", status),
			slog.Float64("duration_ms", float64(time.Since(start).Microseconds())/1000),
			slog.Int("http.response_size", c.Writer.Size()),
			slog.String("client.address", c.ClientIP()),
		}
		if len(c.Errors) > 0 {
			attrs = append(attrs, slog.String("error", c.Errors.String()))
		}

		slog.LogAttrs(ctx, level, "HTTP request", attrs...)
	}
}
