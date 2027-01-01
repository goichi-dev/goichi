# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project follows
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

While the version is `v0.x`, breaking changes may land in any minor release.

## [Unreleased]

OpenTelemetry tracing ships as its own module, `github.com/goichi-dev/goichi/otel`,
with its own versions (`otel/vX.Y.Z`) and changelog: [otel/CHANGELOG.md](otel/CHANGELOG.md).

## [0.35.0] - 2027-01-01

### Added

- `DocsConfig.SwaggerPath`: a page that shows the same document with Swagger UI, beside the one with Scalar, or in its place with
  `DisableScalar`. `SwaggerUIURL` loads it from a copy of your own instead of the CDN.

### Changed

- The docs with `Auto` name `multipart/form-data` first for a body with a file, and alone when the file is required. They named JSON
  first, which cannot carry one.

### Fixed

- The docs no longer take a path the app has already. A route of yours at `/docs` or `/docs/openapi.json` was replaced without a word,
  and of two docs pages with one path the first was lost. Such an app does not start now: give the docs another `Path`.

## [0.34.0] - 2027-01-01

### Added

- `Route.ResponseContentType`: the type of what a typed handler returns as `[]byte` or `string`, such as `image/jpeg`, in the
  answer and in the docs with `Auto`.
- `Route.NoAuthDoc`: the docs show a route without a lock in an app that checks its callers with middleware of its own and sets
  `DocsConfig.Security`. `NoAuth` refuses to start there, as there is no JWT auth to opt out of.
- `Route.ResponseAt` takes several types, for a status whose body is one of them.

### Changed

- A typed handler that returns `[]byte` keeps the `Content-Type` it has set itself. It was replaced by `application/octet-stream`
  without a word. One that middleware set ahead of the handler is still replaced, and a `string` stays `text/plain` unless its route
  has a `ResponseContentType`, so that text never turns into HTML by accident.
- The docs with `Auto` leave out the default status of a typed handler that returns a `Reply` once `ResponseAt` names a status from
  200 to 299. A `POST` that answers `200` showed `201` too. Name the default with `ResponseAt` as well if the handler also uses it.

## [0.33.0] - 2026-12-31

### Added

