package telemetry

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// StartSpan starts a span of this service's tracer, for a heavy function: one
// that calls the network (Vmedis, the DB, Redis) or another heavy function.
// End it with EndSpan, deferred with a pointer to the function's named error.
// Name the span <package>.<Type>.<Method> for a method, so the type tells the
// layer (Service, ApiHandler, Database, Client, Store...), or
// <package>.<Function> for a function that isn't a method:
//
//	ctx, span := telemetry.StartSpan(ctx, "sale.Service.StartSalesDump", telemetry.DateRange(from, until)...)
//	defer telemetry.EndSpan(span, &err)
func StartSpan(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	return Tracer().Start(ctx, name, trace.WithAttributes(attrs...))
}

// EndSpan records *errp on the span, when errp and *errp aren't nil, and ends
// it.
func EndSpan(span trace.Span, errp *error) {
	if errp != nil && *errp != nil {
		span.RecordError(*errp)
		span.SetStatus(codes.Error, (*errp).Error())
	}
	span.End()
}

// DateRange is the span attributes of a range of dates (YYYY-MM-DD).
func DateRange(from, until string) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.String("apotek.date_range.from", from),
		attribute.String("apotek.date_range.until", until),
	}
}
