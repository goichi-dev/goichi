# Changelog

Changes to the `github.com/goichi-dev/goichi/otel` module. It is versioned on its
own, with tags `otel/vX.Y.Z`; goichi's own changes are in [../CHANGELOG.md](../CHANGELOG.md).
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

### Fixed

- **A span could carry a different status code from the response.** When the
  handler returned an error, the span took 500, 422 or 400 from the error's type,
  even if the app's `ErrorHandler` answered something else. When the response
  already has an error status, the span now takes it: with goichi v0.15.2 or
  later that is the case when `Logger` or `Prometheus` runs inside
  `Middleware`, since they answer the error. Otherwise it still guesses from
  the error.
- **A request whose handler panicked ended its span without an error.** The
  panic passed through `Middleware` on its way to goichi's `Recover`, so the
  span had no status code and an unset status. It now gets
  `http.response.status_code` 500, `error.type` `panic` and an error status.

## [0.2.0] - 2026-12-10

Requires goichi v0.15.0 or later.

### Changed

- **Breaking: gRPC tracing moved to the `grpctrace` package.**
  `goichiotel` imported `google.golang.org/grpc` for its interceptors, so an
  app that traced only HTTP linked gRPC and protobuf: the README quick start
  with `Middleware` built to 19.6 MB (linux/amd64, stripped, goichi v0.15.0)
  and is now 11.1 MB. `goichiotel.UnaryServerInterceptor` and
  `goichiotel.StreamServerInterceptor` are now
  `grpctrace.UnaryServerInterceptor` and `grpctrace.StreamServerInterceptor`
  in `github.com/goichi-dev/goichi/otel/grpctrace`. They take the same
  `goichiotel.Config` and record the same spans, under the same
  instrumentation scope.

## [0.1.0] - 2026-12-10

First release. Requires goichi v0.14.0 or later.

### Added

- `Middleware` records a server span per request, named after the route
  pattern (`GET /users/:id`) and joined to the caller's W3C trace context. The
  span is in `Context.Context()` for child spans.
- `UnaryServerInterceptor` and `StreamServerInterceptor` do the same for gRPC.
- `ProxyRequest` passes the trace to proxied upstreams as `proxy.Config.ModifyRequest`.
- `Config`: `TracerProvider` and `Propagators` (default the global ones),
  `PublicEndpoint` (new trace per request, caller's trace only linked, incoming
  baggage dropped) and `Filter`.
- The query string, headers and bodies are never recorded; the client address
  comes from `Context.ClientIP`; attributes are built only for sampled spans.

[Unreleased]: https://github.com/goichi-dev/goichi/compare/otel/v0.2.0...HEAD
[0.2.0]: https://github.com/goichi-dev/goichi/releases/tag/otel/v0.2.0
[0.1.0]: https://github.com/goichi-dev/goichi/releases/tag/otel/v0.1.0
