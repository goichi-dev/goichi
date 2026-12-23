# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project follows
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

While the version is `v0.x`, breaking changes may land in any minor release.

## [Unreleased]

OpenTelemetry tracing ships as its own module, `github.com/goichi-dev/goichi/otel`,
with its own versions (`otel/vX.Y.Z`) and changelog: [otel/CHANGELOG.md](otel/CHANGELOG.md).

## [0.25.0] - 2026-12-23

### Added

- `goichi.MustEnv(name)` returns an environment variable and panics when it is not set or
  empty, for a secret the app must not run without.
- The start-up lines say whether unified JWT auth is on.

### Changed

- **An app that asks for JWT auth without a key does not start.** With an empty
  `Config.JWT.Secret`, as from an environment variable that is not set, auth was off and
  every route open without a word. `Listen`, `ListenGraceful` and `Test` now return an error
  when `Config.JWT` has any field set but no key, when a route is marked `NoAuth()` and
  there is no unified auth, and when `Config.JWT` was given a key after `New`, which had no
  effect. Remove `NoAuth()` from an app that has no unified auth.
- **`SetJWTAuth` without a key is refused in the same way**, and by `StartProtocols` and
  `StartAllProtocols` too. HTTP answered 401 to everything, so the app looked locked, but gRPC
  let every client in, and so did WebSocket, GraphQL and Connect on ports of their own.

### Fixed

- **`BasicAuth` let a user of `Users` whose password is empty in without one**, as when the
  password comes from an environment variable that is not set. Such a user can no longer log
  in. Since 0.10.0.
- `ListenGraceful` with `Multiprocess` and a configuration that is refused returns the
  error. It started child processes that failed, again and again.

## [0.24.3] - 2026-12-22

### Fixed

- `WrapHTTP` and the net/http protocol servers: a handler that goes on reading
  `r.Body` after its request was answered, as one inside `http.TimeoutHandler`
  does, read the body of a later request. It now gets
  `http.ErrBodyReadAfterClose`. Since 0.22.2.
- `middleware.Timeout` in `UseAll` or `MiddlewareAsProtocol`, in front of a
  protocol server on its own port: answers came out empty, and a handler that
  outlived the timeout read a later request. The handler now works on a copy of
  the request, as it does on a route. A WebSocket upgrade behind `Timeout` is
  answered with 500 instead of being accepted with nobody to serve it, on the
  shared port as well.
- `c.Context()` kept by middleware on a protocol server's own port ends with the
  request and keeps that request's values. Before, it never ended and later read
  the values of other requests.
- Middleware of `UseAll` on a protocol server's own port follows
  `ServerConfig.TrustedProxies` and `Config.JSON`. Before, `ClientIP` gave the
  address of the proxy there, so `RateLimiter` counted every client behind it as
  one.

## [0.24.2] - 2026-12-22

### Fixed

- A typed handler's input with a field whose type has its own `UnmarshalJSON`
  or `UnmarshalText` (`time.Time` aside), or an app with its own JSON codec,
  gets a fresh struct per request again. 0.24.1 reused the struct and handed its
  pointer to that code, so a value that kept the pointer and wrote through it
  later changed the input of a later request: one request's data could reach
  another. 0.24.1 is retracted; no other version has this.

## [0.24.1] - 2026-12-22

### Changed

- A typed handler reuses its input struct between requests instead of
  allocating one per request: one allocation less on a route with parameters
  (16 bytes for one string parameter). The struct is zeroed before it is used
  again and a failed `Bind` drops it. An input with `SetDefaults`, or an app with
  its own `Validator`, keeps a fresh struct per request, since both are handed
  its pointer.
- `IsHTTPS`, `SecurityHeaders`, Secure cookies, CORS, Logger, ETag and
  Compress look up the request headers they read without copying and
  normalizing the name on every request. `IsHTTPS` took about a sixth of a
  static request with the default middleware.

### Fixed

- The proxy's `StripPrefix` is cut without regard to ASCII case when the route
  the request matched starts with it, as the router matched it: `/Api/admin`
  on an `/api/*` route with `StripPrefix: "/api"` reaches the upstream as
  `/admin`. It was sent as `/Api/admin`. With `RoutingConfig.CaseSensitive`, or
  for a proxy added with `Use`, the prefix is cut only as written.

## [0.24.0] - 2026-12-22

### Changed

- The value of an unnamed catch-all, such as `/files/*`, is read with
  `c.Param("*")`, and a typed handler fills a field tagged `param:"*"`, as in
  Fiber; `c.Params` gives it the key `*`. It had an empty key, so only
  `c.Param("")` read it. The OpenAPI document still names it `wildcard`.
- The router finds the tree of a standard method (GET, POST, PUT, PATCH,
  DELETE, HEAD, OPTIONS) without a map lookup, about 15 ns less per request.
- `Bind` and typed handlers allocate less: the fields a body may not set are
  copied aside before the body is decoded only when they already hold a value,
  and zeroed again after it otherwise. A `Bind` of a fresh struct with query,
  header and JSON fields went from 4 allocations to 1, about 10% faster.
- A request to a route without parameters no longer allocates: the router
  matches the path where fasthttp holds it and copies it only for a route with
  parameters, whose values a handler may keep after the request.
- `Bind` reads a slice field tagged `header` as the header's comma-separated
  list: `X-Tags: a, b` gives two elements, as two `X-Tags` lines do (RFC 9110
  section 5.3), and as the OpenAPI document of a typed route says. Commas inside
  double quotes do not split, and empty elements are dropped. It took each line
  as one element, so `a, b` was one string or a failed number.
- `DocsConfig.Version` left empty shows no version in the document. It showed
  the tagged version of the module the program was built from, which tells
  anyone who can read the docs which release runs; set `Version` to show one.
- `Context.Params` is documented: the parameters of the matched route, names
  and values in path order, for middleware that needs every parameter, as
  Fiber's `c.Route().Params` gives their names.

### Fixed

- A catch-all route matches an empty rest: `/files/*path` answers `/files/` and,
  without `StrictSlash`, also `/files`, with `path` empty, as the router already
  treats `/files` and `/files/` as one path. Both answered 404, or reached a
  `/:name` route beside it, and `StrictSlash` matched only `/files/`. With
  `StrictSlash`, `/files` still does not match, unlike Fiber's `StrictRouting`:
  add a `/files` route for it. `/*` also answers `/`.
- The OpenAPI document of a typed route listed, in the request body, the
  `query`, `param` and `header` fields of an embedded struct that has a JSON
  name, such as `Filter` in ``struct{ Filter `json:"filter"` }``. `Bind` never
  takes them from the body; they are now left out of it and stay parameters.
- `Bind` fills the `query`, `param`, `header` and `form` fields of an
  embedded struct whose type is not exported, such as `struct{ paging }`. It
  skipped them, while it kept a JSON body from setting them too, so they were
  always zero without an error. A typed route now also checks them when it is
  added, and the OpenAPI document lists them.
- `Bind` fills the same fields of an embedded struct pointer, such as
  `struct{ *Paging }`, and allocates the struct only when the request has a
  value for one of them, so it stays nil otherwise. It left them unset as well.
  The OpenAPI document lists them as optional, form fields included.
- `Context.Status` with a code outside 200-599 sets 500, and `JSON`, `Text`,
  `HTML` and `Bytes` then return an error for the error handler, as a `Reply`
  status outside that range already did. A 1xx status written as the answer
  left the client waiting for another one on the same connection, so the next
  request's answer was read as this one's; 0 was sent as 200. Code that called
  `Status` with such a code now answers 500: use a status from 200 to 599.

## [0.23.0] - 2026-12-21

### Added

- **Typed handlers.** `goichi.Get`, `Post`, `Put`, `Patch` and `Delete` add a route
  whose handler takes the request as a struct and returns the answer:
  `goichi.Post(app, "/orders", func(c *goichi.Context, in CreateOrder) (Order, error) {...})`.
  The request is bound and validated before the handler runs; the result is sent
  as JSON (`201` for `Post`), text, bytes or `204`. They take an app, a group or
  a router, and cost the allocations of the hand-written route with `Bind`. A
  `query`, `param`, `header` or `form` field of a type `Bind` cannot fill, such as
  `time.Time`, panics when the route is added.
- `goichi.Reply[T]` lets a typed handler choose the status of its answer, from 200
  to 599; any other status is answered `500`.
- `goichi.HTTPError` is an error with a status and a message of its own, such as
  `&goichi.HTTPError{Status: 404, Message: "order not found"}`, answered as
  `{"error": "order not found"}` from any handler. A status outside 400-599 is
  answered `500` without the message.
- **OpenAPI 3.1 from typed routes.** `DocsConfig{Auto: true}` builds the document
  from the typed routes when the app starts: paths, parameters, bodies, answers,
  required fields and limits come from the types and their tags, and each
  operation gets an `operationId` such as `get-users-by-id`. With `Spec`, the
  typed routes are added to an existing OpenAPI 3.1 document.
- `DocsConfig.Version` sets the version shown in the document; empty takes the
  tagged version of the module the program was built from, or `1.0.0`.

### Changed

- **Go 1.27.5 or later is required.** Go 1.26 is no longer supported, and every
  module of goichi says `go 1.27.5` in its `go.mod`.
- The X-Request-ID that `RequestID` makes is now a UUIDv7 from Go's `uuid`
  package, such as `01a293e0-8bee-7f4e-a1ca-385c353362e6`. It starts with the
  time, so IDs sort in the order they were made. It was 32 random hex digits. An
  incoming X-Request-ID is kept by the same rule as before.
- `goichi.New` takes the `Config` as an optional argument: `goichi.New()` is an app
  with the defaults. `goichi.New(goichi.Config{...})` is unchanged.
- **fasthttp v1.84.0.** Closing a hijacked connection, such as a WebSocket, now
  frees its place under `MaxConnsPerIP` at once instead of when its handler
  returns. With 128 or more open connections, fasthttp now hands an idle keep-alive
  connection's buffers back to its pools between requests, so the requests of
  one connection may get different `RequestCtx` values. A handler that keeps
  anything of its `RequestCtx` after it returns was already wrong; now it shows
  sooner.
- `Bind` reads a struct type's tags once and keeps what it found, instead of on
  every request: a JSON body with header, query and param fields binds about a
  fifth faster, with the same allocations.

### Fixed

