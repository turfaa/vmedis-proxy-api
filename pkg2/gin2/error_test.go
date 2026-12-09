package gin2_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/turfaa/vmedis-proxy-api/pkg2/gin2"
	"github.com/turfaa/vmedis-proxy-api/pkg2/telemetry"
)

// TestRespondError_LogsAndRecordsTheError checks that a 500's error reaches
// the request's log line and span, not only the response body.
func TestRespondError_LogsAndRecordsTheError(t *testing.T) {
	gin.SetMode(gin.TestMode)

	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	prevTP := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)

	var logs bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))

	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		slog.SetDefault(prevLogger)
	})

	vmedisErr := errors.New(`unexpected response status "500 Internal Server Error"`)

	r := gin.New()
	r.Use(telemetry.GinMiddleware())
	r.GET("/sensors", func(c *gin.Context) {
		gin2.RespondError(c, http.StatusInternalServerError, fmt.Errorf("get sales statistics sensors: %w", vmedisErr))
	})

	rec := httptest.NewRecorder()
	telemetry.HTTPHandler(r).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/sensors", nil))

	want := `get sales statistics sensors: unexpected response status "500 Internal Server Error"`

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", rec.Code)
	}
	var body struct{ Error string }
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Error != want {
		t.Errorf("body = %s, want error %q", rec.Body.String(), want)
	}

	var line struct {
		Msg   string
		Error string `json:"error"`
	}
	if err := json.Unmarshal(logs.Bytes(), &line); err != nil {
		t.Fatalf("parse log line %q: %v", logs.String(), err)
	}
	if line.Msg != "HTTP request" || line.Error == "" || !bytes.Contains([]byte(line.Error), []byte(want)) {
		t.Errorf("log line = %s, want the error in it", logs.String())
	}

	spans := exporter.GetSpans()
	if len(spans) != 1 || len(spans[0].Events) == 0 || spans[0].Events[0].Name != "exception" {
		t.Fatalf("spans = %+v, want one span with the error recorded", spans)
	}
}
