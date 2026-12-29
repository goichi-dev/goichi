// Package goichiotel traces goichi apps with OpenTelemetry: server spans for
// HTTP routes, and trace context passed on to proxied upstreams. gRPC calls
// are traced by the grpctrace package, so an app that does not use gRPC does
// not link it.
//
// It is a separate module so the OpenTelemetry dependencies reach only the
// apps that import it. Spans go to the TracerProvider and propagators you
// configure, by default the global ones from go.opentelemetry.io/otel.
package goichiotel

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/otel/internal/tracing"
	"github.com/valyala/fasthttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"
)

const maxUserAgent = 256

// Config configures tracing. The zero value uses the global TracerProvider
// and propagators.
type Config struct {
	// TracerProvider creates the tracer. Default otel.GetTracerProvider().
	TracerProvider trace.TracerProvider

	// Propagators read the caller's trace context and write it to upstreams.
	// Default otel.GetTextMapPropagator().
	Propagators propagation.TextMapPropagator

	// PublicEndpoint starts a new trace for every request and only links the
	// caller's trace, so clients on the internet cannot join or steer your
	// traces. Set it on servers that face untrusted callers.
	PublicEndpoint bool

	// Filter, when set, traces only the HTTP requests it returns true for,
	// such as everything but health checks.
	Filter func(c *core.Context) bool
}

type tracer struct {
	cfg Config
	*tracing.Tracer
}

func newTracer(cfg []Config) *tracer {
	var c Config
	if len(cfg) > 0 {
		c = cfg[0]
	}
	return &tracer{cfg: c, Tracer: tracing.New(c.TracerProvider, c.Propagators, c.PublicEndpoint)}
}

// Middleware returns goichi middleware that records a server span for each
// request, named after the method and the route pattern ("GET /users/:id").
// The span is in Context.Context, so handlers can add child spans to it.
// Register it with App.Use before other middleware so the span covers them.
//
// Only the path is recorded, never the query string, headers or body, which
// may carry tokens or personal data.
func Middleware(cfg ...Config) core.Middleware {
	t := newTracer(cfg)
	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			if t.cfg.Filter != nil && !t.cfg.Filter(c) {
				return next(c)
			}
			req := &c.RequestCtx.Request
			method := methodName(req.Header.Method())
			attrs := make([]attribute.KeyValue, 1, 2)
			attrs[0] = semconv.HTTPRequestMethodKey.String(method)
			if c.Route != "" {
				attrs = append(attrs, semconv.HTTPRoute(c.Route))
			}

			parent := c.Context()
			ctx, span := t.Start(parent, headerCarrier{&req.Header}, spanName(method, c.Route), attrs)
			defer span.End()
			recording := span.IsRecording()
			if recording {
				span.SetAttributes(
					semconv.URLPath(string(req.URI().Path())),
					semconv.URLScheme(scheme(c)),
					semconv.ClientAddress(c.ClientIP().String()),
				)
				if ua := req.Header.UserAgent(); len(ua) > 0 {
					span.SetAttributes(semconv.UserAgentOriginal(truncate(string(ua), maxUserAgent)))
				}
			}
			c.SetContext(ctx)
			defer c.SetContext(parent)

			done := false
			if recording {
				defer func() {
					if !done {
						span.SetAttributes(
							semconv.HTTPResponseStatusCode(fasthttp.StatusInternalServerError),
							semconv.ErrorTypeKey.String("panic"),
						)
						span.SetStatus(codes.Error, "panic")
					}
				}()
			}
			err := next(c)
			done = true
			c.AnswerError(err)
			if !recording {
				return err
			}

			status := c.RequestCtx.Response.StatusCode()
			if err != nil {
				if status < 400 {
					status = errorStatus(err)
				}
				span.SetAttributes(semconv.ErrorTypeKey.String(errorType(err)))
				span.RecordError(err)
			}
			span.SetAttributes(semconv.HTTPResponseStatusCode(status))
			if status >= 500 {
				if err == nil {
					span.SetAttributes(semconv.ErrorTypeKey.String(strconv.Itoa(status)))
				}
				span.SetStatus(codes.Error, "")
			}
			return err
		}
	}
}

// ProxyRequest passes the trace context of a request on to the upstream it is
// proxied to. Use it as proxy.Config.ModifyRequest, or call it from yours.
//
// Trace headers of the client are replaced. With PublicEndpoint its
// traceparent, tracestate, baggage and the headers of Config.Propagators never
// reach the upstream, not even for a request that Filter leaves out.
func ProxyRequest(cfg ...Config) func(c *core.Context, req *fasthttp.Request) {
	t := newTracer(cfg)
	return func(c *core.Context, req *fasthttp.Request) {
		ctx := c.Context()
		if t.cfg.PublicEndpoint {
			for _, name := range traceHeaders {
				req.Header.Del(name)
			}
		}
		if t.cfg.PublicEndpoint || trace.SpanContextFromContext(ctx).IsValid() {
			for _, name := range t.Propagators.Fields() {
				req.Header.Del(name)
			}
		}
		t.Propagators.Inject(ctx, headerCarrier{&req.Header})
	}
}

var traceHeaders = [...]string{"traceparent", "tracestate", "baggage"}

var knownMethods = map[string]string{
	"GET": "GET", "HEAD": "HEAD", "POST": "POST", "PUT": "PUT", "PATCH": "PATCH",
	"DELETE": "DELETE", "OPTIONS": "OPTIONS", "CONNECT": "CONNECT", "TRACE": "TRACE",
}

func methodName(m []byte) string {
	if name, ok := knownMethods[string(m)]; ok {
		return name
	}
	return "_OTHER"
}

func spanName(method, route string) string {
	if method == "_OTHER" {
		method = "HTTP"
	}
	if route == "" {
		return method
	}
	return method + " " + route
}

func scheme(c *core.Context) string {
	if c.IsHTTPS() {
		return "https"
	}
	return "http"
}

func errorStatus(err error) int {
	if he, ok := errors.AsType[*core.HTTPError](err); ok && he != nil && he.Status >= 400 && he.Status <= 599 {
		return he.Status
	}
	if _, ok := errors.AsType[*core.ValidationError](err); ok {
		return fasthttp.StatusUnprocessableEntity
	}
	if _, ok := errors.AsType[*core.BindError](err); ok {
		return fasthttp.StatusBadRequest
	}
	return fasthttp.StatusInternalServerError
}

func errorType(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return strings.TrimPrefix(fmt.Sprintf("%T", err), "*")
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

type headerCarrier struct{ h *fasthttp.RequestHeader }

func (hc headerCarrier) Get(key string) string { return string(hc.h.Peek(key)) }

func (hc headerCarrier) Set(key, value string) { hc.h.Set(key, value) }

func (hc headerCarrier) Keys() []string {
	var keys []string
	for k := range hc.h.All() {
		keys = append(keys, string(k))
	}
	return keys
}