- `Validate` skipped `required` on a nil pointer field when another rule came
  before it, as in `validate:"min=1,required"`: a request without the field
  passed. A nil pointer now fails `required` wherever it stands.

### Removed

- `utils.UUID4` to `utils.UUID8`, deprecated since v0.22.0. Use `uuid.NewV4` of
  Go's `uuid` package, or `uuid.NewV7` for IDs that sort by time.

## [0.22.3] - 2026-12-21

### Security

- **`Bind` filled upload fields from a JSON body.** A `*multipart.FileHeader` or
  `[]*multipart.FileHeader` field took a JSON object of the same name, so a
  client could send `{"File": {"Filename": "x", "Size": 5}}` instead of an upload:
  `validate:"required"` passed, and the file's name and size were the client's.
  Opening it failed. Upload fields now take only the files of a multipart form.

### Changed

- `Bind` looks up which fields a JSON body may not fill once per call instead of
  twice, which 0.22.2 started doing on every JSON body.

## [0.22.2] - 2026-12-20

### Security

- **fasthttp v1.83.0.** Its security fixes reach goichi:
  - A request's trailers no longer stand in for its headers. A client could send a
    header that a proxy in front of goichi had removed, such as one used for
    authentication or the client's address, as a trailer, and middleware read it as
    if the proxy had passed it.
  - `WrapHTTP`, GraphQL and Connect no longer hand handlers request strings in
    buffers fasthttp reuses, which a net/http HTTP/2 client could keep and leak
    between requests.
  - Malformed header lines no longer appear in the error log.

  Since the same release, a net/http handler under `WrapHTTP` gets a context that
  wraps the `RequestCtx`: read it with
  `r.Context().Value(fasthttpadaptor.RequestCtxKey)` instead of a type assertion.
- **`Bind` filled header, query and param fields from a JSON body.** A field
  tagged `header`, `query` or `param` and without a `json` tag took a body key of
  the same name, in any letter case, whenever the request did not carry that
  header or parameter. A client could so set `UserID string \`header:"X-User-ID"\``
  to any value on a request that a proxy in front of goichi had left without
  the header. Such a field now takes its value only from where its tag says, or
  keeps the value it had before `Bind`. A field that should also be read from the
  body needs a `json` tag.

### Fixed

- **A streamed answer or a hijacked connection is told of a shutdown again.** Their
  `Context.Context` was held weakly, so once a garbage collection found nothing but a
  goroutine waiting on its `Done` channel, the shutdown no longer ended it: the
  stream ran on until its own end and held the shutdown for its whole time. The
  context now ends when the stream is written or the connection's handler returns,
  or at shutdown, whichever is first.
- The `url` validation rule refused control characters only before the `#`: a
  fragment could hold a line break or a DEL. It now refuses them anywhere.

## [0.22.1] - 2026-12-16

### Fixed

- **A request running at shutdown can finish.** `Context.Context` ended the moment
  the shutdown started, so a handler that gave it to a database, as it should,
  answered 500 at every deploy. It now ends when the time to finish is over
  (`ServerConfig.ShutdownTimeout`, or the context given to `App.Shutdown`). Answers
  that stream and connections a handler took over still end at once. A handler
  that waits on its context before it answers now holds the shutdown until then;
  `c.RequestCtx.Done()` closes when it starts.
- **GraphQL and Connect requests running at shutdown can finish too.** Resolvers and
  Connect handlers were cancelled as the shutdown started, on the shared port and
  for GraphQL on its own; a GraphQL client got `200` with `null`. A Connect server on
  its own port did the opposite and left calls running after the time was over; it
  now cancels them.
- Stopping the GraphQL or Connect server no longer makes a request that arrives
  meanwhile wait for the whole shutdown.

## [0.22.0] - 2026-12-16

### Added

- Package `pubsub`: `Hub` delivers messages by topic to subscriptions, within
  one process or, with a `Broker`, across every instance of an app. Publish
  never waits; a subscriber that falls `Config.Buffer` messages behind (64) is
  ended with `ErrSlow`. Topics are at most 256 bytes of UTF-8 and messages at
  most 1 MiB by default. The broker reconnects by itself and reports to
  `Config.OnError`.
- Module `github.com/goichi-dev/goichi/pubsub/redisbroker`: a `pubsub.Broker`
  on Redis pub/sub (`*redis.Client` or `*redis.ClusterClient`), one pattern
  subscription per instance, skipping its own messages. It pings Redis every
  five seconds, so a dropped or silent connection reaches `Config.OnError` and
  is subscribed again; `New` panics on a `*redis.Ring`, which cannot carry
  pub/sub.
- `middleware.Idempotency`: a request with an `Idempotency-Key` header runs
  once and a retry gets the first answer (`Idempotent-Replayed: true`); 409
  while it runs, 422 for the key on a different request, 400 for a malformed
  key or a missing one with `Required`. Keys are scoped to the token subject,
  the `Authorization` header or the client address (`Scope`). Answers of 1xx,
  408, 429 and 5xx, handler errors and panics are not kept. A failing store
  answers 503. The memory store drops its oldest answers when full.
- Module `github.com/goichi-dev/goichi/middleware/redisidempotency`: an
  `IdempotencyStore` in Redis for all instances of an app.
- `CacheConfig.Store` and `StoreTimeout` keep cached responses outside the
  process (`CacheStore`), with every rule of the memory cache. A store that
  fails or is slow is left alone for a second while requests run uncached.
- Module `github.com/goichi-dev/goichi/middleware/rediscache`: a `CacheStore`
  in Redis.
- `middleware.Webhook` checks the HMAC-SHA256 signature of a webhook body and
  answers 401 otherwise, with schemes for Standard Webhooks (default), GitHub,
  Stripe, Slack and LINE, or one of your own. Constant-time comparison,
  several secrets for rotation, a header sent twice refused, signed timestamps
  within `Tolerance` (five minutes).
- `ServerConfig.TLSConfig` serves the main port over TLS with certificates from
  a `tls.Config`, such as one with `GetCertificate`, instead of
  `TLSCertFile`/`TLSKeyFile` (setting both is refused). goichi serves a copy
  with TLS 1.2 at the lowest, also for the configurations `GetConfigForClient`
  returns, and keeps the ACME `acme-tls/1` protocol when the configuration
  lists it. `Multiprocess` is refused with such an ACME configuration.
- Module `github.com/goichi-dev/goichi/autotls`: certificates from Let's Encrypt
  or another ACME CA, obtained on the first handshake or with `Obtain` and
  renewed when a third of their lifetime is left (at most 30 days), over TLS-ALPN-01 on the main port or HTTP-01
  with `ListenHTTP`. Only the names in `Hosts` are requested; one request per
  name runs at a time, handshakes wait for it at most 20 seconds, and a failed
  request backs off from a minute up to an hour. Certificates are ECDSA P-256,
  so a client that offers only RSA cannot make it order a second one.
  `CacheDir` and `AcceptTOS` are required, and `DirectoryURL` must be https.

### Changed

- **Dependencies updated.** `github.com/vektah/gqlparser/v2` moves from v2.5.64
  to v2.5.65 and `google.golang.org/grpc` from v1.85.1 to v1.86.0. No goichi
  behaviour changes.

### Fixed

- A WebSocket server with `PongWait: 1` closed every connection as soon as it
  opened: the ping interval it takes from `PongWait` was rounded down to zero.

### Deprecated

- `utils.UUID4` to `utils.UUID8`: Go 1.27 has a `uuid` package. Use `uuid.NewV4`,
  or `uuid.NewV7` for keys that sort by time. `UUID5` and `UUID6` were never the
  versions their names say. They go away in a later release.

## [0.21.0] - 2026-12-14

### Added

- `WrapHTTP` serves a `net/http` handler, such as a gqlgen server, on a goichi
  route behind its middleware. The handler sees the path, the query and the
  form (URL-encoded, or multipart written again from the form goichi read, so a
  value holding the boundary or a gzip body reads the same) and the cookies the middleware checked, the route parameters as
  `r.PathValue`, and a context with the values and deadline of
  `Context.Context` that also ends when the server shuts down; headers set by
  middleware stay unless it sets the same one, and a panic is answered 500 (or closes a hijacked connection).
  Streaming and WebSocket work outside `middleware.Timeout`.

### Changed

- `Context.Context` no longer returns the fasthttp request context, which
  fasthttp reuses for later requests: a goroutine that kept it could read the
  user values of another client's request. It returns a context of the request
  that reads the request's user values while it runs and a copy of them after,
  and that is cancelled when the request has been answered or when the server
  shuts down. A streamed answer or a hijacked connection keeps using it after
  the answer, so for those only shutdown cancels it. Work meant to outlive the request should use
  `context.WithoutCancel(c.Context())`. Middleware that built on it, such as
  `Timeout` and the otel module, now keep the request's values too.

### Fixed

- **`middleware.BodyLimit` let a multipart body of any size in**, up to
  `ServerConfig.MaxRequestBodySize`, when one of its values or files held the
  boundary. fasthttp keeps only the form of a multipart body and writes it out
  again when asked for the body; with the boundary inside a value that fails,
  and the body it gives is a short error message. `BodyLimit` now takes the
  size of a multipart body from the Content-Length it was read with, which
  also spares writing every upload out again.
- **`middleware.Cache` with `Methods` including POST could give one multipart
  request the answer to another**: the default key hashed that same error
  message for different forms. With the default key, multipart requests of
  methods other than GET and HEAD are no longer cached.
- The proxy sent such a multipart request to the upstream with the error
  message as its body; it now sends the form with a boundary of its own.
- `Context.Bind` no longer writes a multipart body out again before reading
  its form.
- A WebSocket client of `protocol/websocket` that finished its handshake just
  as the server stopped was left open until it gave up: the server keeps a
  connection only after the client has its 101, so `Stop` did not see it. Such
  a connection now gets the going-away close.

## [0.20.0] - 2026-12-13

### Added

- Package `httpclient` calls other HTTP servers, on fasthttp. By default it
  connects to public addresses only, checked on the address the name resolved to
  at the moment of connecting, so a URL from a user cannot reach the internal
  network or a cloud metadata service. Time, answer size and redirects are
  limited, and tokens are not carried to another origin. `HTTP2: true` uses
  HTTP/2 through net/http with the same protection.
- `middleware.RateLimiter` is `RateLimit` with more to choose: `Key` for who
  shares a budget, `Store` to count for all instances together, `LimitReached`
  for the answer and `Headers` for the `RateLimit-*` headers. A store that fails
  leaves each instance counting for itself.