- `DocsConfig.DescribeFields`: where the docs with `Auto` find the description of a field that has no `doc` tag, such as the comments
  of the code or of its column (`orm.ColumnComments` of goichi-orm). See [Descriptions of fields](README.md#descriptions-of-fields).
- The command `cmd/fieldcomments` writes the comments beside struct fields into a Go file for `DescribeFields`; `-check` is for CI.
- The tag `example`, for the docs with `Auto`. An example the field cannot hold, or its `validate` rules refuse, is an error at startup.
  If your structs have such tags for swag: an example of a list is JSON here, `example:"[\"a\",\"b\"]"`, not `a,b`.
- `App.MissingDocs` lists the fields, parameters and routes the docs with `Auto` say nothing about, for a test.

## [0.32.0] - 2026-12-31

### Security

- `middleware.CORS` asked `AllowOriginFunc` about any text in `Origin`, and sent it back when the function allowed it. A check
  by pattern or by suffix can be led past with characters some browsers keep in a host name, such as
  `https://app.example.com'.evil.example`. The function is only asked about a scheme, a host of letters, digits, `-`, `.` and `_`
  or an IP address, and a port.

### Added

- `Group.NotFound`: a group answers the paths and methods below it that no route takes, behind its own middleware. A client
  without a token could tell by a `404` which paths do not exist.
- `HEAD` and `OPTIONS` on `App`, `Group` and `Router`, for a route of their own; `ANY` was the only way.
- `ServerConfig.RequestError`: the body for a request that could not be read, `400`, `408`, `413` or `431`, in the form the rest of an API
  has.
- `JSONCodec.RequireContentType`: `Bind` refuses a body that does not say it is JSON or a form. By default it is still
  tried as JSON.

### Changed

- `middleware.CORS` answers an `OPTIONS` request only when it is a preflight, with `Origin` and `Access-Control-Request-Method`. Any
  other goes on to the route, or gets the `204` with an `Allow` header the router sends without CORS.
- `middleware.RequestLog` costs a request less: with bodies kept, 5 allocations where it took 30 for a small JSON body in
  the request and in the answer. What it keeps and masks is the same.

### Fixed

- `ServerConfig.Multiprocess` started one process for every CPU of the machine, also in a container that may use a few of them:
  80 processes on 6 CPUs. Without `NumChildren` it follows `GOMAXPROCS` now, which knows the limit of the container.

## [0.31.1] - 2026-12-30

### Fixed

- v0.31.0 did not build with `GOEXPERIMENT=nojsonv2`, which [docs/workers.md](docs/workers.md) names to make a Worker smaller.

## [0.31.0] - 2026-12-30

### Added

- `middleware.NewRequestLog`: a record of every request, with the bodies when asked, handed in batches to a
  `RequestLogWriter`. Requests never wait for it, the values of secret names are masked, and the queue is bounded by its size:
  what does not fit while the writer is away is dropped and counted.
- `middleware/mongolog` v0.1.0, a module of its own: writes that log to MongoDB 4.4 or later, once each also when a batch is sent again
  after a failover, and has old records deleted (`KeepFor`).
- README: [MongoDB](README.md#mongodb), with the official driver in handlers.
- `pubsub/redisbroker` v0.2.0: with `redis.NewFailoverClient` the broker follows Redis Sentinel. It subscribes at the new
  master within about two seconds, also when the old one stays up, and no longer waits up to 30 seconds after a failover.
- README: [Redis Sentinel](README.md#redis-sentinel), with the timeouts go-redis needs to leave a Sentinel that went
  silent. The Redis modules need Redis 7.0 or later.

### Security

- `proxy` and `httpclient`: bytes a server sent a moment after the end of its answer were taken for the answer to the next
  request on that connection, which may be of another client. Each connection is looked at before it is used again now,
  over TLS too, and one with such bytes is closed. On Linux, macOS and BSD this also finds one the server has closed, which
  took a second of idleness before, so fewer requests fail that cannot be sent twice.
- **fasthttp v1.85.0.** Its security fixes reach goichi:
  - A form of 4 MB made of short fields left some 140 MB with the server after its request. It is given back now.
  - Trailers that arrive a few bytes at a time took quadratic CPU time.
  - What a `net/http` handler leaves running after it returned cannot read the next request.

### Fixed

- `middleware/redisidempotency` v0.1.1: when the answer of Redis to a new key was lost and the client asked again, the
  request that held the key was told that it was busy, and its client got `409` until `LockTimeout` was over.

## [0.30.2] - 2026-12-29

### Security

All of these concern Workers only, and need the new `worker.mjs` in your build.

- A request took a program, some 10 MB of the 128 MB a Worker has, before its body was there: a dozen clients that send
  slowly filled the Worker. It takes one when the body has arrived now, and a body has 60 seconds to do so (`408`). A
  body that broke off also cost the next request a new program.
- A JWT nested some 7,000 deep ended the program before its signature was checked. It is refused with `401`.
- `workers.Hub` took names of rooms and tags that are not UTF-8, which JavaScript turns into one and the same name. They
  are an error now.
- A header the runtime refuses, such as one with a NUL a client sent, ended the program. The request is answered 500 alone.
- A client that sent nothing yet made the Worker take 256 KB for its body; it is 16 KB now.

## [0.30.1] - 2026-12-29

### Changed

- A Worker reads the body of a request, and the answer of a server it calls, in large pieces: 1 MB takes 3 ms of CPU, and
  an upload of 1 MB into R2 took 13 ms before. Copy the new `worker.mjs` into your build of a Worker.

## [0.30.0] - 2026-12-29

### Added

- Package `webpush` sends Web Push notifications to browsers, from a server and from a Cloudflare Worker.
- `workers.NewHub` keeps WebSockets open in a Durable Object that sleeps between messages, and sends to all of them or to
  those with a tag.
- `workers.NewQueue` sends messages to a queue of Cloudflare, and `workers.Config.Queue` works through them, each delivered
  again on its own when it fails.
- `workers.NewBucket` stores, reads, deletes and sends files in a bucket of Cloudflare R2.

Copy the new `worker.mjs` into your build of a Worker.

### Fixed

- In a Worker an answer with a `Content-Encoding`, such as one of `middleware.Compress`, was packed a second time by the
  runtime.

## [0.29.0] - 2026-12-28

### Added

- `Route.ResponseAt` documents the answer of one more status, and `Route.Description` a longer text, both in the API
  reference that is generated.
- `App.Serve` serves on a listener that is open already, such as a Unix socket. `"unix"` in `TrustedProxies` believes the
  proxy that connects to that socket.
- `middleware.HTTPSRedirect` sends requests over plain HTTP to the same address over HTTPS.
- `RateLimitConfig.Burst` refills the budget of a client evenly instead of all at once, and `MaxKeys` sets how many clients
  are remembered.
- `Compress` takes a `CompressConfig` with `MinSize` and `Level`. Code that hands `middleware.Compress` itself to a
  `func() goichi.Middleware` needs `func() goichi.Middleware { return middleware.Compress() }` now.

Package `workers`, all in [docs/workers.md](docs/workers.md):

- `WaitUntil` runs work after the answer, and `Config.Scheduled` runs for cron triggers. Copy the new `worker.mjs`
  into your build.
- `RateLimiter` counts with a `ratelimits` binding, and `Assets` answers with a file of the static assets binding.
- `Client` calls other servers with the rules of `httpclient`, which does not work in a Worker.
- `PBKDF2` and `VerifyPBKDF2` hash passwords in the runtime.

### Changed

- `Bind` refuses `NaN` and infinity in a form field, query parameter or header with `400`, as JSON has neither.

### Fixed

- The rules `min` and `max` compare a `float32` by its digits: `max=0.1` refused `0.1`.
- `RateLimit` with a `Window` of about 292 years, such as `math.MaxInt64` for "never", limited nothing.
- A route of the app's own for `GET /favicon.ico` is used; goichi's icon took its place. Behind
  `Config.JWT` it needs `NoAuth`, as browsers ask for it without a token.
- A control character or an emoji of some kinds in a tag, title, description, name or example made the generated API reference invalid
  JSON, and so did an infinite number in an example. A `ResponseModel` that holds itself ended the program.

## [0.28.1] - 2026-12-28

### Changed

- A Worker keeps the finished programs of requests that overlapped for the next ones as long as they hold 64 MB
  together, about eight programs, where it kept two. Cloudflare spreads a burst over several instances of a Worker, so much of it
  still pays for the start of a program.
- The `email` rule no longer uses `regexp`, which makes a Worker 120 KB smaller gzipped. It accepts the same addresses.
- `Bind` and `Validate` stop after 100 failed checks and end the list with `and more`.

### Security

Both affect versions 0.11.0 to 0.28.0. Update; there is nothing to change in an app.

- `NaN` in a form field, query parameter or header passed the rules `min` and `max` of a float field, so
  `?price=NaN` got by `min=1,max=100`. It fails them now, as it did the other rules. JSON cannot hold a `NaN`.
- A long list of bad items was answered with one message for each: a body of 4 MB made an answer of 38 MB.

## [0.28.0] - 2026-12-27

### Added

- Package `workers` serves a `Router` as a Cloudflare Worker, compiled to WebAssembly: see
  [docs/workers.md](docs/workers.md). Starting a program takes more CPU than the 10 ms of the free
  plan; one that is done answers the next request.
- `ServerConfig.DisableSecurityHeaders` leaves out the `SecurityHeaders` middleware `New` installs, for an app
  whose proxy adds these headers or whose answers no browser reads. They stay on by default.

### Changed

- The pattern of the `email` rule is compiled when the first address is checked, not when the program starts.

## [0.27.2] - 2026-12-26

### Security

- Affects every version up to v0.27.1. An address with a password or a token in it no longer gets into the log or a panic: the `JWKSURL` of `JWT` when the key set
  cannot be read (its user name, password and query), a URL that `Redirect` or `RedirectExternal` refuses (the same, and the
  fragment), and the target of a `TCPProxy` that is a connection string. If one of these held a password or a token, look for it in
  old logs and change it.

### Changed

- `TCPProxy.Start` returns an error for a target that is not `host:port`. It started, and every connection failed.

## [0.27.1] - 2026-12-26

### Changed

- A handler behind `Timeout` that answers with `c.JSON` takes less CPU: its goroutine gets the stack it needs before the answer
  is written, instead of growing it in the middle.

### Fixed

- `Stop` closes the listener the server runs on, also when `SetListener` was called since `Start`. Raw MCP and `TCPProxy`
  left their port open and went on taking connections; with `SetListener(nil)` GraphQL, Connect and WebSocket panicked.
- A WebSocket connection that is being closed gets no further messages. Each one gave a client that does not read another
  `WriteTimeout`.

## [0.27.0] - 2026-12-26

### Security

This affects versions up to 0.26.0.

- **A client of raw MCP (`MCPServer`) that sends requests and never reads the answers kept its connection for good**, also
  without a token, and what waited to be sent with it. `MCPConfig.Timeout` limits that now, as it does silence.

### Added

- `middleware.AllowedHosts` answers only requests sent to the app's own names, against DNS
  rebinding and made-up `Host` headers. Use it for an app on a private network or a developer's
  machine, and for one that builds links from the `Host` header.
- `proxy.Config.Stream` sends large and slow answers on while they arrive, and `StreamTimeout` ends one whose
  upstream has fallen silent.
- `App.Stop` stops the app from code with the time a signal gives. `App.Shutdown` remains for a limit of your own.

### Changed

- **Breaking: a handler is written `func(c goichi.Context) error`, without the star.** `goichi.Context` is the pointer
  itself now, so nothing else changes: the same methods and fields, the same speed. The compiler names every place that
  still has the star, and this command rewrites them all:

  ```
  gofmt -r '*goichi.Context -> goichi.Context' -w .
  ```

  Code that builds a context by hand uses the struct, `core.Context`: `&core.Context{RequestCtx: ctx}`, and
  `var c core.Context`, since `var c goichi.Context` is nil now. `func(c *core.Context) error` stays as it is.
- `Idempotency`, `Timeout` and `session` allocate less per request: 26 to 9, 41 to 28 and 13 to 11 times in our
  benchmark. Apart from the fixes below, what they do and what they store is unchanged.
- `proxy` sends an event stream on as it arrives, so `ModifyResponse` sees only its headers (`res.Body()` would wait for
  the end of it) and `MaxResponseBodySize` does not apply to it.

### Fixed

- Server-sent events pass through `proxy`. It waited for the end of the answer, so a stream that stayed open got a `504`.
- A client that is still sending when its request is refused with `413` or `431` gets that answer, and not a connection
  reset. Behind goichi's `proxy` it got a `502`.
- `Listen` and `ListenGraceful` log why they do not serve, such as a port that is taken. A program that did not look at
  the error ended without a word.
- An event stream (`SSE`) behind two or more `Timeout`s, say one for the app and one for the route, is told when the
  server shuts down. It was not, so `Shutdown` waited until its time was up and returned an error.
- `Timeout` answers 503 whenever the handler is not done in time. A query or a request that is given `c.Context()` gives up
  at that very moment, and its error could go out instead, as a 500: in 1 to 39 of 100 timeouts, depending on the driver.
- Behind `WrapHTTP`, a context derived from `r.Context()` ends for the reason the request did: `context deadline exceeded`
  after a `Timeout`. It said `context canceled`, as if the client had left, and so did `context.Cause`.
- `App.Test` returns the answer to a request the server refuses before reading all of it, such as 413 for a body over the
  limit, and not an error. After `100 Continue` or `103 Early Hints` it returns the answer itself.
- GraphQL, MCP over HTTP and WebSocket on a port of their own refuse a request they cannot read as the main port does. A
  client that is still sending a request that is too large gets the 413 or 431, and not a connection reset. The answers
  are JSON, and MCP says 431 for a header that is too large and 408 for a request that is too slow, where it said 400.
- `Stop` of a GraphQL or WebSocket server that was started again right after a `Stop` could return `use of closed network
  connection`. Two calls of `Start` at once started two servers on one port, and `Stop` ended only one of them.
- Two calls of `Start` at once on raw MCP, gRPC or MQTT start it once and return no error. The second said that the port was
  taken, and on a listener of your own it could stop the MQTT broker the first had started.
- A client that connected to raw MCP just before `Stop` could still get answers after it.
- An MCP tool or prompt whose time is up is always answered with `timed out`. A client library given its context gives up at
  that very moment, and its error, with the addresses in it, could go out instead: in 1 to 11 of 100 timeouts with
  go-redis and `httpclient`.
- The context of an MCP tool or prompt called over HTTP ends when the time for a shutdown is over, and when a `Timeout` in
  `UseAll` or `UseProtocol` answers in its place. The tool worked on for nobody, for up to `HTTPConfig.Timeout`.
- A tool called over TCP (`MCPServer`) may finish at shutdown, like any other request: `Stop` waits for it until its
  context ends. It was cancelled at once and its client got no answer.
- Behind a `Timeout` in `UseAll` or `UseProtocol`, requests to GraphQL and MCP over HTTP on ports of their own may finish at
  shutdown. They were answered 503 as soon as it started.
- `Cache` and `Idempotency` wait for their `Store` no longer than `StoreTimeout`, also when it does not keep to its context.
  go-redis does not unless `ContextTimeoutEnabled` is set, so while a Redis hung every request waited 5 seconds. The second
  for which `Cache` leaves a failed `Store` alone starts when it failed, and not when the request came in.
- `Idempotency` frees a key the `Store` held too late, after the request was answered 503. Retries got 409 until
  `LockTimeout` was over, although nothing ran.

## [0.26.0] - 2026-12-24

### Security

These affect versions up to 0.25.0.

- **`Cache` with `KeyAuth` in `UseAll` or `UseProtocol` gave the answer to one key to others**
  on GraphQL and MCP over HTTP on a port of their own, and with `Cache` first to clients without
  a key. For GraphQL sent by `GET` it takes no more than `Cache` as it comes; for `POST`, `Cache`
  has to be set to keep it. Every middleware there had a `Context` of its own, so what one did
  with `SetPrivate`, `Set` and the JWT claims was lost to the next, and a `Scope` or `KeyFunc`
  that reads the user from `c.Get` got nothing. They share it now, as on a route. On an older
  version keep `Cache` off these servers.
- `Idempotency` in `Use`, `UseAll` or `UseProtocol` runs before unified JWT auth. With a
  `TokenLookup` other than the `Authorization` header it told clients apart by address only, so
  another client behind the same address that sent the same key and request got the first one's
  answer, without a token too. It tells them apart by the token now. On an older version set
  `Scope`, or give `Idempotency` to the routes.
- `Idempotency` tells clients apart by the `X-API-Key` header too. Behind `KeyAuth` two keys
  used from one address shared their answers unless `Scope` was set. `KeyAuth` on another
  `Header` still needs `Scope`.
- For both, the default `Scope` names clients who send `Authorization` or `X-API-Key` in a new
  way. **With a `Store` that outlives the upgrade, a retry sent after it runs again** when the
  first try was before it. Where that matters, such as payments, upgrade when no retries are due.
- `Cache` leaves a request with an `X-API-Key` header alone, as it does one with
  `Authorization`. An app that checks the key in middleware of its own had to call `SetPrivate`,
  or its answers were kept for everyone.
- GraphQL and MCP over HTTP answer a request with a token with `Cache-Control: no-store`. With
  `Cache` in `UseProtocol`, or in `UseAll` for one on a port of its own, and a `TokenLookup`
  other than the `Authorization` header or a cookie, the answer to one user was given to others and to
  clients without a token. On an older version keep `Cache` off these servers.
- **`Cache` gave an answer again without its `Content-Disposition` and `Content-Security-Policy`.**
  A file of a user sent as an attachment from a handler's own code, such as `c.Bytes`, opened as a page of the site from the second request on. `SendFile` and `Download`
  were never cached. Both headers are kept now, as are `Content-Language` and `Location`; the
  replays of `Idempotency` keep them too. On an older version leave `Cache` off such routes, or
  set `Cache-Control: no-store` on them.
- **`Cache` behind `session` kept the answer to a visitor's first request** when the
  handler had just started a session: the cookie that would have stopped it is set later. The next
  visitor without a cookie got that answer, such as the cart or the code in it. An answer whose session changed is not kept now. On an older version put `Cache` in front of
  `session`, or call `c.SetPrivate()` where a session starts.

### Fixed

- A file (`SendFile`, `Static`, `Download`) or an event stream (`SSE`) behind `Timeout` was
  answered `200` with an empty body.
- `Idempotency` in front of `Compress` replayed the compressed bytes without `Content-Encoding`,
  which the client could not read.
- `WebSocketServer` and the GraphQL server keep the headers of middleware on an answer that
  refuses a request, such as the 401, 403 and 503 of a WebSocket. The security headers, the
  `X-Request-ID` and the CORS headers were missing from it, and the request ID from its log record.
- The app logs a warning at start for each protocol that runs none of the middleware given to
  `UseAll` or `UseProtocol`: `ConnectServer` on a port of its own, gRPC, MQTT, raw MCP and the
  TCP proxy. The documentation of `UseAll` said "every protocol server", so `KeyAuth` in it left
  a Connect service open to anyone. Protect these with `SetJWTAuth`, a Connect service
  also by putting it on the shared port.
- **A route with the parameter syntax of another router is refused** (behaviour change):
  `/:id?`, `/:id<int>`, `/:id(\d+)` and `/:a-:b` panic when they are registered. The whole
  text was taken as the name, so `c.Param("id")` was empty and the check on the type was not
  made, without a word. The panic says what to write instead: two routes for an optional
  parameter, a check in the handler for a type, one parameter per segment. A name with any of
  `? + * : < > ( ) { }` in it is refused.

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

## Older releases

- [v0.16 to v0.21](docs/changelog/v0.16-v0.21.md)
- [v0.1 to v0.15](docs/changelog/v0.1-v0.15.md)

[Unreleased]: https://github.com/goichi-dev/goichi/compare/v0.35.0...HEAD
[0.35.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.35.0
[0.34.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.34.0
[0.33.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.33.0
[0.32.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.32.0
[0.31.1]: https://github.com/goichi-dev/goichi/releases/tag/v0.31.1
[0.31.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.31.0
[0.30.2]: https://github.com/goichi-dev/goichi/releases/tag/v0.30.2
[0.30.1]: https://github.com/goichi-dev/goichi/releases/tag/v0.30.1
[0.30.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.30.0
[0.29.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.29.0
[0.28.1]: https://github.com/goichi-dev/goichi/releases/tag/v0.28.1
[0.28.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.28.0
[0.27.2]: https://github.com/goichi-dev/goichi/releases/tag/v0.27.2
[0.27.1]: https://github.com/goichi-dev/goichi/releases/tag/v0.27.1
[0.27.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.27.0
[0.26.0]: https://github.com/goichi-dev/goichi/releases/tag/v0.26.0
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
