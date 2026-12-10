// Package grpctrace traces gRPC calls served by goichi's gRPC server with
// OpenTelemetry, configured like the HTTP tracing in goichiotel.
package grpctrace

import (
	"context"
	"strings"
	"unicode"

	goichiotel "github.com/goichi-dev/goichi/otel"
	"github.com/goichi-dev/goichi/otel/internal/tracing"
	"go.opentelemetry.io/otel/attribute"
	otelcodes "go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// UnaryServerInterceptor records a server span for each unary gRPC call,
// named after the full method ("pkg.Service/Method"). Register it with
// GRPCServer.UseUnary. Metadata and messages are not recorded.
func UnaryServerInterceptor(cfg ...goichiotel.Config) grpc.UnaryServerInterceptor {
	t := newTracer(cfg)
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		ctx, span := t.startRPC(ctx, info.FullMethod)
		defer span.End()
		resp, err := handler(ctx, req)
		endRPC(span, err)
		return resp, err
	}
}

// StreamServerInterceptor records a server span for each streaming gRPC call.
// Register it with GRPCServer.UseStream.
func StreamServerInterceptor(cfg ...goichiotel.Config) grpc.StreamServerInterceptor {
	t := newTracer(cfg)
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx, span := t.startRPC(ss.Context(), info.FullMethod)
		defer span.End()
		err := handler(srv, &tracedStream{ServerStream: ss, ctx: ctx})
		endRPC(span, err)
		return err
	}
}

type tracedStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *tracedStream) Context() context.Context { return s.ctx }

type tracer struct{ *tracing.Tracer }

func newTracer(cfg []goichiotel.Config) *tracer {
	var c goichiotel.Config
	if len(cfg) > 0 {
		c = cfg[0]
	}
	return &tracer{tracing.New(c.TracerProvider, c.Propagators, c.PublicEndpoint)}
}

func (t *tracer) startRPC(ctx context.Context, fullMethod string) (context.Context, trace.Span) {
	method := strings.TrimPrefix(fullMethod, "/")
	md, _ := metadata.FromIncomingContext(ctx)
	attrs := []attribute.KeyValue{semconv.RPCSystemNameGRPC, semconv.RPCMethod(method)}
	return t.Start(ctx, metadataCarrier(md), method, attrs)
}

func endRPC(span trace.Span, err error) {
	code := status.Code(err)
	span.SetAttributes(semconv.RPCStatusCodeKey.String(codeName(code)))
	if err != nil {
		span.RecordError(err)
	}
	switch code {
	case grpccodes.Unknown, grpccodes.DeadlineExceeded, grpccodes.Unimplemented,
		grpccodes.Internal, grpccodes.Unavailable, grpccodes.DataLoss:
		span.SetAttributes(semconv.ErrorTypeKey.String(codeName(code)))
		span.SetStatus(otelcodes.Error, "")
	}
}

func codeName(c grpccodes.Code) string {
	var b strings.Builder
	prev := rune(0)
	for _, r := range c.String() {
		if unicode.IsUpper(r) && unicode.IsLower(prev) {
			b.WriteByte('_')
		}
		b.WriteRune(unicode.ToUpper(r))
		prev = r
	}
	return b.String()
}

type metadataCarrier metadata.MD

func (m metadataCarrier) Get(key string) string {
	if v := metadata.MD(m).Get(key); len(v) > 0 {
		return v[0]
	}
	return ""
}

func (m metadataCarrier) Set(key, value string) { metadata.MD(m).Set(key, value) }

func (m metadataCarrier) Keys() []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
