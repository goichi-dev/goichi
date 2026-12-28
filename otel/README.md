# goichi/otel

OpenTelemetry tracing for [goichi](https://github.com/goichi-dev/goichi):
server spans for HTTP routes and gRPC calls, and the trace context passed on to
proxied upstreams. It is a separate module, so the OpenTelemetry dependencies
reach only the apps that import it, and gRPC tracing is its own package,
`grpctrace`, so an app that does not serve gRPC does not link gRPC.

```bash
go get github.com/goichi-dev/goichi/otel
```

```go
import (
	goichiotel "github.com/goichi-dev/goichi/otel"
	"github.com/goichi-dev/goichi/otel/grpctrace"
)

// Spans go to the global TracerProvider and propagators unless Config names others.
otel.SetTracerProvider(tp)
otel.SetTextMapPropagator(propagation.TraceContext{})

app := goichi.New(goichi.Config{})
app.Use(goichiotel.Middleware())                          // HTTP: "GET /users/:id"
grpcSrv.UseUnary(grpctrace.UnaryServerInterceptor())      // gRPC: "pkg.Service/Method"
grpcSrv.UseStream(grpctrace.StreamServerInterceptor())    // grpcSrv from grpc.NewGRPCServer

app.ANY("/orders/*", nil, proxy.New(proxy.Config{
	Target:        "http://orders:8080",
	ModifyRequest: goichiotel.ProxyRequest(),            // upstream joins the trace
}))
```

The request span is in `Context.Context()`, so handlers add child spans with
`tracer.Start(c.Context(), "...")`.

- Spans are named after the route pattern, not the path, so names stay few.
- Recorded: method, route, path, scheme, client IP (`Context.ClientIP`, so only
  trusted proxies are believed), user agent (first 256 bytes) and status.
  Never the query string, headers or body, which may hold tokens or personal data.
- A returned error is answered first, by the app's own `ErrorHandler` when it has
  one, and recorded with the status the client gets; 5xx marks the span as failed.
- `PublicEndpoint: true` starts a new trace per request and only links the
  caller's, for servers that face untrusted clients.
- With `PublicEndpoint`, give `ProxyRequest` the same `Config`: it then keeps the client's
  `traceparent`, `tracestate` and `baggage` from the upstream.
- `Filter` skips requests, such as health checks.
- With nothing sampled the middleware costs well under a microsecond a request;
  attributes are built only for spans that are recorded.
