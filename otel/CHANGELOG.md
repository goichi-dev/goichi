# Changelog

Changes to the `github.com/goichi-dev/goichi/otel` module. It is versioned on its
own, with tags `otel/vX.Y.Z`; goichi's own changes are in [../CHANGELOG.md](../CHANGELOG.md).
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

## [Unreleased]

## [0.3.2] - 2026-12-29

Requires goichi v0.23.0 or later.

### Security

- **`ProxyRequest` with `PublicEndpoint` let headers of another propagator than W3C's through**, such as the client's B3
  headers, for a request that `Filter` leaves out. Affected: v0.1.0 to v0.3.1.

## [0.3.1] - 2026-12-28

Requires goichi v0.23.0 or later.

### Security

- **`ProxyRequest` let trace headers of the client through to the upstream.** It
  replaced `traceparent` but left the client's `tracestate` when the trace had
  none of its own, and `baggage`, also with `PublicEndpoint`, whose clients must
  not reach the traces behind it. Headers of the propagator are now replaced as a
  whole, and with `PublicEndpoint` the client's never go upstream. Give
  `ProxyRequest` the same `Config` as `Middleware`.
  Affected: v0.1.0 to v0.3.0. Without the update, delete the three headers in your own `ModifyRequest` before
  it calls `ProxyRequest`.

## [0.3.0] - 2026-12-21

Requires goichi v0.23.0 or later.

### Changed

- Go 1.27.5 or later is required.
- An error answered by an app's `ErrorHandler` with a status below 400 is
  recorded with the status of a `goichi.HTTPError` it carries, instead of 500.
- `google.golang.org/grpc` moves from v1.85.1 to v1.86.0.
- `github.com/valyala/fasthttp` moves from v1.83.0 to v1.84.0.

## [0.2.1] - 2026-12-11

Requires goichi v0.16.0 or later.

### Fixed

- **A span could carry a different status code from the response.** When the
  handler returned an error, the span took 500, 422 or 400 from the error's type,
  even if the app's `ErrorHandler` answered something else, and a middleware that
  turned the error into a response of its own (a 409, say) was not seen at all.
  `Middleware` now answers the error with goichi's `Context.AnswerError` before it
  reads the status, so the span records the status the client gets. Register it
  before (outside) middleware that turns errors into responses of its own.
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

[Unreleased]: https://github.com/goichi-dev/goichi/compare/otel/v0.3.2...HEAD
[0.3.2]: https://github.com/goichi-dev/goichi/releases/tag/otel/v0.3.2
[0.3.1]: https://github.com/goichi-dev/goichi/releases/tag/otel/v0.3.1
[0.3.0]: https://github.com/goichi-dev/goichi/releases/tag/otel/v0.3.0
[0.2.1]: https://github.com/goichi-dev/goichi/releases/tag/otel/v0.2.1
[0.2.0]: https://github.com/goichi-dev/goichi/releases/tag/otel/v0.2.0
[0.1.0]: https://github.com/goichi-dev/goichi/releases/tag/otel/v0.1.0