- Module `github.com/goichi-dev/goichi/middleware/redislimit`: a store for it in
  Redis. It has its own versions, `middleware/redislimit/vX.Y.Z`.
- `proxy.Config.Select` picks the upstream per request, by its name in
  `Upstreams`: one app in front of many tenants or versions. A name that is not
  listed is answered 404, so a client cannot steer the proxy to another address.
  `Proxy.SetUpstream` and `RemoveUpstream` change the list while it runs.
- `proxy.Config.IdleTimeout` sets how long an unused upstream connection is
  kept (10 seconds, as before). Keep it under the upstream's own keep-alive,
  such as 5 seconds in Node.js or 2 in gunicorn: a POST sent on a connection the
  upstream is closing at that moment is answered 502 and not sent twice.
- `proxy.Config.PreserveHost` sends the inbound `Host` upstream.
- `Context.SetPrivate` marks an answer as meant for one client, so `Cache` leaves
  it alone. Call it in authentication of your own; `JWT`, `KeyAuth` and
  `BasicAuth` do.

### Changed

- A certificate file without its key file, or the reverse, is an error when the
  server or protocol starts. It served clear text without a word.
- With `EnablePortMultiplexing`, `ServerConfig.TLSCertFile` encrypts gRPC and MQTT
  on the shared port too. They were served in clear text next to HTTPS.
- GraphQL: `MaxQueryDepth`, 10 by default, and `Timeout`, 30 seconds, had no
  effect and now do. A query may hold at most 1000 fields. Without introspection,
  errors no longer suggest field names.
- MQTT: `MaxMessageSize`, `MaxQueuedMessages` and `MaxConnections` had no effect on
  the broker and now do: 256 KB, 1000 and 5000 by default. A client has ten
  seconds to send its CONNECT.
- `ConnectServer` starts only when its `Enabled` is set, like every other protocol.
- A request over `MaxRequestBodySize` is answered 413 instead of 400, and requests
  that cannot be read are answered in JSON like every other error.
- `Config.Docs.Security` and `Config.Docs.Filter` were ignored, so a route meant to
  be left out was shown in the docs. A docs page without a scheme of its own
  takes `Config.Security`.
- The proxy answers 504 instead of 502 when the upstream does not answer in time.
- `proxy.Config.WebSocket` passes on upgrades to WebSocket only. Any other, such
  as h2c, is forwarded as a plain request.
- `proxy.Config.StripPrefix` matches whole path segments: `/api` turned
  `/apiadmin` into `/admin`.
- A WebSocket, GraphQL, MCP or Connect server whose `Enabled` is not set is no
  longer served on the shared port.
- Over the limit of 512 connections to one upstream, a request to the proxy waits
  for a free one until `Timeout` instead of being answered 502 at once.

### Removed

- `MQTTConfig.BrokerPath` and `PersistencePath`, which never did anything.
- The WebSocket transport of `GraphQLServer`. It never answered a handshake, and
  the client's connection was held until it left.

### Fixed

- **A proxied WebSocket upgrade could be sent with the headers of another client**,
  `Cookie` and `Authorization` included, when several arrived at the same moment:
  with `proxy.Config.WebSocket` the upstream then took one user for another. Every
  version with that option has this; update if you use it.
- **`middleware.Cache` gave one caller's answer to another** on routes behind
  `KeyAuth`, or behind `JWT` with a token from another header than
  `Authorization`. Only requests with `Authorization` or a cookie were left out.
  With `Methods` including POST, requests with different bodies shared an answer.
- **A client could reach any path of an upstream through a proxied WebSocket
  route.** With `proxy.Config.WebSocket`, bytes were piped both ways even when the
  upstream had refused the upgrade, so further requests on that connection went
  past the routes and middleware in front of the proxy. Now only an accepted
  upgrade is piped; any other answer is sent back like a plain one.
- **A client sending `Range` could spoil the cache for everyone.** `Cache` stored
  the partial answer (206) of a proxied upstream and served it as the whole file.
- **An app serving HTTPS could not proxy to an `http` upstream**: the proxy spoke
  TLS to every target once the client had.
- Headers set by middleware in front of the proxy or of `Timeout` were lost,
  among them `SecurityHeaders`, CORS and the rate limit headers. They now stay
  unless the upstream sends the same one.
- Behind `Timeout`, a request over HTTPS looked like plain HTTP: cookies were not
  marked `Secure`, and the proxy sent `X-Forwarded-Proto: http`.
- The proxy answered 502 to a POST, and `httpclient` failed one, when the server
  had closed the idle connection it was sent on, as many do after 5 seconds. A
  connection idle for a second is now checked, and replaced before anything is
  sent.
- `proxy.Config.MaxRetries` often tried the same target again, and did not cover
  WebSocket upgrades.
- The proxy could not connect to an upstream on IPv6, and answered 502 when an
  upstream sent more than 4 KB of headers. The limit is now 16 KB.
- The proxy added `User-Agent: fasthttp` to a request without one, and
  `Content-Type: text/plain` to an answer without one.
- `TCPProxy` without health checks gave up on a target for good after one failed
  connection. `IdleTimeout` cut a transfer that went one way only, and an error
  from a data hook left the connection half open.
- `Compress` compressed parts of a file (206), which spoiled them, and kept the
  strong `ETag` of the plain body. `ETag` gave a HEAD request the tag of an empty
  body when it came from a proxy.
- **Stopping the MQTT broker hung for good** when a client sent its CONNECT at that
  moment, and took up to 10 seconds for one that said nothing. `GRPCServer.Stop`
  ignored its context for up to two minutes for such a client. Both now close it,
  and a gRPC client gets 10 seconds to introduce itself.
- **One GraphQL request could keep a CPU busy for more than 20 seconds**: the time to validate a
  query grew with the square of its number of fields, before any limit applied.
- **Five bytes made the MQTT broker allocate 256 MB** for a client that had not
  logged in, and clients that stayed silent were kept forever.
- On a shared port a client that did not say which protocol it speaks was kept
  forever, and one that started HTTP/2 could fill the memory.
- `UseProtocol` middleware did not run for protocols on the shared port.
- `TCPProxy` and the MCP `HTTPServer` served a listener given with `SetListener` in
  clear text although certificate files were set, and `GraphQLServer`,
  `WebSocketServer` and `MCPServer` ignored that listener.
- On a shared port a protocol with certificate files of its own does not start
  unless the port is encrypted, and clients of a protocol that is not running are
  disconnected instead of kept waiting. Stopping one protocol no longer closes the
  port for the others.
- Stopping `MCPServer` or `WebSocketServer` a second time, after a restart, was a
  panic, and `MQTTBroker` could not be started again. It now can, and keeps the
  subscriptions of the app.
- The TCP proxy and MQTT on a shared port stopped accepting for good after one
  error, such as a moment without free file descriptors.
- One protocol that could not start kept others from starting.
- `MCPConfig.Timeout` did not end a tool call on the raw TCP server.
- `ConnectServer` could not be started again after `Stop`, and waited forever for
  the headers of a slow client.
- A protocol that failed to load its certificate kept its port.
- `ServerConfig.StartupBanner` had no effect with `Listen`.
- The `Bearer` scheme of a token is accepted in any case.
- `PrometheusConfig.Buckets` ending in `+Inf` made metrics Prometheus refuses.
  Repeated bounds and NaN are now refused at startup.
- `proxy.Config.Host` sent requests to that host instead of `Target`, and had no
  effect on WebSocket upgrades. It is now only the `Host` header. Its
  documentation said that an empty `Host` forwards the inbound one; plain requests
  have always carried the target's own host, and still do.
- `proxy.Config.MaxRetries` tried a POST or PATCH on another target even when the
  first one may have carried it out. Such a request is now tried again only when
  no connection was made.
- A proxied WebSocket upgrade ignored the path of the target URL, and failed for
  an `https` or `http` target without a port.
- A client could write lines of its own into the log, through a path or an error
  text with line breaks in it. Only the `Logger` middleware escaped them; now
  every log line does.
- `RateLimit` kept every client it had seen for up to two windows, so requests
  from very many addresses, which one IPv6 network provides, could fill the
  memory. It now holds at most 262144 clients.

## [0.19.0] - 2026-12-12

### Added

- `App.Shutdown(ctx)` stops the app from code, as SIGINT and SIGTERM do: for a
  Windows service, a test, or an app with signal handling of its own. Running
  requests may finish until `ctx` ends, then the `OnShutdown` functions run.
  `ServerConfig.ShutdownTimeout` sets the same limit after a signal.
- `App.SetNotFound` and `App.SetMethodNotAllowed` install the app's own 404 and
  405 answers. The global middleware still runs around them.
- `Context.Text`, `HTML`, `Bytes`, `SetHeader`, `Method`, `Path`, `Body`,
  `Queries` and `FormValue`, and the type `goichi.Map`. `FormValue` reads only
  the submitted form, never the URL.
- `ServerConfig.ServerHeader` sets the `Server` response header.
- `CORSConfig.ExposeHeaders` lists the response headers a page may read.
- `middleware.JSONCharset` sends `application/json; charset=utf-8` for a client
  that insists on it.
- `websocket.Handle` serves a WebSocket on an ordinary route, behind the route's
  middleware and with its parameters, stored values and JWT claims. By default
  only pages from the same host may connect, a message is at most 1 MiB and a
  route holds at most 10000 connections.
- `DocsConfig.Spec` shows an existing Swagger 2.0 or OpenAPI 3 document, such as
  the `swagger.json` of swag, instead of the generated one. `App.AddDocs` adds
  as many pages as the app has documents.
- `DocsConfig.Middleware` guards a docs page and its document.
- `WebSocketConfig.MaxMessageSize` and `WriteTimeout`, and
  `WebSocketConn.WriteMessage`.

### Changed

- Responses no longer carry `Server: fasthttp`. Set `ServerConfig.ServerHeader`
  to send a name.
- The proxy's default answer when no upstream can be reached is
  `{"error":"bad gateway"}`. The cause, which named the upstream's address, goes
  to the log instead of the client.
- `WebSocketServer` refuses messages over 1 MiB. Set
  `WebSocketConfig.MaxMessageSize` for larger ones.
- `WebSocketServer.Broadcast` no longer waits for the clients. One that is more
  than 8 MiB behind is disconnected.
