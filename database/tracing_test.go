package database

import (
	"context"
	"strings"
	"testing"

	"github.com/glebarez/sqlite"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"gorm.io/gorm"
)

type tracedRow struct {
	ID   uint
	Name string
}

func TestTracing_RecordsStatementsWithoutArguments(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	t.Cleanup(func() { otel.SetTracerProvider(prev) })

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Use(Tracing{}); err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&tracedRow{}); err != nil {
		t.Fatal(err)
	}

	// Without a span in the context, nothing is recorded.
	db.Create(&tracedRow{Name: "untraced"})
	if n := len(exporter.GetSpans()); n != 0 {
		t.Fatalf("got %d spans without a parent span, want 0", n)
	}

	ctx, parent := tp.Tracer("test").Start(context.Background(), "request")
	if err := db.WithContext(ctx).Create(&tracedRow{Name: "secret-salary"}).Error; err != nil {
		t.Fatal(err)
	}
	parent.End()

	spans := exporter.GetSpans()
	if len(spans) != 2 {
		t.Fatalf("got %d spans, want 2", len(spans))
	}

	span := spans[0]
	if span.Name != "db.create traced_rows" {
		t.Errorf("span name = %q", span.Name)
	}
	if span.Parent.SpanID() != parent.SpanContext().SpanID() {
		t.Errorf("db span is not a child of the request span")
	}
	for _, a := range span.Attributes {
		if a.Key == "db.query.text" && strings.Contains(a.Value.AsString(), "secret-salary") {
			t.Errorf("db.query.text has the statement's arguments: %s", a.Value.AsString())
		}
	}
}

