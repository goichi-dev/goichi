package tracing

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
)

const instrumentationName = "github.com/goichi-dev/goichi/otel"

type Tracer struct {
	Propagators propagation.TextMapPropagator
	public      bool
	tracer      trace.Tracer
}

func New(tp trace.TracerProvider, propagators propagation.TextMapPropagator, public bool) *Tracer {
	if tp == nil {
		tp = otel.GetTracerProvider()
	}
	if propagators == nil {
		propagators = otel.GetTextMapPropagator()
	}
	return &Tracer{
		Propagators: propagators,
		public:      public,
		tracer:      tp.Tracer(instrumentationName, trace.WithSchemaURL(semconv.SchemaURL)),
	}
}

func (t *Tracer) Start(parent context.Context, carrier propagation.TextMapCarrier, name string, attrs []attribute.KeyValue) (context.Context, trace.Span) {
	opts := []trace.SpanStartOption{trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(attrs...)}
	remote := t.Propagators.Extract(parent, carrier)
	if t.public {
		if sc := trace.SpanContextFromContext(remote); sc.IsValid() {
			opts = append(opts, trace.WithLinks(trace.Link{SpanContext: sc}))
		}
		opts = append(opts, trace.WithNewRoot())
		return t.tracer.Start(parent, name, opts...)
	}
	return t.tracer.Start(remote, name, opts...)
}