- The docs page loads a fixed version of Scalar, 1.86.2, and the browser checks
  its hash. It loaded whatever was published last. Scalar's developer tools and
  AI chat, which send the API document to its servers, are off.
- The WebSocket and GraphQL servers time out a client that is slow to send its
  request or to read the answer.
- In multiprocess mode the master runs the `OnShutdown` functions too.

### Fixed

- **The HTTP proxy forwarded the decoded request path without encoding it
  again**, for plain requests and WebSocket upgrades. The upstream could read
  another path than the middleware in front of the proxy had checked: a rule
  for `/api/admin` did not match `/api/admin%3F`, which reached the upstream as
  `/api/admin`. A path holding a space or `%` failed with 400. The upstream now
  decodes the same path goichi routed on.
- **A client of `WebSocketServer` could stop the process or exhaust its
  memory.** `Broadcast`, `SendToClient` and the pings wrote to one connection at
  the same time, which panics and, from a goroutine of the app, ends the process.
  Messages had no size limit, and one client that did not read blocked
  `Broadcast` and then every new connection. `MaxConnections` could be exceeded
  by connecting at the same moment.
- `WebSocketServer.OnDisconnect` ran twice for each client.
- A proxied WebSocket stayed open after the upstream had left, for as long as
  the client did, and one whose upstream never answered the handshake had no
  time limit.
- A WebSocket upgrade through the proxy behind the `Timeout` middleware answered
  200 and dropped the connection. It now fails with an error in the log.
- The docs page linked a stylesheet on a mistyped host, `cdn.cssdelivr.net`. Its
  Content-Security-Policy kept browsers from loading it.
- gRPC, GraphQL and WebSocket ignored the time limit when stopping, so one
  client with an open gRPC stream kept the process from ending.
- The HTTP port stays open no longer than needed on shutdown: protocols and the
  HTTP server stop at the same time, each with the full time limit.
- In multiprocess mode the master left its children running when it was told to
  stop. It now stops them and waits for them.
- A response sent during the shutdown carries `Connection: close`, and open
  WebSocket connections get a "going away" close frame.

## [0.18.0] - 2026-12-12

### Added

- `CORSConfig.AllowCredentials` and `CORSConfig.AllowOriginFunc`. Credentials
  with the origin `"*"` or `"null"` panic when the middleware is built, and the
  function is never asked about `"null"`, which any site can send.
- `Config.Validator` replaces the validate tags in `Context.Bind` with the app's
  own validator, such as `validate.Struct` of go-playground/validator. Its error
  becomes `ValidationError.Err` with the same text; the default error handler
  answers 422 without that text.
- `Context.LookupQuery(key)` tells a query parameter that is present but empty
  from one that is absent.

### Fixed

- **A panic in application code could stop the whole server.** goichi ran this
  code on goroutines that `Recover` does not reach: a handler behind the
  `Timeout` middleware, the callbacks of the WebSocket server
  (`OnConnect`, `OnMessage`, `OnDisconnect`), the hooks of the TCP proxy, tools
  of the raw TCP MCP server, and MQTT subscribers on the broker and the client.
  Where a client can trigger such a panic, one request or message was enough.
  Under `Timeout` the panic now continues in the middleware around it, so the
  client gets a 500 and `Logger` and `Prometheus` record it. Elsewhere it is
  logged with its stack; the WebSocket or TCP connection it happened on is
  closed, the MCP call gets an error, and an MQTT subscriber goes on with the
  next message.
- **A handler that went on after `Timeout` had answered could crash the server**
  with `concurrent map writes`, which cannot be recovered, by calling `Set` on
  the context or on its session while the middleware around it did. The handler
  now has its own copy of the locals, handed back when it finishes in time, and
  a `Session` is safe for concurrent use.

## [0.17.0] - 2026-12-12

### Added

- Package `session`: server-side sessions in a cookie, with a `Store` interface
  and an in-process `MemoryStore`. A session is created only when a handler
  stores something; IDs are 256 random bits made by the server, and an ID the
  store does not know is ignored rather than adopted (no session fixation).
  `Regenerate` gives a new ID on login, `Destroy` deletes the session and clears
  the cookie; a request still running with the old ID cannot bring it back
  (`Store.Update` writes only to a session that still exists). Idle (30 min) and
  absolute (24 h) timeouts by default; the cookie is HttpOnly and SameSite=Lax,
  and Secure on HTTPS. The `Timeout` middleware also cancels a slow store.
- Module `github.com/goichi-dev/goichi/session/redisstore`: a `session.Store`
  on Redis (`*redis.Client`, cluster or ring from go-redis v9), so instances
  share sessions and they survive a restart. Redis expires each key by itself;
  `WithPrefix` separates apps sharing a database. It is its own module, tagged
  `session/redisstore/vX.Y.Z`, so goichi itself does not depend on a Redis
  client.
- `Context.SaveUpload(file, dir, UploadRules{MaxSize, Types})` stores an
  upload under a new random name with the extension of its detected type, never
  the client's file name. The type is judged from the content, nothing is
  accepted while `Types` is empty, `MaxSize` defaults to 10 MiB and is enforced
  on the bytes read, and the file is created with `O_EXCL` and mode 0600 inside
  `dir` opened as an `os.Root`. Errors `ErrUploadTooLarge` and `ErrUploadType`.

## [0.16.0] - 2026-12-11

Build with Go 1.27.5 or 1.26.12 or later: they fix six standard library
vulnerabilities that a goichi server reaches (GO-2026-7037, GO-2026-7038,
GO-2026-7039, GO-2026-7049, GO-2026-7051, GO-2026-7052).

### Added

- **`Context.AnswerError(err)`** writes the response for an error now, through
  the app's error handler, so middleware that reports a request's status can
  see the status the client gets. Each error is answered once: an error that was
  already answered, or one wrapping it with `%w`, is left alone, by the router
  too. `Context.ErrorHandler` holds the handler; the router sets it.

### Changed

- **`Context.JSON` replaces the response body** instead of appending to it.
  Calling it twice, for example in a middleware that turns an error into its own
  response after something else had written one, sent both documents back to
  back, which no client can parse.

### Fixed

- **`Logger` and `Prometheus` recorded 200 for a request that failed with an
  error.** The router turned the error into its 500 (or 422, 400, or whatever
  `ErrorHandler` chose) only after every middleware had returned, so both read
  the status before it was set: the client got a 500, the log said 200 at INFO,
  and `http_requests_total` counted a 200. Both now call `AnswerError` when an
  error reaches them, whether a handler or a middleware returned it. Register
  them before (outside) middleware that turns errors into responses of its own,
  or they answer the error first.
- **`Timeout` dropped values a handler stored with `Set`** when the request had
  no locals before it, because the handler ran on a copy of the context.
- **`Logger` and `Prometheus` missed requests whose handler panicked.** The
  default `Recover` sits outside every middleware added with `Use`, so the
  panic passed straight through them: `Logger` wrote no line for the request,
  `Prometheus` counted no request and no 500, and `http_requests_in_flight`
  stayed one higher for good. Both now record such a request as a 500 and let
  the panic go on to `Recover`, which still writes the response.

## [0.15.1] - 2026-12-10

### Fixed

- **A route parameter could come back empty.** Routes that share a parameter
  position shared its name too, and the first route registered won: with
  `/u/:id` and `/u/:name/posts`, a request for `/u/alice/posts` reached the
  second route with `c.Param("name")` empty and the value under `id`. Each route
  now binds its own parameter names.
- **A catch-all that is not the last segment, such as `/f/*rest/x`, is refused
  with a panic when the route is registered.** It was accepted and took over the
  catch-all at the same position, so `/f/*path` registered before it was never
  reached again. The README and package docs already said a catch-all must end
  the route.
- **`SetCookie` let an encoded control character into the `Set-Cookie`
  header.** It checked `Path` for control characters before fasthttp
  percent-decodes it, so `Path: "/x%00y"` reached the header as a raw NUL, which
  HTTP forbids in a header and a browser may answer by dropping the cookie. A
  path that holds a control character or a semicolon once decoded is now refused
  with an error, and nothing is set. Encoded CR, LF and semicolons were already
  turned into spaces, so no header or attribute could be injected.
- **`ClientIP` read past an empty entry at the start of an `X-Forwarded-For`
  line.** An empty entry anywhere else, as in `a,,b`, ends the walk at the
  nearest trusted proxy, but in a line such as `,10.0.0.1` the empty first
  entry was skipped and the walk went on into the line before it, which is
  further from the trusted proxies. It now ends there too. A trusted proxy does
  not write such a line, so this was not a way to spoof the address through a
  proxy that appends correctly.

## [0.15.0] - 2026-12-10

### Changed

- **Breaking: apps that do not use gRPC no longer link it.** The root package,
  `middleware` and `protocol` imported `google.golang.org/grpc`, so every goichi
  binary carried gRPC and protobuf, about 8 MB, even a REST-only one. The README
  quick start built to 18.9 MB (linux/amd64, stripped) against 9.4 MB for the
  same app on fiber v3, and the root package pulled in 379 packages. gRPC now
  lives only in `protocol/grpc`: the quick start is 10.7 MB and the root package
  pulls in 270. Moved:

  - `App.UseGRPCUnary` and `App.UseGRPCStream` are now `GRPCServer.UseUnary`
    and `GRPCServer.UseStream`, on the server they apply to.
  - `middleware.GRPCLogger` and `middleware.GRPCStreamLogger` are now
    `Logger` and `StreamLogger` in `protocol/grpc`.
  - `middleware.GRPCRecover` and `middleware.GRPCStreamRecover` are removed:
    the gRPC server recovers panics itself (see Security).
  - `UnifiedMiddleware` and `App.UseUnified` are removed; pass the HTTP half
    to `App.UseProtocol` and the interceptors to `UseUnary` / `UseStream`.
  - `protocol.GRPCUnaryInterceptable`, `protocol.GRPCStreamInterceptable`,
    `GRPCServer.SetUnaryInterceptorSource` and
    `GRPCServer.SetStreamInterceptorSource`, which only linked the app to the
    server, are removed.

  **Upgrading:** register interceptors on the server you create:

  ```go
  srv := grpc.NewGRPCServer(cfg)
  srv.UseUnary(grpc.Logger())
  srv.UseStream(grpc.StreamLogger())
  app.RegisterProtocol(srv)
  ```

### Security

