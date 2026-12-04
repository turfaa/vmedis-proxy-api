package drug

import (
	"context"
	"log/slog"
	"time"

	"github.com/segmentio/kafka-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const telemetryScope = "github.com/turfaa/vmedis-proxy-api/drug"

var (
	kafkaTracer = otel.Tracer(telemetryScope)
	kafkaMeter  = otel.Meter(telemetryScope)

	processedMessages, _ = kafkaMeter.Int64Counter(
		"vmedis.kafka.messages.processed",
		metric.WithDescription("Kafka messages the updated-drugs consumer processed, by topic and outcome."),
		metric.WithUnit("{message}"),
	)
	processDuration, _ = kafkaMeter.Float64Histogram(
		"vmedis.kafka.message.process.duration",
		metric.WithDescription("Time spent processing one Kafka message."),
		metric.WithUnit("s"),
	)
)

// kafkaHeaders carries trace context in Kafka message headers.
type kafkaHeaders struct{ headers *[]kafka.Header }

func (c kafkaHeaders) Get(key string) string {
	for _, h := range *c.headers {
		if h.Key == key {
			return string(h.Value)
		}
	}
	return ""
}

func (c kafkaHeaders) Set(key, value string) {
	for i, h := range *c.headers {
		if h.Key == key {
			(*c.headers)[i].Value = []byte(value)
			return
		}
	}
	*c.headers = append(*c.headers, kafka.Header{Key: key, Value: []byte(value)})
}

func (c kafkaHeaders) Keys() []string {
	keys := make([]string, 0, len(*c.headers))
	for _, h := range *c.headers {
		keys = append(keys, h.Key)
	}
	return keys
}

var _ propagation.TextMapCarrier = kafkaHeaders{}

// injectTraceContext adds the trace context of ctx to the message headers.
func injectTraceContext(ctx context.Context, m *kafka.Message) {
	otel.GetTextMapPropagator().Inject(ctx, kafkaHeaders{&m.Headers})
}

// processKafkaMessage runs process for m in a consumer span of its own,
// linked to the span that produced m. One dump produces thousands of
// messages, so they are linked rather than added to the dump's trace.
func processKafkaMessage(m kafka.Message, process func(context.Context, kafka.Message) error) {
	headers := m.Headers
	producerCtx := otel.GetTextMapPropagator().Extract(context.Background(), kafkaHeaders{&headers})

	ctx, span := kafkaTracer.Start(context.Background(), "process "+m.Topic,
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithLinks(trace.LinkFromContext(producerCtx)),
		trace.WithAttributes(
			attribute.String("messaging.system", "kafka"),
			attribute.String("messaging.destination.name", m.Topic),
			attribute.String("messaging.operation.type", "process"),
			attribute.Int("messaging.destination.partition.id", m.Partition),
			attribute.Int64("messaging.kafka.offset", m.Offset),
			attribute.String("messaging.kafka.message.key", string(m.Key)),
		),
	)
	defer span.End()

	start := time.Now()
	err := process(ctx, m)

	outcome := "ok"
	if err != nil {
		outcome = "error"
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		slog.ErrorContext(ctx, "Processing kafka message", "topic", m.Topic, "key", string(m.Key), "error", err)
	}

	attrs := metric.WithAttributes(
		attribute.String("messaging.destination.name", m.Topic),
		attribute.String("outcome", outcome),
	)
	processedMessages.Add(ctx, 1, attrs)
	processDuration.Record(ctx, time.Since(start).Seconds(), attrs)
}
