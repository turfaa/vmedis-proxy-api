package drug

import (
	"context"
	"errors"
	"testing"

	"github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestKafkaTraceContext_LinksConsumerSpanToProducer(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	prevTP, prevProp := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
	})
	kafkaTracer = otel.Tracer(telemetryScope)

	ctx, producer := tp.Tracer("test").Start(context.Background(), "dump")
	m := kafka.Message{Topic: VmedisCodeUpdatedTopic, Key: []byte("OBT1")}
	injectTraceContext(ctx, &m)
	producer.End()

	processKafkaMessage(m, func(context.Context, kafka.Message) error { return errors.New("boom") })

	spans := exporter.GetSpans()
	if len(spans) != 2 {
		t.Fatalf("got %d spans, want 2", len(spans))
	}

	consumer := spans[1]
	if consumer.Name != "process "+VmedisCodeUpdatedTopic {
		t.Errorf("consumer span name = %q", consumer.Name)
	}
	if consumer.Parent.IsValid() {
		t.Errorf("consumer span has a parent, want a root span linked to the producer")
	}
	if len(consumer.Links) != 1 || consumer.Links[0].SpanContext.SpanID() != producer.SpanContext().SpanID() {
		t.Errorf("consumer span links = %v, want the producer span", consumer.Links)
	}
	if consumer.Status.Description != "boom" {
		t.Errorf("consumer span status = %v, want the error", consumer.Status)
	}
}