- **A panic in a gRPC call no longer stops the server or reaches the client.**
  grpc-go does not recover panics, so without `middleware.GRPCRecover` one call
  that panicked ended the whole process; with it, the client received
  `internal server error: ` followed by the panic value, which can hold
  internal details. The gRPC server now always recovers panics in handlers and
  interceptors, ends the call with `INTERNAL` "internal server error", and logs
  the method, the panic value and the stack. Interceptors added with
  `UseUnary` / `UseStream` see a handler's panic as that error, so
  `grpc.Logger` and tracing record the failed call.

## [0.14.0] - 2026-12-10

### Added

- **MCP over Streamable HTTP.** `mcp.NewHTTPServer` serves the tools,
  resources and prompts of an `MCPServer` at one URL (default `/mcp`), so
  Claude Code, Claude Desktop and other MCP clients connect with
  `claude mcp add --transport http`. With port multiplexing it is mounted on
  the main router behind the app's middleware and unified JWT auth; otherwise
  it listens on its own port. It speaks protocol versions 2025-11-25,
  2025-06-18 and 2025-03-26 and implements `initialize`, `ping`, `tools/list`,
  `tools/call`, `resources/list`, `resources/read`, `prompts/list` and
  `prompts/get`. Requests are stateless and each is authenticated; a body
  must be `application/json`, a browser `Origin` must be on this machine or in
  `AllowedOrigins` (DNS-rebinding defence), and without auth only direct,
  unproxied clients on this machine are served unless `AllowAnonymous` is set.
  Tool calls run under `Timeout`, a panic becomes a failed call, and
  `mcp.GetClaims` gives a tool the caller's JWT claims. `CallToolResult`,
  `Content` and `TextContent` let a tool shape its result. The raw-TCP
  `MCPServer` transport is unchanged.

## [0.13.1] - 2026-12-10

### Changed

- **Indirect dependencies updated.** `golang.org/x/net` moves to v0.65.0,
  `golang.org/x/text` to v0.45.0, `github.com/coder/websocket` to v1.8.16 and
  `google.golang.org/genproto/googleapis/rpc` to its 2026-12-08 revision. No
  goichi behaviour changes.

### Fixed

- **An IPv6 `Address` works for the protocol servers.** The GraphQL, gRPC,
  ConnectRPC, WebSocket, MQTT and MCP servers and the TCP proxy joined
  `Address` and `Port` with `"%s:%d"`, so `::1` became `::1:8083`, which does
  not parse, and the server failed to start; the MQTT client could not reach a
  broker at an IPv6 address either. They now use `net.JoinHostPort`.
- **`IPHash` keeps a WebSocket client on the backend its requests reach.**
  Upgrade requests were hashed by the connection's address instead of
  `Context.ClientIP`, so behind a trusted load balancer every WebSocket went
  to one backend, not to the one serving the same client's HTTP requests.

## [0.13.0] - 2026-12-10

### Added

- **`MCPConfig.AllowAnonymous`** lets an MCP server with no auth configured
  serve clients on other machines; see Security.
- **`Context.FromTrustedProxy`** reports whether the connection comes from one
  of `ServerConfig.TrustedProxies`, for code that has to decide whether to
  believe a header such a proxy sets.

### Security

- **The reverse proxy no longer passes on forwarding headers a client sent.**
  Unless a request comes from one of `ServerConfig.TrustedProxies`,
  `proxy.New` and `proxy.Balance` drop every `X-Forwarded-*` header,
  `Forwarded`, `X-Real-IP`, `CF-Connecting-IP` and `True-Client-IP` before
  setting `X-Forwarded-For`, `X-Forwarded-Proto`, `X-Forwarded-Host` and
  `X-Real-IP` themselves, on plain requests and WebSocket handshakes alike. A
  client could send `X-Forwarded-Proto: https` over plain HTTP, put any address
  at the start of `X-Forwarded-For`, or set `X-Forwarded-User` or
  `CF-Connecting-IP`, and the upstream, which trusts the proxy, believed it.
  Spellings with `_`, such as `X_Forwarded_For`, are dropped even from a
  trusted proxy, since some servers read them as the `-` header.
- **From a trusted proxy, every `X-Forwarded-For` line is kept.** Only the
  first was, so a proxy that added its own line lost it and the upstream saw
  the line the client wrote. `X-Real-IP` is now the address `ClientIP`
  resolves rather than the trusted proxy's own.

  **Upgrading:** a goichi proxy behind a load balancer or CDN must list it in
  `ServerConfig.TrustedProxies`; otherwise the upstream sees the balancer's
  address, and `http` when the balancer reaches the proxy over plain HTTP.
