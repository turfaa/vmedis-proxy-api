package database

import (
	"context"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/gorm"
)

const spanKey = "otel:span"

type spanState struct {
	operation string
	parent    context.Context
}

// Tracing is a GORM plugin that records a client span per statement. The
// statement is recorded with its placeholders, never its arguments, which
// hold patient, sales and salary data.
type Tracing struct{}

func (Tracing) Name() string { return "otel-tracing" }

func (Tracing) Initialize(db *gorm.DB) error {
	tracer := otel.Tracer("github.com/turfaa/vmedis-proxy-api/database")
	system := db.Dialector.Name()

	before := func(operation string) func(*gorm.DB) {
		return func(tx *gorm.DB) {
			// Statements run without a request's or job's context (no
			// WithContext) would each be a trace of their own: skip them.
			if !trace.SpanContextFromContext(tx.Statement.Context).IsValid() {
				return
			}

			parent := tx.Statement.Context
			ctx, _ := tracer.Start(parent, "db."+operation,
				trace.WithSpanKind(trace.SpanKindClient),
				trace.WithAttributes(
					attribute.String("db.system.name", system),
					semconv.DBOperationName(operation),
				),
			)
			tx.Statement.Context = ctx
			tx.InstanceSet(spanKey, spanState{operation: operation, parent: parent})
		}
	}

	after := func(tx *gorm.DB) {
		v, ok := tx.InstanceGet(spanKey)
		if !ok {
			return
		}
		state := v.(spanState)

		span := trace.SpanFromContext(tx.Statement.Context)
		defer span.End()
		// A statement reused for another operation starts from the caller's
		// span again, not from this one.
		tx.Statement.Context = state.parent

		if table := tx.Statement.Table; table != "" {
			span.SetName(fmt.Sprintf("db.%s %s", state.operation, table))
			span.SetAttributes(semconv.DBCollectionName(table))
		}
		span.SetAttributes(
			semconv.DBQueryText(tx.Statement.SQL.String()),
			attribute.Int64("db.response.returned_rows", tx.Statement.RowsAffected),
		)

		if err := tx.Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
	}

	cb := db.Callback()
	hooks := []struct {
		operation string
		register  func(name string, before, after func(*gorm.DB)) error
	}{
		{"create", func(n string, b, a func(*gorm.DB)) error {
			return errors.Join(cb.Create().Before("gorm:create").Register(n+":before", b), cb.Create().After("gorm:create").Register(n+":after", a))
		}},
		{"query", func(n string, b, a func(*gorm.DB)) error {
			return errors.Join(cb.Query().Before("gorm:query").Register(n+":before", b), cb.Query().After("gorm:query").Register(n+":after", a))
		}},
		{"update", func(n string, b, a func(*gorm.DB)) error {
			return errors.Join(cb.Update().Before("gorm:update").Register(n+":before", b), cb.Update().After("gorm:update").Register(n+":after", a))
		}},
		{"delete", func(n string, b, a func(*gorm.DB)) error {
			return errors.Join(cb.Delete().Before("gorm:delete").Register(n+":before", b), cb.Delete().After("gorm:delete").Register(n+":after", a))
		}},
		{"row", func(n string, b, a func(*gorm.DB)) error {
			return errors.Join(cb.Row().Before("gorm:row").Register(n+":before", b), cb.Row().After("gorm:row").Register(n+":after", a))
		}},
		{"raw", func(n string, b, a func(*gorm.DB)) error {
			return errors.Join(cb.Raw().Before("gorm:raw").Register(n+":before", b), cb.Raw().After("gorm:raw").Register(n+":after", a))
		}},
	}

	for _, h := range hooks {
		if err := h.register("otel:"+h.operation, before(h.operation), after); err != nil {
			return err
		}
	}

	return nil
}