- **Without auth, the MQTT broker and the MCP server serve only clients on the
  same machine.** Both listen on `0.0.0.0`, and with no JWT configured anyone
  who could reach the port could connect: `MQTTConfig.SetDefaults` turned
  `AllowAnonymous` on whenever `AuthEnabled` was off, so any client could
  publish to and read every topic, and the MCP server ran any tool for anyone.
  Now a client whose address is not loopback is refused (MQTT CONNACK "bad
  username or password", MCP `-32001 unauthorized`) until auth is configured
  or `AllowAnonymous` is set; `MQTTConfig.AllowAnonymous` no longer defaults
  to on. The server logs which mode it started in.

  **Upgrading:** a broker or MCP server that serves other machines without a
  token needs `AllowAnonymous: true`. Clients reaching it through a proxy on the
  same host look local, so configure auth there.

## [0.12.0] - 2026-12-10

### Added

- **`SendFS` and `DownloadFS` tag files that have no modification time**,
  such as those in an `embed.FS`, with a weak `ETag` from their length and
  CRC-32C, and answer `304` when `If-None-Match` holds it. Such files used to
  carry neither `ETag` nor `Last-Modified`, so browsers fetched embedded pages
  and assets again on every visit, and the `ETag` middleware passes over a
  streamed file. The tag is computed on each request from the file's
  contents, so a file that changes gets a new tag; files over 8 MiB get none.
  Files with a modification time keep using `Last-Modified`.

### Changed

- **A request `Bind` cannot read is answered with `400`.** A malformed JSON or
  multipart body, or a value that does not fit its field (`?n=300` for an
  `int8`, `?page=abc` for an `int`), is now a `*BindError` (also
  `goichi.BindError`); returned from a handler it becomes `400` with
  `invalid request body` or `invalid value for field <name>`, where the name
  is the one in the field's `form`, `query`, `param` or `header` tag, never
  the parser's message. It used to be a plain error, so `return err` answered
  `500`. A `*ValidationError` or `*BindError` wrapped with `%w` is recognised
  too; a wrapped validation error used to become `500`.

### Security

- **Malformed requests no longer copy request bytes into the log.** fasthttp's
  `SecureErrorLogMessage` is now on for the main server and the standalone
  GraphQL and WebSocket servers. Without it, a request that failed to parse
  was logged with its whole header block, so a bad request line or header
  wrote `Authorization`, cookies or a `?token=` into the log.
- **fasthttp v1.82.0 and grpc v1.85.1.** fasthttp hardens multipart and
  request-line parsing, answers a request target that carries a fragment
  (`GET /a#b`) with `400` as RFC 9112 requires, and no longer skips
  compression when its compression workers are saturated: before, `Compress`
  could send an empty body labelled `gzip` or `deflate` under very heavy load.
  grpc fixes a server-side leak when an `InTapHandle` rejects an RPC (goichi
  sets none). fasthttp v1.82.0 requires a pseudo-version of
  `github.com/molecule-man/go-brrr`, its Brotli library, which every module
  using goichi picks up.

## [0.11.0] - 2026-12-09

### Added

- **`Bind` reads forms.** A body sent as `application/x-www-form-urlencoded`
  or `multipart/form-data` fills the fields tagged `form`, and a field of type
  `*multipart.FileHeader` or `[]*multipart.FileHeader` receives the uploaded
  files of that name; any other body is decoded as JSON, as before. A slice
  field takes every value of a repeated form field, query parameter or header,
  and a pointer field is set only when its value is present.
- **More validation rules:** `omitempty`, `alphanum`, `url` (http and https
  only, so `javascript:` links fail), `uuid`, `len`, `gt`, `gte`, `lt`, `lte`
  and `oneof` (space-separated values). Nested structs, pointers to structs and
  slices of structs are validated too, reported as `address.city` or
  `items[0].name`.
- **`middleware.NewPrometheus`** exports request metrics in the Prometheus text
  format with no new dependency: `http_requests_total` by method, route and
  status, the `http_request_duration_seconds` histogram by method and route
  (buckets in `PrometheusConfig.Buckets`), and `http_requests_in_flight`.
  Install `Middleware()` with `app.Use` and mount `Handler()` on a path such
  as `/metrics`, kept off the public internet. Labels use the registered
  route, unknown methods are counted as `OTHER` and unmatched paths as route
  `unmatched`, so clients cannot add series. About 30 ns per request with no
  allocation.
- **`Logger` takes a `LoggerConfig`:** `Logger` sends one `slog` record per
  request (method, path, route, status, duration, ip, request_id; Warn for 4xx,
  Error for 5xx), so `slog.NewJSONHandler` gives JSON lines; `SkipPaths` and
  `Skip` leave requests such as health checks out. `Logger()` without a config
  logs as before.
- **`Context.Route`** holds the pattern of the matched route (`/users/:id`),
  empty when no route matched. Setting it costs about 6 ns per request.
- **JWT verification with public keys.** `JWTConfig.PublicKey` checks tokens
  from an identity provider: RSA of 2048 bits or more (RS256-512, PS256-512),
  ECDSA on P-256, P-384 or P-521 (the matching ES algorithm) or Ed25519
  (EdDSA). Only the algorithms of the key's type are accepted, so an HMAC
  token signed with the public key as its secret is rejected. `Keys` maps key
  IDs for providers that rotate keys; a token naming an unknown `kid` is
  rejected. `Issuer`, `Audience` and `Leeway` check `iss`, `aud` and clock
  skew, also with `Secret`. `ParsePublicKeyPEM` reads a key from PEM. Every
  protocol takes the same check: the built-in servers gain `SetAuthVerifier`,
  and registering a protocol that only implements `SetAuthSecret` while public
  keys are configured panics instead of leaving it unauthenticated.
  `NewJWTVerifier` exposes the check for your own use.
- **`JWTConfig.JWKSURL`** takes an identity provider's JSON Web Key Set
  (`https` only, or `http` on loopback). Nothing is fetched at startup; the
  first token that needs a key fetches the set, it is fetched again in the
  background after `JWKSRefresh` (default one hour), and at once when a token
  names a `kid` the set lacks, so a key rotation needs no restart. Such forced
  fetches happen at most once a minute and concurrent requests share one
  fetch, so tokens with made-up `kid`s cannot make the server hammer the
  provider. The response is capped at 1 MiB, redirects to `http` are refused,
  and keys get the same checks as `PublicKey`, honouring the key's `use` and
  `alg`. A failed fetch keeps the keys already held and is logged.

### Changed

- **An unknown `validate` rule panics** on the first use of the type, naming
  the rule and the field; it used to be ignored, so a typo such as
  `requried` switched the check off without a word.
- `min`, `max` and `len` count characters on strings, not bytes, so
  `min=3` accepts a three-letter Thai name. Their argument may be negative or
  fractional: `min=0.5` used to be read as `5` and `min=-1` as `1`.
- A form, query or header value too large for its integer field (`300` for an
  `int8`) is an error instead of wrapping around.
- Rules on unexported fields are no longer checked.
- `JWT`, `SetJWTAuth` and `New` panic on an invalid JWT configuration (a key
  of an unsupported type or strength, or `Secret` together with public keys).
  The verifier is built once, which makes an HS256-protected request slightly
  cheaper (8.8 → 8.2 µs, 49 → 43 allocations).
- `Validate` parses the tags of a type once and no longer allocates when the
  value is valid: about 2.6 times faster (910 → 350 ns for a four-field
  struct), and `Bind` of a JSON body about 1.5 times (1.5 → 1.0 µs, 11 → 3
  allocations).

## [0.10.0] - 2026-12-09

### Added

- **`Context.ClientIP` and trusted proxies.** List the reverse proxies in front
  of the app in the new `ServerConfig.TrustedProxies` (IP addresses or CIDR
  ranges) and `ClientIP` returns the client's address from the header they
  set: `X-Forwarded-For` by default, read from the right so that entries a
  client forged on the left are skipped, or a single-address header such as
  `CF-Connecting-IP` named in `ServerConfig.ProxyHeader`. The header is ignored
  unless the connection comes from a trusted proxy, and with no proxies listed
  `ClientIP` is the connection's address, which a client cannot forge. `New`
  panics on an entry that does not parse. Also as `core.ClientIP` with a
  `core.ProxyTrust` from `core.NewProxyTrust`. On the default path a request
  costs one more field assignment; reading the address takes about 7 ns without
  proxies and about 120 ns through a two-entry `X-Forwarded-For`.
- **`Timeout` cancels the handler's context.** `Context.Context()` inside a
  handler under `Timeout` now carries the deadline and is cancelled when the
  timeout fires, so a database call given that context stops instead of
  running on after the client already got `503`. New `Context.SetContext`
  replaces the context for later handlers; values set that way reach the
  handler under `Timeout`. `Timeout` costs about 3% more per request (two more
  allocations), and nothing else changes.
- **Connection limits in `ServerConfig`:** `Concurrency` (connections served
  at once; over it a connection gets `503`), `MaxConnsPerIP` (over it `429`;
  counts the connection's address, so behind a proxy every client shares the
  proxy's quota), `MaxRequestsPerConn` (closes a keep-alive connection after
  that many requests) and `ReadBufferSize` (also the cap on request line plus
  headers; larger requests get `431`). Zero keeps fasthttp's defaults, so
  nothing changes unless you set them.
- **`middleware.BasicAuth` and `middleware.KeyAuth`.** HTTP Basic credentials
  checked against `Users` or a `Validator`, and an API key from a header
  (`X-API-Key` by default, never the URL) checked against `Keys` or a
  `Validator`. Secrets are compared as SHA-256 digests in constant time, also
  for unknown users and across every key, so timing reveals neither names nor
  keys; with nothing configured every request is rejected. BasicAuth puts the
  user name under `BasicAuthUserKey` and refuses a realm that could inject
  into `WWW-Authenticate`.
- **`middleware.ETag`** adds a weak `ETag` (body length and CRC-32C) to `200`
  GET and HEAD responses and answers `304` when `If-None-Match` holds it;
  about 0.3 µs for a 1 KiB body.
- **`middleware/pprof`** serves Go's runtime profiles. Only requests from a
  loopback connection without forwarding headers are answered unless
  `Config.Allow` says otherwise, so a reverse proxy on the same host does not
  expose them; anyone else gets `404`. It is its own package because
  importing it also registers the profiles on `http.DefaultServeMux`.
- **`middleware.CSRF`** rejects cross-origin state-changing requests from
  browsers with `403`, the same check as Go's `http.CrossOriginProtection`:
  `Sec-Fetch-Site` must be `same-origin` or `none`, or, from browsers without
  it, the `Origin` host must equal the `Host` header; requests with neither
  header (clients that are not browsers) pass, and `CSRFConfig.TrustedOrigins`
  lists other origins to allow. No tokens, no state, no change to forms, so
  cookie sessions are covered as they are. GET, HEAD and OPTIONS always pass.
  A POST costs about 48 ns with no allocation; GET about 3 ns.
- `RateLimit` and the HTTP proxy's IP-hash balancing now key on `ClientIP`, so
  behind a trusted proxy each client gets its own budget and target.

### Security

- **`Cache` no longer serves one user's response to another.** It skipped only
  requests carrying `Authorization`, so a page behind a session cookie was
  cached and handed to the next visitor. A request with a `Cookie` now bypasses
  the cache too, and a response is not stored when it sets a cookie, carries
  `Cache-Control` `no-store`, `private` or `no-cache`, has a
  `Content-Encoding`, is streamed, or adds a `Vary` header. A streamed body
  (`SSE`, `SendFile`) used to be read whole into memory, which never ends for
  an event stream. The cache is now bounded by the new `CacheConfig.MaxEntries`
  (default 10000) and `CacheConfig.MaxBytes` (default 64 MiB), where any query
  string a client sent used to add an entry. Put `Compress` and `CORS` outside
  `Cache`.
- **`Compress` keeps the `Vary` headers already on the response.** It replaced
  them with `Vary: Accept-Encoding`, dropping the `Vary: Origin` that `CORS`
  sets, so a shared cache could serve one origin's CORS answer to another. It
  also no longer compresses a body that already has a `Content-Encoding` (a
  proxied gzip response came out gzipped twice), honours `q=0` in
  `Accept-Encoding`, and skips types that are compressed already: images other
  than SVG, video, audio, `font/woff*` and archives.
- **`Logger` escapes control characters in the path.** The path it logs is
  percent-decoded, so `%0a` in a URL started a forged log line. Control
  characters and invalid UTF-8 are now written as Go escapes (`\n`), and the
  status is coloured only when the log goes to a terminal.
- **The default `Content-Security-Policy` no longer allows scripts from
  `cdn.jsdelivr.net`.** The allowance was there for the Scalar docs page, but
  it applied to every HTML page, and jsDelivr serves any npm package, which
  made the policy easy to get around. The docs page now sends its own policy
  for the origin of its `ScalarJSURL` (new `openapi.ScalarCSP`); every other
  page gets `default-src 'self'; style-src 'self' 'unsafe-inline';`.
- **`Strict-Transport-Security` no longer carries `preload`.** That token asks
  browsers to hard-code HTTPS for the domain and every subdomain, a commitment
  that takes months to undo; a framework should not make it for you.
- **`RequestID` keeps an incoming `X-Request-ID` only when it is safe to log:**
  at most 128 letters, digits and `-_.:`. Any other value is replaced with a
  new random ID.

### Fixed

- **`StatsLogger` can be stopped.** It returns a function that ends its
  goroutine, which used to run for the life of the process with a ticker that
  was never stopped; an interval of zero or less means one minute instead of a
  panic.
- **Every `RateLimit` keeps its own counters.** All of them shared one table
  keyed by client address, so a strict limit on `/login` was spent by traffic
  under a looser limit elsewhere. IPv6 clients are now counted per `/64`, a
  `429` carries `Retry-After`, a window of zero or less means one minute instead
  of a panic, and the limiter no longer starts a goroutine that runs forever.
  Checking a request no longer allocates (3 allocations before).
- `Cache` no longer starts a goroutine that runs forever.
- `BodyLimit` documents that it runs after the body was read; the server-wide
  `MaxRequestBodySize` is what keeps a large body out of memory.
- The README middleware example called `RateLimit` and `Cache` with arguments
  they do not take.

## [0.9.1] - 2026-12-08

### Security

- **gorilla/websocket moved past the fix for GO-2026-6278.** v1.5.3 masked
  client frames with a key from a weak random generator; goichi pulls it in
  through the MQTT client (paho.mqtt.golang). No tagged gorilla/websocket
  release has the fix yet, so goichi now requires the current main pseudo-version,
  which every module using goichi picks up.
- **Build with Go 1.27.4 or 1.26.11 or later.** Older releases have
  GO-2026-6859 (CVE-2026-97054), a race in `net/http`'s `MaxBytesReader` that
  can crash an HTTP/1 server built on `net/http`. A library cannot pick the
  standard library you build with, so update your toolchain.

## [0.9.0] - 2026-12-08

### Added

- **Server-sent events: `Context.SSE`.** The handler passes a function that
  writes events through an `SSEStream` (`Send`, `SendJSON`, `Done`); it runs on
  its own goroutine after the handler returns, and each event is flushed to the
  client as it is sent. Multi-line `Data` is split into one `data:` field per
  line, so text from users cannot start a new field or event; an `Event` or `ID`
  holding a line break or NUL is refused. A comment line every 15 seconds keeps
  proxies from closing the connection and notices a client that has gone; then
  `Send` fails and `Done` closes. A panic in the stream function is recovered
  and logged instead of stopping the server, which it would otherwise do, as it
  runs outside the handler's `Recover`.

### Changed

- **`Static` serves through `SendFile`.** A directory is served by its
  `index.html`, including the prefix itself (`/assets/`), which previously gave
  `404`; a directory requested without the trailing slash is redirected with a
  relative `Location` (`/assets/docs/`), where it was an absolute URL built from
  the client's `Host` header. A directory without an `index.html` now gets the
  same JSON `404` as a missing file instead of `403`, so a client cannot tell
  which directories exist, and errors are JSON like every other goichi
  response. `Static` gains `Range` and `If-Modified-Since` handling from
  `SendFile`. A route the application registered for the prefix itself is left
  alone.

### Fixed

- `Compress` no longer reads a streamed response body to compress it, which
  held a streaming response until it ended; streamed responses are passed
  through uncompressed.

## [0.8.0] - 2026-12-07

### Added

- **Redirects that cannot be turned into open redirects: `Context.Redirect`
  and `Context.RedirectExternal`.** `Redirect(location)` accepts only a path on
  this site, starting with a single `/`; absolute URLs, `javascript:` and other
  schemes, and the forms browsers read as another host (`//evil.com`,
  `/\evil.com`, also percent-encoded as `/%2f%2fevil.com` or `/%5cevil.com`)
  return an error and set nothing, as do control characters, so a `?next=`
  value cannot send users elsewhere or add headers. `RedirectExternal(url,
  allowedHosts)` sends users to another site only when its host is listed,
  compared exactly (no subdomains); a URL with user information
  (`https://good.com@evil.com`), a backslash, `%` or non-ASCII in the host, or a
  space or control character anywhere is refused. The status is 302 unless
  301, 303, 307 or 308 is given; the body is emptied.

- **Files: `Context.SendFile`, `Context.Download`, `Context.SendFS` and
  `Context.DownloadFS`.** `SendFile(root, name)` opens `name` through
  `os.Root`, so `..`, absolute paths and symbolic links leading out of `root`
  cannot reach outside it; names the operating system treats specially (`CON`
  on Windows, alternate data streams) are refused too. A refused, missing,
  directory or non-regular name gets the same `404`, so a client cannot probe
  which files exist. `Download` adds `Content-Disposition: attachment` with an
  ASCII and an RFC 5987 UTF-8 filename (Thai names keep their characters); only
  the last element of the given filename is kept and control characters are
  dropped. Both answer `If-Modified-Since` with `304`, a single `Range` (with
  `If-Range`) with `206` or `416`, and `HEAD`. `SendFS` and `DownloadFS` serve
  from an `fs.FS` such as `embed.FS`.

- **`App.Test` sends a request to the app without opening a port.** It takes a
  `*http.Request` and returns the `*http.Response`, served by the app's own
  server over an in-memory connection, so the request passes through the same
  middleware, timeouts and router as one from the network. The body is read in
  full before `Test` returns. An optional timeout bounds the exchange (5 seconds
  by default; zero or less waits indefinitely). Protocol servers are not started
  and TLS is not used.
- **Cookies: `Context.Cookie`, `Context.SetCookie` and `Context.ClearCookie`.**
  `SetCookie` takes a `Cookie` whose zero values are the safe ones: the cookie
  is `HttpOnly` (unless `ScriptReadable`), `SameSite=Lax`, `Path=/`, and
  `Secure` whenever the request arrived over HTTPS. `SameSite=None` and
  `Partitioned` always add `Secure`, as do the `__Secure-` and `__Host-` name
  prefixes; a `__Host-` cookie with a `Domain` or a `Path` other than `/` is
  refused, as browsers would drop it. A name that is not a token, a value holding
  a character a cookie cannot carry (space, quote, comma, semicolon, backslash,
  control characters), a `;` or control character in `Path` or `Domain`, or an
  unknown `SameSite` returns an error and sets nothing, so a value taken from a
  request cannot add cookie attributes. So does a cookie over 4096 bytes, which
  browsers drop silently.
- `Context.IsHTTPS` and `core.IsHTTPS` report whether a request arrived over
  HTTPS: on TLS, or behind a proxy that set `X-Forwarded-Proto: https`.
  `SecurityHeaders` uses the same check for `Strict-Transport-Security`. The
  header can be sent by the client, so the check is fit only for adding
  protection, never for allowing anything, unless a proxy in front of the app
  sets the header itself.

### Fixed

- `Listen` and `ListenGraceful` finalise the route table once, even when called
  after `Test` or after each other, instead of registering the favicon and docs
  routes again.

## [0.7.0] - 2026-12-07

### Changed

- **Breaking: `SecurityHeaders` sends only the headers a browser acts on.**
  `X-Content-Type-Options`, `X-Frame-Options` and `Referrer-Policy` still go on
  every response. `Strict-Transport-Security` is now sent only over HTTPS — on a
  TLS connection, or when a proxy that terminated TLS sets
  `X-Forwarded-Proto: https` — because browsers ignore it over plain HTTP.
  `Content-Security-Policy` is now sent only on `text/html` responses, and not
  when the handler set its own; a JSON or plain-text body is not something a
  browser applies a CSP to. `X-Xss-Protection: 0` is no longer sent: it
  switched off a filter that current browsers no longer have. A JSON response
  over plain HTTP now carries three security headers instead of six, and its
  response header is 401 → 174 bytes on a small JSON body. Routing a request
  in process is 10–15% faster on goichi-bench; HTTP throughput on loopback did
  not change measurably.

### Added

- **`Config.JSON` replaces go-json.** Set `Marshal` and/or `Unmarshal` to use
  another JSON library in `Context.JSON` and `Context.Bind` for routes served by
  the router; a function left nil keeps `github.com/goccy/go-json`. goichi adds
  no dependency for this: bring the library you want.

## [0.6.2] - 2026-12-07

### Changed

- **Dependencies updated.** `github.com/valyala/fasthttp` moves from v1.80.0 to
  v1.81.0 and `github.com/golang-jwt/jwt/v5` from v5.3.1 to v5.4.0. No API
  changes in goichi; the router, static files, the HTTP proxy, server timeouts
  and JWT verification behave as in 0.6.1.

## [0.6.1] - 2026-12-07

### Changed

- **Server timeouts no longer cost time on every request.** `ReadTimeout`,
  `WriteTimeout` and `IdleTimeout` used to be handed to fasthttp, which arms a
  socket deadline (a runtime timer) around every read and write. They are now
  enforced by a wrapper around the listener: one goroutine per listener checks
  the open connections every tenth of the shortest timeout (between 10ms and
  500ms), so a timeout fires within that interval of its nominal time. The read
  timeout counts from the first byte of a request (from accept for the first
  request), the idle timeout from the end of the previous response, and the
  write timeout limits each write to the connection rather than the whole
  response, so pipelined responses each get the full timeout. On the
  goichi-bench HTTP scenarios this cuts server CPU per request by 8-12%
  (about 1.5 µs), to within 2% of goichi with no timeouts at all. A
  connection whose deadline is set by code, for example after a hijack, leaves
  the check and keeps its own deadlines.

## [0.6.0] - 2026-11-26

### Changed

- **Breaking: `Context.Params` is now a `[]core.Param` instead of a
  `map[string]string`.** Each `core.Param` holds a `Key` and a `Value`. Read
  parameters with `c.Param("id")`, which works as before; only code that read
  or wrote the `Params` map directly needs changing. When a route uses the same
  parameter name twice, `Param` still returns the last value.

- **Routing a request allocates less.** The router now reuses each request's
  `Context` and keeps its parameters in a fixed buffer inside it, instead of
  allocating a `Context` and a parameter map per request. A route with up to
  eight parameters now costs one allocation to match (the path), down from
  three or more. As documented, a `Context` must not be kept after the handler
  returns; it is reused by a later request. `middleware.Timeout` copies the
  parameters it hands to the handler, so a handler still running after its
  timeout keeps its own values.

### Fixed

- **`middleware.Timeout` no longer reads the live request from its detached
  goroutine.** It took the client address from the shared `RequestCtx` inside
  the goroutine, which fasthttp may already have handed to another request once
  the timeout fired. The address is now read before the goroutine starts.

## [0.5.1] - 2026-11-26

### Changed

- **The default security headers cost less per request.** `SecurityHeaders`,
  which every app installs by default, set its six headers with `Header.Set`,
  which normalises and validates each key again on every request. The keys and
  values are now prepared once and set with `SetCanonical`. The response bytes
  are unchanged, and a handler can still override any of these headers.

## [0.5.0] - 2026-11-26

### Changed

- Updated `fasthttp` to v1.80.0, `goccy/go-json` to v0.12.0, `grpc` to v1.85.0,
  `gqlgen` to v0.17.98, `golang.org/x/sys` to v0.50.0 and `paho.mqtt.golang` to
  v1.5.2, along with their indirect dependencies. `go-json` moved two minor
  versions and now supports the `omitzero` struct tag option, so check your JSON
  output if your types use it. The minimum Go version stays 1.26.

- CI now builds and vets on Go 1.27 as well as 1.26.

## [0.4.0] - 2026-09-08

### Changed

- **Goichi now requires Go 1.26.** The minimum was 1.25. `gqlgen`, `golang.org/x/sys`
  and `golang.org/x/sync` all moved to a 1.26 language version, and holding them
  back to keep 1.25 working would have pinned the framework to older versions of
  its own dependencies. Update your toolchain before upgrading; nothing else in
  this release changes behaviour.

- Updated `gqlgen` to v0.17.95, `golang.org/x/sys` to v0.48.0 and
  `golang.org/x/sync` to v0.23.0.

## [0.3.0] - 2026-09-08

### Added

- **Load balancing and health checks for the HTTP reverse proxy.** `proxy.Config`
  takes a pool of `Targets` (with per-target `Weight`) instead of only a single
  `Target`, selected by `RoundRobin`, `Random`, `LeastConn` or `IPHash`. Enabling
  `HealthCheck` probes each target in the background and takes a failing one out
  of rotation after `FailThreshold` consecutive failures, restoring it after
  `SuccessThreshold` successes. `MaxRetries` retries a transport failure against
  a different target. `proxy.Balance` is a shorthand for the common pool case.

- **WebSocket and Upgrade passthrough.** With `WebSocket: true` the proxy replays
  the handshake upstream, relays the real response — including a rejection — and
  then pipes raw bytes both ways for the life of the connection.

- **`proxy.NewTCPProxy`: a layer-4 reverse proxy.** It fronts any byte-stream
  service (Postgres, MySQL, Redis, SMTP) and implements `ProtocolHandler`, so it
  starts, stops and reports alongside the HTTP, gRPC and MQTT servers, sharing
  their load balancing and health checking. It supports connection limits, an
  idle timeout, TLS on either side, and `SetListener` for running behind cmux.

  The `OnConnect`, `OnClientData`, `OnUpstreamData` and `OnClose` hooks expose
  the raw stream, so a caller can reject a connection before an upstream is
  dialled, inspect or rewrite the bytes in flight, and account for what each
  connection moved — without the framework parsing any particular wire protocol.

- `proxy.NewProxy` returns the proxy itself, for callers that want to drive
  `Do` from their own handler or report target health.

### Fixed

- **The reverse proxy no longer forwards hop-by-hop headers.** It mutated the
  inbound request in place and sent it upstream verbatim, so `Connection`,
  `Upgrade`, `Transfer-Encoding` and any header named by `Connection` leaked to
  the upstream, and the mutated request was still what later middleware and the
  error handler saw. The request is now copied and stripped per RFC 9110, in
  both directions.

- **`X-Forwarded-For` is appended to rather than overwritten,** so the client
  chain through several proxies survives instead of collapsing to the last hop.

- **`X-Forwarded-Proto` reports the real scheme.** It was hardcoded to `http`,
  so a TLS-terminating deployment told every upstream that the client had
  connected in cleartext — enough to break redirect and cookie decisions.

## [0.2.0] - 2026-08-13

### Changed

- **The router no longer copies the parameter map while matching.** Every
  request allocated a map up front, and each candidate branch allocated another
  copy so a failed branch could not leak bindings. Matching now appends to a
  stack-allocated buffer and rewinds it when a branch fails, and the map is
  built once, at the end, only for routes that actually take parameters. Routes
  without parameters no longer allocate a map at all. Measured through
  `HandleRequest` against a five-route table on one machine — relative, not
  absolute, numbers:

  | request | before | after |
  |---|---|---|
  | `/api/v1/health/status` (static) | 707 ns, 248 B, 6 allocs | 590 ns, 56 B, 2 allocs |
  | `/api/v1/users/42` | 897 ns, 672 B, 10 allocs | 731 ns, 384 B, 4 allocs |
  | three parameters | 1707 ns, 2048 B, 18 allocs | 820 ns, 416 B, 4 allocs |
  | wildcard | 930 ns, 592 B, 8 allocs | 803 ns, 400 B, 4 allocs |
  | no match (404) | 1550 ns, 1090 B, 18 allocs | 1082 ns, 513 B, 6 allocs |

  Matching behaviour is unchanged: static still beats a parameter, which still
  beats a catch-all, and a parameter bound on a branch that later fails is not
  visible to the handler that eventually matches.

### Fixed

- **`Multiprocess` combined with `EnablePortMultiplexing` is now rejected at
  startup.** It previously logged a warning and started anyway, with a message
  that described the wrong failure. Each child runs its own cmux and its own
  protocol servers, so MQTT subscriptions and protocol sessions are split across
  processes and clients silently miss each other's traffic.
- **`Multiprocess` now fails with a clear error on platforms without
  `SO_REUSEPORT`.** On Windows every child bound the same port, all but one
  failed, the failures were discarded unread, and the master then blocked
  forever supervising nothing.
- **Child processes that fail to start are reported.** `exec.Start` errors were
  dropped, so a master could supervise zero working children and still look
  healthy.
- **The master process exits on SIGINT/SIGTERM** instead of parking in a bare
  `select {}`.
- **The child reaper no longer spins on the CPU.** Any `Wait4` error other than
  `EINTR` restarted the loop immediately; it now stops when there is nothing
  left to reap.

## [0.1.0] - 2026-08-12

First public release. Everything below is relative to the private pre-release
code, so no upgrade path is documented — there was no published version to
upgrade from.

### Fixed

- **A panic in any handler no longer terminates the process.** fasthttp does not
  recover panics, so a single `panic` in one request killed the connection and
  then the entire server. `Recover` is now installed by default in `New`, and a
  second guard wraps the fasthttp handler itself. A panic returns `500` and the
  server keeps serving.
- **`middleware.JWT` no longer panics on a malformed `TokenLookup`.** A value
  without a `source:key` separator (for example `"Authorization"`) caused an
  index-out-of-range panic. It now falls back to `header:Authorization`. Token
  extraction is shared with `ExtractToken`, so the `cookie:` source works in the
  middleware too.
- **`EncodeJWT` and `ValidateJWT` now round-trip.** `ValidateJWT` requires an
  `exp` claim, but `EncodeJWT` never set one, so a token minted by the framework
  was rejected by the framework. `EncodeJWT` now adds `exp` (and `iat`) when the
  claims do not carry them.
- **CORS preflight works.** An `OPTIONS` request to a path with no `OPTIONS`
  route returned `404` and never reached the CORS middleware. The router now
  answers `OPTIONS` itself, through the global middleware chain.
- **Wrong method returns `405`, not `404`**, together with an `Allow` header.
- **`HEAD` is served from the matching `GET` route** with the body stripped.
- **Enabling `Config.JWT.Secret` no longer locks the built-in endpoints.** The
  generated docs, `openapi.json`, `/favicon.ico` and the health endpoint were all
  returning `401`, with no way to opt out. They are exempt now, and
  `Route.NoAuth()` exempts any other route.
- **`Use` after a route was declared now applies to that route.** Middleware used
  to be baked into the handler at registration time, so later `Use` calls were
  silently ignored. The route table is compiled once, before the first request.
- **Global middleware no longer runs twice on the main HTTP path.** The protocol
  middleware chain was applied to the router's own server as well as to protocol
  servers, so `UseAll(Logger())` logged every request twice and
  `UseAll(RateLimit(n))` counted each request twice.
- **Nested groups no longer overwrite each other's middleware.** Sibling groups
  created from the same parent could share a slice backing array, so one group
  silently received another's middleware — including auth.
- **`Routing.StrictSlash` and `Routing.CaseSensitive` are implemented.** They were
  stored and never read. Case-insensitive matching folds ASCII case on literal
  segments only; parameter values keep their original casing.
- **`MQTTBroker.Subscribe` works.** It was an empty stub that silently discarded
  the handler. It now registers an inline subscription, supports the `+` and `#`
  wildcards, and is paired with `Unsubscribe`.
- **A duplicate catch-all route no longer silently discards the new handler.**
- **`Listen("")` and `ListenGraceful("")` no longer panic** while formatting the
  startup banner.
- **The JWT error handler no longer builds JSON by string concatenation**, which
  could corrupt the response body.
- **Startup no longer logs one line per route.** `[Docs] Inspecting route: …` was
  unconditional debug output.
- **`validate:"min="` / `"max="` now apply to slices, arrays and maps** as a
  length check, instead of being ignored.

### Added

- `App.ValidateConfig` runs automatically from `Listen` and `ListenGraceful`, so
  misconfiguration fails before the listener is bound.
- `Router.Build` compiles the route table explicitly, for callers that want
  registration errors surfaced at startup.
- `middleware.EncodeJWTWithTTL` and `middleware.DefaultTokenTTL`.
- `MQTTBroker.Unsubscribe`.
- Package documentation, plus doc comments across the exported API, so
  pkg.go.dev renders a usable reference.
- `CONTRIBUTING.md`, `SECURITY.md`, `CODE_OF_CONDUCT.md`, this changelog, GitHub
  Actions CI, Dependabot and issue templates.

### Changed

- **Module path is now `github.com/goichi-dev/goichi`.** The previous path,
  `github.com/goichi/goichi`, could never resolve: `github.com/goichi` is an
  unrelated GitHub account, so `go get` on that path was impossible.
- **Minimum Go version lowered from 1.26.4 to 1.25.0**, the floor the
  dependencies allow.
- **`MQTTBroker.Subscribe` signature changed** to
  `Subscribe(topic string, handler func(topic string, payload []byte)) error`.
  The `qos` parameter was removed because inline broker subscriptions do not
  negotiate QoS, and the method now reports failures instead of returning
  nothing.
- **404 and 405 response bodies** are `{"error":"not found"}` and
  `{"error":"method not allowed"}`.
- Status-code constants and their comments are in English.

### Removed

- **The `cmd/goichi` scaffolding CLI.** It generated a broken `.air.toml` (its
  build command targeted a library root), scaffolded a gqlgen setup the framework
  does not require, ignored every I/O error, and — most importantly — forced
  `spf13/cobra` and `spf13/pflag` into the dependency graph of every application
  that imported the library. Runnable code belongs in
  [goichi-examples](https://github.com/goichi-dev/goichi-examples).
- **Dead configuration fields on `MCPConfig`:** `Path`, `SessionPath`,
  `AllowClientSSE` and `VersionRequired` were advertised but never read. MCP
  speaks JSON-RPC over raw TCP and is never mounted on the HTTP router, so there
  is no path to configure.

[Unreleased]: https://github.com/goichi-dev/goichi/compare/v0.25.0...HEAD
[0.25.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.25.0
[0.24.3]: https://github.com/goichi-dev/goichi/releases/tag/v0.24.3
[0.24.2]: https://github.com/goichi-dev/goichi/releases/tag/v0.24.2
[0.24.1]: https://github.com/goichi-dev/goichi/releases/tag/v0.24.1
[0.24.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.24.0
[0.23.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.23.0
[0.22.3]: https://github.com/goichi-dev/goichi/releases/tag/v0.22.3
[0.22.2]: https://github.com/goichi-dev/goichi/releases/tag/v0.22.2
[0.22.1]: https://github.com/goichi-dev/goichi/releases/tag/v0.22.1
[0.22.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.22.0
[0.21.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.21.0
[0.20.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.20.0
[0.19.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.19.0
[0.18.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.18.0
[0.17.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.17.0
[0.16.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.16.0
[0.15.1]: https://github.com/goichi-dev/goichi/releases/tag/v0.15.1
[0.15.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.15.0
[0.14.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.14.0
[0.13.1]: https://github.com/goichi-dev/goichi/releases/tag/v0.13.1
[0.13.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.13.0
[0.12.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.12.0
[0.11.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.11.0
[0.10.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.10.0
[0.9.1]: https://github.com/goichi-dev/goichi/releases/tag/v0.9.1
[0.9.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.9.0
[0.8.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.8.0
[0.7.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.7.0
[0.6.2]: https://github.com/goichi-dev/goichi/releases/tag/v0.6.2
[0.6.1]: https://github.com/goichi-dev/goichi/releases/tag/v0.6.1
[0.6.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.6.0
[0.5.1]: https://github.com/goichi-dev/goichi/releases/tag/v0.5.1
[0.5.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.5.0
[0.4.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.4.0
[0.3.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.3.0
[0.2.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.2.0
[0.1.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.1.0
