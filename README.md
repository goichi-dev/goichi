# Goichi

[![Go Reference](https://pkg.go.dev/badge/github.com/goichi-dev/goichi.svg)](https://pkg.go.dev/github.com/goichi-dev/goichi)
[![Go Report Card](https://goreportcard.com/badge/github.com/goichi-dev/goichi)](https://goreportcard.com/report/github.com/goichi-dev/goichi)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Goichi is a high-performance, modular web API framework for Go with multi-protocol
support. A single application can serve REST, WebSocket, GraphQL, gRPC/ConnectRPC,
MQTT and MCP — through one unified middleware and authentication model.

> **Status: v0.x.** The API may still change between minor versions.

## Why "Goichi"

The name comes from Go + Ichigo. Ichigo is a character who is never just one
thing — human, Soul Reaper, Quincy and Hollow all at once, and he fights with
whichever nature the moment calls for.

Goichi is designed the same way. Instead of a framework that is only a REST
router, or only a gRPC server, one Goichi application is all of them at once:
REST, GraphQL, WebSocket, gRPC/ConnectRPC, MQTT and even MCP — sharing one
router, one middleware chain and one authentication model, and answering with
whichever protocol the caller speaks.

## Features

- **One app, many protocols** — REST, WebSocket, GraphQL, gRPC, ConnectRPC, MQTT and MCP, optionally multiplexed onto a single port.
- **Pay for what you use** — each protocol lives in its own package, so a REST-only binary links none of gRPC, GraphQL or MQTT.
- **Unified middleware** — the same middleware chain (auth, logging, rate limiting, recovery, CORS, …) applies across protocols.
- **Unified JWT auth** — configure a signing secret or an identity provider's public key once and every protocol enforces it. Built on `github.com/golang-jwt/jwt/v5`, pinned to the algorithms of the configured key and requiring an expiry.
- **Safe uploads** — random names, type judged from content, size enforced on the bytes read, never written outside the directory.
- **Publish and subscribe** — messages by topic for WebSocket and SSE clients, across every instance of the app through Redis; a slow subscriber is cut off instead of holding up the rest.
- **Automatic HTTPS** — certificates from Let's Encrypt, obtained and renewed by the `autotls` module; only your own names are ever sent to the CA, and a broken setup backs off instead of spending its rate limits.
- **Retries and webhooks** — an `Idempotency-Key` request runs once and its retries get the same answer; webhook signatures checked for Standard Webhooks, GitHub, Stripe, Slack and LINE.
- **Many instances, one app** — rate limits, sessions, cached responses, idempotency keys and pub/sub can live in Redis, so every instance behind a balancer behaves as one, and each documents what it does while Redis is down.
- **A log of every request** — one record per request, in batches and behind the answers, to MongoDB or a writer of your own; passwords and tokens are masked, and its memory is bounded while the database is down.
- **Server-side sessions** — lazy creation, server-made 256-bit IDs that cannot be planted, ID rotation on login, idle and absolute timeouts.
- **Secure by default** — panic recovery and security headers are installed for you, CORS allows no origins until you configure it, and errors never leak internals to clients.
- **Correct HTTP by default** — automatic `OPTIONS` (so CORS preflight works without extra routes), `405` with an `Allow` header, and `HEAD` served from the matching `GET`.
- **Reverse proxy, HTTP and TCP** — forward routes to upstream services, and proxy raw byte streams (Postgres, MySQL, Redis) with load balancing, health checks and stream inspection hooks.
- **Push notifications** — Web Push to browsers without a service in between, encrypted and signed by package `webpush`.
- **Built-in API docs** — generate OpenAPI documentation from your routes.
- **Cloudflare Workers** — the routes of a REST app also run as a Worker, compiled to WebAssembly, with files in R2, queues, cron runs and WebSockets every instance can send to; starting one takes more CPU than the free plan allows, see [docs/workers.md](docs/workers.md). For a new Worker look at [goichi-rs](https://github.com/goichi-dev/goichi-rs) first: in Rust the same kind of app stays within it.

## Install

```bash
go get github.com/goichi-dev/goichi
```

Requires Go 1.27.5 or later.

## Quick Start

```go
package main

import "github.com/goichi-dev/goichi"

type Hello struct {
	Name string `param:"name"`
}

type Greeting struct {
	Message string `json:"message"`
}

func main() {
	app := goichi.New()

	goichi.Get(app, "/hello/:name", func(c goichi.Context, in Hello) (Greeting, error) {
		return Greeting{Message: "Hello, " + in.Name}, nil
	})

	app.Listen(":3000")
}
```

```bash
go run .
# GET http://localhost:3000/hello/world -> {"message":"Hello, world"}
```

A route that takes and gives JSON is written with `goichi.Get`, `Post`, `Put`,
`Patch` or `Delete`; anything else, such as a stream, a file or a WebSocket, with
`app.GET` and the other methods of the app. Both kinds share the same `Context`,
middleware, groups and error handling, and mix freely in one app.

## Routing

Paths support `:name` parameters and a trailing `*rest` catch-all. Static segments
take priority over parameters, which take priority over the catch-all. The catch-all
also matches an empty rest: `/files/*path` answers `/files/` and, unless
`StrictSlash` is set, `/files`, with `path` empty. An unnamed catch-all, `/files/*`, is
read with `c.Param("*")`.

A parameter takes its whole segment and has no type: `/:id?`, `/:id<int>` and `/:from-:to`,
which other routers read as an optional, a checked and two parameters, panic when the
route is registered. Register `/orders` and `/orders/:id` as two routes, and check or split
the value in the handler.

`c.Param("id")` reads one parameter. `c.Params` lists those of the matched route,
names and values in path order, for middleware that works on every route, such as
an audit log or an error mapper (Fiber's `c.Route().Params` gives the names):

```go
for _, p := range c.Params {
	fields[p.Key] = p.Value
}
```

By default a trailing slash is ignored and literal segments match without regard
to ASCII case — `/Users/42` reaches a `/users/:id` route. Parameter values always
keep their original casing. Both behaviours are configurable:

```go
app := goichi.New(goichi.Config{
	Routing: goichi.RoutingConfig{StrictSlash: true, CaseSensitive: true},
})
```

The app can answer unknown paths itself. The status is already set, and the
global middleware runs around the handler:

```go
app.SetNotFound(func(c goichi.Context) error {
	return c.JSON(goichi.Map{"code": "PAGE_NOT_FOUND", "message": "Page not found"})
})
```

A group can do so for the paths below it, behind its own middleware. Without that a
client with no token gets `401` for the paths that exist and `404` for the others,
and so learns which is which:

```go
admin := app.Group("/admin", auth)
admin.GET("/users", listUsers)
admin.NotFound(nil) // /admin/none is a 401 without a token too; nil keeps the app's 404
```

`SetMethodNotAllowed` does the same for a `405`, and `SetErrorHandler` replaces the
answer to every error a handler returns. `app.EnableHealthCheck("/health")` adds a
liveness endpoint that needs no token.

## Typed handlers

A typed handler takes the request as a struct and returns the answer:

```go
type CreateOrder struct {
	Customer string `json:"customer" validate:"required,min=2,max=100"`
	Items    []Item `json:"items" validate:"required,min=1"`
}

goichi.Post(app, "/orders", func(c goichi.Context, in CreateOrder) (Order, error) {
	return orders.Create(c.Context(), in)
})
```

The request is read with `Bind`, which also checks the `validate` tags, so a
typed route cannot forget the check: a bad body is answered `400` and a failed
check `422` before the handler runs. A route that reads nothing takes
`struct{}` and binds nothing. The handler's result is the answer:

| Out | Answer |
|---|---|
| a struct, map, slice or pointer | JSON, `201` for `Post`, `200` otherwise |
| `string` | `text/plain` |
| `[]byte` | `application/octet-stream` |
| `struct{}` | `204` with no body |
| `goichi.Reply[T]` | `Body` as above, with `Status` from 200 to 599 (`0` keeps the default, others answer `500`) |

A handler that returns text or bytes of another type says which one: for the whole
route with `ResponseContentType`, which the [API reference](#api-reference) shows
too. A handler that returns `[]byte` may also set the header for one answer, which
comes first; text stays `text/plain` unless its route says otherwise:

```go
goichi.Get(app, "/photos/:id", func(c goichi.Context, in PhotoID) ([]byte, error) {
	return photos.Read(c.Context(), in.ID)
}).ResponseContentType("image/jpeg")
```

An error is answered as if a plain handler had returned it. For a status and
message of your own, return a `*goichi.HTTPError`:

```go
goichi.Get(app, "/orders/:id", func(c goichi.Context, in struct {
	ID string `param:"id"`
}) (Order, error) {
	o, ok := orders.Find(in.ID)
	if !ok {
		return Order{}, &goichi.HTTPError{Status: 404, Message: "order not found"}
	}
	return o, nil
})
```

The answer is `{"error": "order not found"}`. A status outside 400-599 is
answered `500` without the message, and one of 500 or more is logged. Wrapped
with `%w`, the error keeps its status. `goichi.Reply` sets a status for an answer
that is not an error, such as `202`.

The functions take an app, a group or a router, and middleware after the
handler, as `app.POST` does:

```go
api := app.Group("/api", auth)
goichi.Delete(api, "/orders/:id", cancelOrder, audit)
```

A typed route costs the same allocations as the hand-written route with `Bind`;
the types are looked at once, when the route is added.

## Binding and validation

`Bind` fills a struct from the request and then checks its `validate` tags. The
body is read by its `Content-Type`: a form (`application/x-www-form-urlencoded`
or `multipart/form-data`) fills the fields tagged `form`, anything else is
decoded as JSON. Fields tagged `query`, `param` and `header` come from the URL
and the headers, never from the body unless they also have a `json` tag. With
`JSON: goichi.JSONCodec{RequireContentType: true}` in the `Config` a body that does
not say it is JSON is a `400` instead of being tried as JSON:

```go
type CreateOrder struct {
	Customer string   `json:"customer" validate:"required,min=2,max=100"`
	Email    string   `json:"email" validate:"required,email"`
	Channel  string   `json:"channel" validate:"required,oneof=web app kiosk"`
	Items    []Item   `json:"items" validate:"required,min=1"`
	Coupon   *string  `json:"coupon" validate:"omitempty,alphanum,len=8"`
	DryRun   bool     `query:"dry_run"`
}

type Item struct {
	SKU      string `json:"sku" validate:"required"`
	Quantity int    `json:"quantity" validate:"gt=0,lte=99"`
}

goichi.Post(app, "/orders", func(c goichi.Context, req CreateOrder) (Order, error) {
	// ...
})
```

A plain handler calls `Bind` itself:

```go
app.POST("/orders", func(c goichi.Context) error {
	var req CreateOrder
	if err := c.Bind(&req); err != nil {
		return err
	}
	// ...
	return c.Created(order)
})
```

The rules are `required`, `omitempty`, `email`, `numeric`, `alpha`, `alphanum`,
`url` (http and https only, no control characters), `uuid`, `min`, `max`, `len`,
`gt`, `gte`, `lt`, `lte` and `oneof`. `min`, `max` and `len` count characters on
strings, so `min=3` accepts a three-letter Thai name, and items on slices.
Nested structs and slices of structs are checked too. A rule goichi does not
know panics on the first use of the type, so a typo such as `requried` cannot
switch a check off.

For an upload, give the struct a `*multipart.FileHeader` (or a slice of them)
tagged `form`:

```go
type Upload struct {
	Title string                `form:"title" validate:"required"`
	File  *multipart.FileHeader `form:"file" validate:"required"`
}
```

Returned from the handler, a failed check becomes `422` listing every failed
field (`items[0].quantity must be > 0`), and a body that does not parse or a
value that does not fit its field (`?page=abc` for an `int`) becomes `400`
without the parser's message. Both are typed, `*goichi.ValidationError` and
`*goichi.BindError`, for an `ErrorHandler` that answers in its own format.
`Validate` runs the same checks on a struct you filled yourself.

To keep the rules and messages of another validation package, hand its function
to the app. `Bind` then calls it instead of goichi's checks:

```go
validate := validator.New() // github.com/go-playground/validator/v10
app := goichi.New(goichi.Config{Validator: validate.Struct})
```

Its error comes back as a `*goichi.ValidationError` with the same text. Clients
see only `validation failed` unless the handler or the `ErrorHandler` sends more,
because such messages can name Go types.

`c.Query` returns an empty string both for `?active=` and for no `active` at
all. Where that differs, `value, ok := c.LookupQuery("active")` tells them apart.

## Middleware

Middleware is a `func(goichi.Handler) goichi.Handler`. Register it globally, per
group, or per route:

```go
app.Use(middleware.Logger())

api := app.Group("/api", middleware.RateLimit(100, time.Minute))
api.GET("/users", listUsers, middleware.Cache(middleware.CacheConfig{TTL: 30 * time.Second}))
```

The route table is compiled once before the first request, so `Use` still applies
to routes that were declared before it. It covers the routes of the app; `UseAll`
also covers the WebSocket, GraphQL and MCP HTTP servers, on ports of their own too.
gRPC takes interceptors instead, and the app warns at start of each protocol that runs
none of this middleware.

`Recover` and `SecurityHeaders` are installed for you. When a proxy adds the security
headers, or only other programs call the API, leave them out and keep them where a
browser opens a page:

```go
app := goichi.New(goichi.Config{
	Server: goichi.ServerConfig{DisableSecurityHeaders: true},
})
pages := app.Group("/admin", middleware.SecurityHeaders())
```

The package
[`middleware`](https://pkg.go.dev/github.com/goichi-dev/goichi/middleware) also
has `Logger`, `RateLimit`, `Cache`, `Compress`, `CORS`, `CSRF`, `ETag`,
`Timeout`, `BodyLimit`, `RequestID`, `BasicAuth`, `KeyAuth`, `JWT`, `RateLimiter`,
`Idempotency`, `Webhook`, `AllowedHosts`, `HTTPSRedirect`, `NewPrometheus` and `JSONCharset`, which adds
`; charset=utf-8` for clients that compare the whole `Content-Type`.

### Rate limits

`RateLimit` counts per client address. `RateLimiter` also counts per user, and
for all instances of the app together:

```go
import "github.com/goichi-dev/goichi/middleware/redislimit" // a module of its own

api := app.Group("/api", middleware.JWT(jwtConfig), middleware.RateLimiter(middleware.RateLimitConfig{
	Limit:  100,
	Window: time.Minute,
	Key: func(c goichi.Context) string {
		user, _ := c.JWT()["sub"].(string)
		return user
	},
	Name:  "api",
	Store: redislimit.New(rdb),
}))
```

A request without a key is counted by its address, so it is never unlimited. When
Redis is down or slow, each instance counts for itself until it is back. Keys are
hashed before they reach Redis. `LimitReached` replaces the answer, and `Headers`
adds the `RateLimit-*` headers.

A window is counted from a client's first request and starts again with a full budget, so a client can send twice the
limit around its end. `Burst` refills the budget evenly instead: with `Limit: 100, Burst: 10`, ten requests at once and
then one every 0.6 seconds. It counts in memory only, without a `Store`. `MaxKeys` is how many clients are remembered.

Keep a plain `RateLimit` in front of authentication as well: a limit per user
does not slow down someone guessing tokens or passwords.

### A cache shared by every instance

`Cache` keeps responses in memory. With several instances behind a balancer,
give it a `Store` so they all serve the same ones:

```go
import "github.com/goichi-dev/goichi/middleware/rediscache" // a module of its own

rdb := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
api.GET("/prices", prices, middleware.Cache(middleware.CacheConfig{
	TTL:   time.Minute,
	Store: rediscache.New(rdb, rediscache.WithPrefix("shop:")),
}))
```

Every rule of the memory cache still holds: what is never cached stays
uncached. Keys are hashes, so request URLs do not reach Redis. When Redis
fails or takes longer than `StoreTimeout` (100ms), Cache leaves it alone for a
second and requests run uncached, so a cache that is down never takes the app
down with it. Anyone who can write to that Redis decides what the app
answers from cache: keep it private to the app.

### Retries with Idempotency-Key

`Idempotency` lets a client retry a payment or an order safely: a request with
an `Idempotency-Key` header runs once, and a retry with the same key gets the
first answer again, with `Idempotent-Replayed: true`:

```go
import "github.com/goichi-dev/goichi/middleware/redisidempotency" // a module of its own

app.POST("/payments", pay, middleware.JWT(jwtConfig), middleware.Idempotency(middleware.IdempotencyConfig{
	Required: true,
	Store:    redisidempotency.New(rdb), // leave out to keep keys in memory
}))
```

A retry while the first request still runs gets 409, and the same key on a
different request (method, host, path, query, content type or body) gets 422.
Keys belong to whoever sent them: the subject of the token `JWT` checked, else
the token, `Authorization` and `X-API-Key` header the request sent, else the client
address; set `Scope` to the user with sessions or `KeyAuth` on another `Header`, so one user can never receive another's answer.
Answers of 1xx, 408, 429 and 5xx, handler errors and panics are not kept, so the
client can try again. **An answer over `MaxBodySize` (1 MiB) or a streamed one is not
kept either, so a retry runs the handler again**: keep the answers of such routes
small. Only the status, the body, `Location` and the headers that
say how to read the body, such as `Content-Type` and `Content-Disposition`, are replayed, for 24 hours (`TTL`). If the store fails the request is answered 503
instead of running unprotected; the memory store makes room by dropping its
oldest answers. A request that runs longer than `LockTimeout` (one minute) can
be run again by a retry, so set it above the slowest handler.

### Webhook signatures

`Webhook` accepts a webhook only when its body is signed with your secret, and
answers everything else with 401:

```go
app.POST("/hooks/line", onLINE, middleware.Webhook(middleware.WebhookConfig{
	Secrets: []string{os.Getenv("LINE_CHANNEL_SECRET")},
	Scheme:  middleware.WebhookLINE,
}))
```

Schemes: `WebhookStandard` (Standard Webhooks, used by Svix and others; the
default), `WebhookGitHub`, `WebhookStripe`, `WebhookSlack` and `WebhookLINE`; a
`WebhookScheme` of your own covers any other sender. Signatures are compared in
constant time, a request signed with any of `Secrets` passes so a secret can be
rotated, and a header sent twice is refused. Signed timestamps must be within
five minutes (`Tolerance`). GitHub and LINE sign no timestamp, so a captured
request can be sent again: drop repeats by their delivery or event ID. Place
`Webhook` before anything that changes the body; a multipart body cannot be
checked.

### CORS

No origin is allowed until you name it:

```go
app.Use(middleware.CORS(middleware.CORSConfig{
	AllowOrigins: []string{"https://app.example.com"},
	AllowOriginFunc: func(origin string) bool { // tenants, read from your own list
		return tenants.Has(origin)
	},
	AllowMethods:     []string{"GET", "POST", "PATCH", "DELETE"},
	AllowHeaders:     []string{"Content-Type", "Authorization"},
	AllowCredentials: true, // only when the browser has to send cookies
	ExposeHeaders:    []string{"X-Total-Count"}, // response headers the page may read
}))
```

With `AllowCredentials` every allowed origin can act as the signed-in user, so
combining it with `"*"` or `"null"` panics at startup, and an `AllowOriginFunc`
must compare the whole origin. It is only asked about text that is written as an
origin. Clients that send a token in `Authorization` do
not need it.

### Logging

`Logger()` writes one line per request through the standard `log` package. Give
it a `slog.Logger` for structured records (method, path, route, status,
duration, ip and request ID; Warn for 4xx, Error for 5xx), and leave health
checks out:

```go
app.Use(middleware.Logger(middleware.LoggerConfig{
	Logger:    slog.New(slog.NewJSONHandler(os.Stdout, nil)),
	SkipPaths: []string{"/healthz"},
}))
```

An error returned by a handler is normally turned into a response after every
middleware has returned. `Logger` and the metrics below answer it as soon as it
reaches them, with `c.AnswerError(err)`, so they record the status the client
gets. Register them before middleware that turns errors into responses of its
own, and call `c.AnswerError(err)` in your own middleware that reports status:

```go
func audit(next goichi.Handler) goichi.Handler {
	return func(c goichi.Context) error {
		err := next(c)
		c.AnswerError(err)
		record(c.Route, c.RequestCtx.Response.StatusCode())
		return err
	}
}
```

### Keeping a record of every request

`NewRequestLog` hands a record of each request to a writer: time, duration, method,
path, query, route, status, address, user agent, request ID and sizes, and with
`Bodies` what was sent and answered. The module `middleware/mongolog` writes them to
MongoDB, and for another place `RequestLogWriter` is one method:

```go
client, err := mongo.Connect(options.Client().ApplyURI(os.Getenv("MONGO_URI")))
if err != nil {
	log.Fatal(err)
}
w := mongolog.New(client.Database("app").Collection("requests"))
if err := w.KeepFor(ctx, 90*24*time.Hour); err != nil {
	log.Fatal(err)
}

requests := middleware.NewRequestLog(middleware.RequestLogConfig{
	Writer:    w,
	Bodies:    true,
	Secrets:   []string{"national_id"},
	SkipPaths: []string{"/healthz"},
	Fields: func(c goichi.Context) map[string]string {
		user, _ := c.JWTClaims["sub"].(string)
		return map[string]string{"user": user}
	},
})
app.Use(requests.Middleware())
app.OnShutdown(requests.Close)
```

- **A request never waits for it.** Records go into a queue and one goroutine writes
  them, up to 500 at a time and at most a second later (`BatchSize`, `FlushEvery`).
- **Its memory is bounded.** The queue takes 16 MiB (`MaxBytes`). While the database is
  away the records wait there and go in when it is back; what does not fit is dropped,
  counted in `requests.Stats()` and reported once a minute in the standard log.
- **Secrets are masked** in JSON, forms, the query and route parameters: names that contain
  `password`, `secret`, `api_key` or `credential` or end in `token`, some more such as
  `otp` and `pin`, and your `Secrets`. Headers are not kept, and neither are bodies of
  other types, compressed ones and streams. A secret inside a text is not seen, such as a
  password written into a GraphQL query: use variables, or `Skip` those requests.
- **Bodies are personal data.** Leave `Bodies` off unless you need them, name what must not
  be stored, let `KeepFor` delete old records and limit who can read the collection.
  A body longer than 64 KiB (`MaxBody`) is cut and marked.
- **Register it early**, before middleware that may answer by itself such as `JWT`, and
  after `Compress`, or the bodies it sees are compressed.

### Metrics

`NewPrometheus` counts requests by method, route and status, with a duration
histogram and the requests in flight, in the Prometheus text format and without
a client library. Labels use the registered route (`/users/:id`), not the path,
so clients cannot create new series. The metrics show every route and its
traffic: keep them off the public internet.

```go
prom := middleware.NewPrometheus()
app.Use(prom.Middleware())
app.GET("/metrics", prom.Handler(), middleware.KeyAuth(middleware.KeyAuthConfig{
	Keys: []string{os.Getenv("METRICS_KEY")},
}))
```

### Tracing

OpenTelemetry tracing lives in its own module, `github.com/goichi-dev/goichi/otel`,
so apps that do not trace carry none of its dependencies. It adds server spans
for routes and gRPC calls and passes the trace on through the reverse proxy:

```go
app.Use(goichiotel.Middleware())
grpcSrv.UseUnary(grpctrace.UnaryServerInterceptor())
```

See [otel/README.md](otel/README.md).

### Cross-site requests

`CSRF` rejects state-changing requests that a browser sends from another site,
the same check as Go's `http.CrossOriginProtection`. It needs no tokens and no
change to your forms, so a cookie session is protected as it is:

```go
app.Use(middleware.CSRF())
```

GET, HEAD and OPTIONS always pass, so they must not change anything. Clients
that are not browsers send neither `Sec-Fetch-Site` nor `Origin` and pass too.
List other origins of your own in `CSRFConfig.TrustedOrigins`.

"Another site" means another name than the one in `Host`. A site that points its own
name at your app's address (DNS rebinding) is the same site to the browser, so `CSRF`
and the origin check of WebSockets let it through. It does not get your users' cookies,
but it reaches an app that trusts its network instead of a login. `AllowedHosts` stops it.

### Allowed hosts

`AllowedHosts` answers only requests sent to the app's own names:

```go
app.UseAll(middleware.AllowedHosts(middleware.AllowedHostsConfig{
	Hosts:     []string{"example.com", "*.example.com"},
	SkipPaths: []string{"/healthz"}, // called by address
}))
```

Use it for an app on a private network or a developer's machine, where a site could
otherwise point its own name at the app's address and read the answers from a
visitor's browser (DNS rebinding), and for one that builds links from the `Host`
header, such as those in a password-reset mail. `*.example.com` does not cover
`example.com`. Any port is accepted. Behind a proxy, list the name the proxy sends.
Names not known at startup, such as customers' domains, go through `AllowHostFunc`.
It is not authentication: a client that is not a browser can send any `Host`.

### API keys and Basic auth

For machine clients and internal tools that do not use JWT:

```go
admin := app.Group("/admin", middleware.BasicAuth(middleware.BasicAuthConfig{
	Users: map[string]string{"ops": os.Getenv("ADMIN_PASSWORD")},
}))

partners := app.Group("/partner", middleware.KeyAuth(middleware.KeyAuthConfig{
	Keys: strings.Split(os.Getenv("PARTNER_KEYS"), ","),
}))
```

Secrets are compared in constant time, also for unknown users, so timing reveals
neither user names nor keys. `KeyAuth` reads the key from the `X-API-Key`
header (or the one in `Header`), never from the URL, where it would end up in
logs. With no users or keys configured, every request is rejected. Basic
credentials travel in clear text, so serve them over HTTPS only.

### Timeouts

`Timeout` answers `503` when a handler runs too long, whatever it returns after
that, and cancels the handler's `c.Context()` at that moment, so a query given that
context stops instead of running on for nobody:

```go
api.GET("/report", func(c goichi.Context) error {
	rows, err := db.QueryContext(c.Context(), reportSQL)
	// ...
}, middleware.Timeout(5*time.Second))
```

### Profiling

`middleware/pprof` serves Go's runtime profiles. By default it answers only
requests from the same machine and returns `404` to everyone else:

```go
h := pprof.Handler()
app.GET("/debug/pprof", h)
app.GET("/debug/pprof/*", h)
```

It is a package of its own because importing it also registers the profiles on
`http.DefaultServeMux`, as `net/http/pprof` does.

## Client IP and server limits

Behind a reverse proxy, the connection comes from the proxy. List the proxies in
`TrustedProxies` and `c.ClientIP()` returns the client's address from the header
they set:

```go
app := goichi.New(goichi.Config{
	Server: goichi.ServerConfig{
		TrustedProxies: []string{"10.0.0.0/8"},
		ProxyHeader:    "CF-Connecting-IP", // default X-Forwarded-For
	},
})

app.GET("/whoami", func(c goichi.Context) error {
	return c.Ok(map[string]string{"ip": c.ClientIP().String()})
})
```

The header is read only on connections from a listed proxy, and
`X-Forwarded-For` is read from the right, so a client cannot claim another
address by sending the header itself. With no proxies listed, `ClientIP` is the
connection's address. `RateLimit` keys on it, so each client behind the proxy
gets its own budget. `c.FromTrustedProxy()` reports whether the connection
comes from a listed proxy, for code that has to decide whether to believe some
other header such a proxy sets.

`ServerConfig` also caps what one server accepts: `Concurrency` (connections
served at once, `503` over it), `MaxConnsPerIP` (`429` over it; behind a proxy
every client shares the proxy's address), `MaxRequestsPerConn`,
`ReadBufferSize` (also the limit on the request line and headers, `431` over
it) and `MaxRequestBodySize` (30 MB by default, `413` over it). Zero keeps the
defaults. After a `413` or `431` the connection is closed, but goichi first reads on
for up to 30 seconds, or `ReadTimeout` when that is shorter: a client that is still
sending gets the answer and not a connection reset. GraphQL, MCP and WebSocket
servers on a port of their own do so too.

No route or middleware sees a request that could not be read, nor does
`SetErrorHandler`. To answer it as the rest of your API does, give the body for
each status. It is asked for once, when the app starts:

```go
goichi.ServerConfig{
	RequestError: func(status int) (string, []byte) { // 400, 408, 413 or 431
		return "application/json", fmt.Appendf(nil, `{"code":"HTTP_%d"}`, status)
	},
}
```

Responses carry no `Server` header, which would tell a scanner what to look up;
`ServerHeader` sets one.

## HTTPS

`TLSCertFile` and `TLSKeyFile` serve the main port over TLS from files.
With your own certificate, an app of its own on port 80 sends clients to HTTPS:

```go
plain := goichi.New()
plain.Use(middleware.HTTPSRedirect(443))
go func() { log.Fatal(plain.Listen(":80")) }()
```

`TLSConfig` takes certificates from elsewhere, and the `autotls` module gets
them from Let's Encrypt and renews them:

```go
import "github.com/goichi-dev/goichi/autotls" // a module of its own

m, err := autotls.New(autotls.Config{
	Hosts:     []string{"example.com", "www.example.com"},
	CacheDir:  "/var/lib/myapp/certs",
	Email:     "ops@example.com",
	AcceptTOS: true, // the CA's terms of service
})
if err != nil {
	log.Fatal(err)
}
app := goichi.New(goichi.Config{Server: goichi.ServerConfig{TLSConfig: m.TLSConfig()}})

go m.ListenHTTP(context.Background(), ":80") // optional: HTTP-01, and http -> https
go func() {
	if err := m.Obtain(context.Background()); err != nil {
		log.Printf("certificates: %v", err)
	}
}()
if err := app.Listen(":443"); err != nil {
	log.Fatal(err)
}
```

The CA proves each name on port 443 itself (TLS-ALPN-01), so port 80 may stay
closed; `ListenHTTP` also answers the HTTP-01 challenge there and redirects other
requests for the listed names to https. Only the names in `Hosts` get a
certificate: a handshake for any other name fails before anything is sent to the
CA, and the port-80 handler answers it 404, so strangers cannot spend the CA's
rate limits or use the redirect. While a name has no certificate, one request to
the CA runs at a time and handshakes wait for it at most 20 seconds; after a
failed request the next waits from a minute, doubling up to an hour. `CacheDir`
is required, since every restart without it would ask the CA again. `Obtain` gets
the certificates at startup instead of on the first handshake; start it right
before `Listen`, as above, so the CA can reach port 443. Try new settings against
`autotls.LetsEncryptStaging` first, whose limits are far higher. Certificates
are ECDSA P-256; clients that support only RSA cannot connect.

goichi serves a copy of `TLSConfig` that accepts TLS 1.2 at the lowest, also
for what its `GetConfigForClient` returns. Run one
process per `CacheDir`: `Multiprocess` is refused with a configuration from an
ACME manager, since each child would request and renew the certificates itself.

## Stopping the server

`Listen` and `ListenGraceful` stop by themselves on SIGINT and SIGTERM, so there is
no signal handling to write. New connections are refused at once, running requests
may finish, and then the `OnShutdown` functions run:

```go
app.OnShutdown(func() { db.Close() })
if err := app.Listen(":3000"); err != nil {
	log.Fatal(err)
}
```

They return nil when the app has stopped, so `log.Fatal(app.Listen(":3000"))` would end
a clean stop with status 1. Running requests have 5 seconds with `Listen` and 10
with `ListenGraceful`, or `ServerConfig.ShutdownTimeout`.

`app.Serve(ln)` is `Listen` on a listener you opened yourself, such as a Unix socket. Put `"unix"` in
`TrustedProxies` there: a Unix socket has no client addresses, so `c.ClientIP()` needs the one the proxy sends.

`app.Stop()` does the same from code, for a Windows service, a test or an app with
signal handling of its own. It returns when the app has stopped, so a handler calls
it as `go app.Stop()`. `app.Shutdown(ctx)` takes a limit of your own.

`ServerConfig.Multiprocess` with `ListenGraceful` runs `NumChildren` processes on
one port, by default one per CPU the program may use (`GOMAXPROCS`). It needs `SO_REUSEPORT`, so not Windows, and cannot
be combined with `EnablePortMultiplexing`. What lives in memory, such as rate limits
and sessions, is then kept per process. `Stop` in a handler stops the process that
runs it, and the first process starts another: send that one SIGTERM to stop them all.

### In Kubernetes

- **Leave `Multiprocess` off in a pod**, as it is by default, and let the autoscaler add pods. The first process and
  each child run `main`, so with 4 children in each of 3 pods every timer, worker and job that the program starts by
  itself runs 15 times. The children also share the memory limit of one pod.
- With it off, those jobs still run once **in every pod**. A job that must run once needs a lock that all pods share, such as
  `pg_try_advisory_xact_lock` in the transaction that does the work
  ([example](https://github.com/goichi-dev/goichi-orm/blob/master/docs/running.md#more-than-one-instance)), or a `CronJob` of its own.
- What lives in memory is per pod: share [rate limits](#rate-limits), [sessions](#sessions), the
  [cache](#a-cache-shared-by-every-instance) and [messages](#publish-and-subscribe) through Redis.
- Outside a pod, `app.IsMaster()` is false in a child of `Multiprocess`: start such jobs only where it is true.

`c.Context()` follows that: a query of a running request goes on and is cancelled
only when the time is over, while an answer that streams (`SSE`) or a WebSocket,
which would never finish, is told at once. Outside a shutdown, such an answer's
context ends when the stream is written or the WebSocket handler returns. A
handler that waits for something before it answers, such as a long poll, can
watch `c.RequestCtx.Done()` too, which closes as soon as the shutdown starts.

## Authentication

One secret protects every protocol:

```go
app := goichi.New(goichi.Config{
	JWT: middleware.JWTConfig{Secret: goichi.MustEnv("JWT_SECRET")},
})

app.GET("/public", handler).NoAuth() // opt out
```

`MustEnv` panics when the variable is missing or empty, so the app cannot start without
its secret. Without a key auth is off and every route is open. The log says at start
whether it is on, and an app does not start at all when `Config.JWT` has other fields
but no key, or when a route is marked `NoAuth()` and there is no auth to opt out of.
With `Secret: os.Getenv(...)` and no `NoAuth()` route, the line in the log is the only sign.

The generated docs, `/favicon.ico` and the health endpoint are exempt already, so
enabling auth never locks you out of your own API reference.

Tokens issued by an identity provider are checked with its public keys (RSA,
ECDSA or Ed25519) instead of a secret. Point `JWKSURL` at the provider's key set
and rotated keys are picked up on their own:

```go
app := goichi.New(goichi.Config{
	JWT: middleware.JWTConfig{
		JWKSURL:  "https://auth.example.com/.well-known/jwks.json",
		Issuer:   "https://auth.example.com/",
		Audience: "orders-api",
	},
})
```

Or give the key yourself (`Keys` maps key IDs to several):

```go
key, err := middleware.ParsePublicKeyPEM(pemBytes)
if err != nil {
	log.Fatal(err)
}
app := goichi.New(goichi.Config{
	JWT: middleware.JWTConfig{PublicKey: key, Audience: "orders-api"},
})
```

Set `Audience` and `Issuer` whenever the provider signs tokens for other applications
too. An empty one is not checked, so a token meant for another application is accepted.
Read them with `goichi.MustEnv` when they come from the environment.

Without auth, the MQTT broker and the MCP servers answer only clients on the same
machine, since anyone who reaches them could otherwise publish to every topic or
call every tool. Set `AllowAnonymous` in their config to serve other machines
without a token, on a network you trust.

## Reverse proxy

Forward a route to an upstream service. The proxy strips hop-by-hop headers and
tells the upstream who the client is in `X-Forwarded-For`, `X-Forwarded-Proto`,
`X-Forwarded-Host` and `X-Real-IP`:

```go
import "github.com/goichi-dev/goichi/proxy"

app.ANY("/api/*", nil, proxy.New(proxy.Config{
	Target:      "http://127.0.0.1:9000",
	StripPrefix: "/api",
}))
```

Balance across several upstreams, with health checks taking failed targets out
of rotation:

```go
app.ANY("/api/*", nil, proxy.Balance(
	[]string{"10.0.0.1:9000", "10.0.0.2:9000"},
	proxy.Config{
		StripPrefix: "/api",
		Balancer:    proxy.LeastConn, // or RoundRobin, Random, IPHash
		MaxRetries:  2,               // try another target on a transport failure
		HealthCheck: proxy.HealthCheck{Enable: true, Path: "/health"},
	},
))
```

`Select` picks the upstream for each request, by name:

```go
p := proxy.NewProxy(proxy.Config{
	Select: func(c goichi.Context) string { return c.Header("X-Tenant") },
	Upstreams: map[string][]*proxy.Target{
		"north": {{URL: "http://10.0.1.1:9000"}, {URL: "http://10.0.1.2:9000"}},
		"south": {{URL: "http://10.0.2.1:9000"}},
	},
})
p.Start()
app.ANY("/api/*", p.Do)

p.SetUpstream("east", &proxy.Target{URL: "http://10.0.3.1:9000"}) // at run time
```

A name that is not listed is answered 404, so a client can only reach what the app
listed. Whether this client may use that upstream is for the app to check, in a
middleware in front of the proxy.

Set `WebSocket: true` to pass WebSocket upgrades on. Once the upstream accepts
one, the connection belongs to the two of them.

Server-sent events reach the client as the upstream sends them. Any other answer is
read whole first, so that `Cache`, `ETag`, `Compress` and `ModifyResponse` can work with
it. `Stream: true` sends all but small ones on while they arrive, for large
downloads and slow output. An upstream that is silent for `StreamTimeout` (60 seconds)
in the middle of an answer is given up.

Headers set by middleware in front of the proxy are kept, unless the upstream
sends the same one. The upstream gets the decoded, cleaned path the middleware
saw, so `%2F` arrives as `/`, and a multipart form is written anew.

The upstream believes those headers because the proxy sent them, so a client
must not be able to set them. Unless a request comes from one of
`ServerConfig.TrustedProxies`, the proxy drops every `X-Forwarded-*` header,
`Forwarded`, `X-Real-IP`, `CF-Connecting-IP` and `True-Client-IP` it carries
before adding its own. A request from a trusted proxy keeps them and has the
proxy's hop appended to `X-Forwarded-For`, so a goichi proxy behind a load
balancer or CDN must list it in `TrustedProxies` for the upstream to see the
real client and scheme.

### TCP and database proxying

`proxy.NewTCPProxy` is a layer-4 proxy that fronts any byte-stream service —
Postgres, MySQL, Redis, SMTP — and registers as a protocol server, so it starts
and stops with the rest of the app:

```go
db := proxy.NewTCPProxy(proxy.TCPConfig{
	ProtocolConfig: protocol.ProtocolConfig{Enabled: true, Port: 6432},
	Name:           "postgres-proxy",
	Targets: []*proxy.Target{
		{URL: "10.0.0.10:5432", Weight: 2}, // primary
		{URL: "10.0.0.11:5432"},            // replica
	},
	Balancer:       proxy.LeastConn,
	MaxConnections: 500,
	IdleTimeout:    5 * time.Minute,
	HealthCheck:    proxy.HealthCheck{Enable: true},
})
app.RegisterProtocol(db)
```

The hooks see the raw stream, so policy and observability stay in your code
rather than in the framework's idea of any one wire protocol:

```go
db.Config().OnConnect = func(c *proxy.TCPConn) error {
	return allowList(c.Client.RemoteAddr()) // reject before dialing upstream
}
```

`OnClientData` and `OnUpstreamData` receive each chunk and return the bytes to
forward, so you can gate a command, tag a session, or count queries; returning
an error closes the connection. `OnClose` reports the bytes moved each way.
Because the hooks work on bytes, the same proxy fronts any protocol without the
framework needing to parse it.

## Cookies

`SetCookie` starts from the safe settings — `HttpOnly`, `SameSite=Lax`,
`Path=/`, and `Secure` whenever the request arrived over HTTPS — so the usual
session cookie needs only a name and a value:

```go
app.POST("/login", func(c goichi.Context) error {
	// ... check the credentials
	if err := c.SetCookie(goichi.Cookie{Name: "session", Value: token, MaxAge: 3600}); err != nil {
		return err
	}
	return c.NoContent()
})

app.GET("/me", func(c goichi.Context) error {
	session := c.Cookie("session")
	if session == "" {
		return c.Unauthorized("not signed in")
	}
	// ... look the session up
	return c.NoContent()
})

app.POST("/logout", func(c goichi.Context) error {
	c.ClearCookie("session")
	return c.NoContent()
})
```

Set `ScriptReadable` to let the page's JavaScript read a cookie, `SameSite` to
`goichi.SameSiteStrict` or `goichi.SameSiteNone`, and `Secure` to require HTTPS
even on a plain-HTTP request. `SetCookie` returns an error for a name or value a
cookie cannot carry, so encode free text (for example with
`base64.RawURLEncoding`) before storing it, and for a cookie over 4096 bytes.

For a session cookie, prefer the `__Host-` name prefix (`__Host-session`):
browsers then refuse the cookie unless it is `Secure`, has `Path=/` and no
`Domain`, so a subdomain cannot set or overwrite it. goichi adds `Secure` for
the prefix and refuses a `Domain` or another `Path`. It needs HTTPS: over plain
HTTP during development, use a name without the prefix.

## Sessions

Package `session` keeps per-visitor state on the server and puts only a random
ID in the cookie:

```go
app.Use(session.New(session.Config{Store: session.NewMemoryStore()}))

app.POST("/login", func(c goichi.Context) error {
	// ... check the credentials
	s := session.Get(c)
	s.Regenerate() // new ID on every login
	if err := s.Set("user_id", userID); err != nil {
		return err
	}
	return c.NoContent()
})

app.GET("/me", func(c goichi.Context) error {
	var userID int64
	if ok, err := session.Get(c).Get("user_id", &userID); err != nil || !ok {
		return c.Unauthorized("not signed in")
	}
	// ...
	return c.NoContent()
})

app.POST("/logout", func(c goichi.Context) error {
	session.Get(c).Destroy()
	return c.NoContent()
})
```

A session is created only when a handler stores something, so anonymous
requests set no cookie and cost the store nothing. IDs are 256 random bits made
by the server; a cookie holding an ID the store does not know is ignored, never
adopted, so an attacker cannot plant a session ID on a victim. Call
`Regenerate` whenever the privilege of the session changes, as on login. A
session ends after `IdleTimeout` without use (30 minutes) and `AbsoluteTimeout`
after it was created (24 hours). The cookie uses the `SetCookie` defaults above;
`CookieName: "__Host-session"` is the strongest choice over HTTPS.

Values are stored as JSON, so read them back into the type you stored.
`MemoryStore` lives in one process: sessions are lost on restart and not shared
between instances. For more than one instance, use the Redis store, its own
module so that apps without sessions do not depend on a Redis client:

```go
import "github.com/goichi-dev/goichi/session/redisstore"

rdb := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
app.Use(session.New(session.Config{Store: redisstore.New(rdb)}))
```

Any other shared database works by implementing `session.Store` (four methods:
`Get`, `Set` with a TTL, `Delete`, and `Update`, which replaces a session only
while the store still holds it, so a request that ends after a logout cannot
bring the session back). If the store fails, the request fails with
500 rather than continuing without the session. Keep CSRF
protection on state-changing routes, since a cookie session is sent with
cross-site requests too.

## Uploads

`SaveUpload` stores a file from a user without trusting anything the user said
about it:

```go
app.POST("/avatar", func(c goichi.Context) error {
	file, err := c.FormFile("avatar")
	if err != nil {
		return c.BadRequest("no file")
	}
	name, err := c.SaveUpload(file, "uploads", goichi.UploadRules{
		MaxSize: 2 << 20,
		Types:   []string{"image/png", "image/jpeg", "image/webp"},
	})
	switch {
	case errors.Is(err, goichi.ErrUploadTooLarge):
		return c.Status(goichi.StatusRequestEntityTooLarge).JSON(map[string]string{
			"error": "file too large",
		})
	case errors.Is(err, goichi.ErrUploadType):
		return c.Status(goichi.StatusUnsupportedMediaType).JSON(map[string]string{
			"error": "file type not allowed",
		})
	case err != nil:
		return err
	}
	return c.Ok(map[string]string{"file": name})
})
```

The stored name is random, with the extension of the type detected from the
file's content, so a file named `../../shell.php` or labelled `image/png` while
holding a script is either refused or stored harmlessly. Nothing is accepted
until `Types` lists something, `MaxSize` (10 MiB by default) is checked on the
bytes actually read, and the file is created only inside the directory (mode
0600, never over an existing file, not through a symbolic link). Keep the
original name in your database if you need to show it. The whole request body
is still limited by `Server.MaxRequestBodySize`.

## Files

`SendFile` serves a file from a directory; the name can come straight from the
request, because it is opened through `os.Root` and cannot reach outside the
directory — not with `..`, an absolute path or a symbolic link:

```go
app.GET("/assets/*filepath", func(c goichi.Context) error {
	return c.SendFile("./public", c.Param("filepath"))
})
```

`app.Router.Static("/assets", "./public")`, or `Static` on a group, does it for a whole
directory, with `index.html` for the directories in it.

Serve files that users uploaded with `Download`, which makes the browser save
the file instead of opening it. Served inline, an uploaded HTML or SVG file would
run as a page of your site:

```go
app.GET("/files/:id", func(c goichi.Context) error {
	f := lookUpFile(c.Param("id")) // your storage
	return c.Download("./uploads", f.StoredName, f.OriginalName)
})
```

The download name may hold any characters, Thai included. Both answer
`If-Modified-Since`, `Range` and `HEAD` requests. `SendFS` and `DownloadFS` do
the same from an `fs.FS`, such as an `embed.FS`; its files have no modification
time, so they get an `ETag` instead and answer `If-None-Match`.

## Redirects

`Redirect` sends the client to a path on your own site, and refuses anything
that would leave it, so a destination taken from the request is safe to pass:

```go
app.POST("/login", func(c goichi.Context) error {
	// ... sign the user in
	if err := c.Redirect(c.Query("next"), goichi.StatusSeeOther); err != nil {
		return c.Redirect("/", goichi.StatusSeeOther)
	}
	return nil
})
```

`https://evil.com`, `//evil.com`, `/\evil.com` and their percent-encoded forms
are refused. To send users to another site, name the hosts you trust:

```go
return c.RedirectExternal(target, []string{"pay.example.com", "accounts.example.com"})
```

## Server-sent events

`SSE` streams events to the browser's `EventSource`. The function runs after the
handler returns, so read anything it needs from the request first:

```go
app.GET("/orders/:id/events", func(c goichi.Context) error {
	id := c.Param("id")
	updates := orders.Subscribe(id) // your source of updates
	return c.SSE(func(s *goichi.SSEStream) error {
		defer orders.Unsubscribe(id, updates)
		for {
			select {
			case u := <-updates:
				if err := s.SendJSON("status", u); err != nil {
					return err
				}
			case <-s.Done():
				return nil
			}
		}
	})
})
```

Multi-line data is split safely, so text from users cannot inject fields. A
comment line every 15 seconds keeps proxies from closing the connection; when
the client leaves, `Send` fails and `Done` closes. Each stream holds a
connection, so limit how many a client can open.

## WebSocket

`websocket.Handle` serves a WebSocket on an ordinary route, on the same port and
behind the same middleware as the rest of the app:

```go
import "github.com/goichi-dev/goichi/protocol/websocket"

app.GET("/ws/:room", websocket.Handle(func(c *websocket.Conn) error {
	log.Printf("%v joined %s", c.JWT()["sub"], c.Param("room"))
	for {
		kind, msg, err := c.Read()
		if err != nil {
			return err // the client left
		}
		if err := c.Write(kind, msg); err != nil {
			return err
		}
	}
}, websocket.Config{
	AllowedOrigins: []string{"https://app.example.com"},
}), middleware.JWT(jwtConfig))
```

The middleware runs before the upgrade, so a client without a valid token gets a
plain 401. The handler reads what it left behind: `Param`, `Query`, `Get`, `JWT`
and `ClientIP`. Writes are safe from several goroutines at once. A handler that
only sends calls `c.DiscardReads()` and stops when `c.Context()` is done.

With no `AllowedOrigins` only pages from the same host may connect, because
browsers send cookies along and let any site open a WebSocket. A message is at
most 1 MiB, a route holds at most 10000 connections, and a client that stops
answering pings or stops reading is dropped; `websocket.Config` changes each. The
token is checked once, at the upgrade, so a connection outlives it unless the
handler ends it. The `Timeout` middleware cannot wrap such a route.

## Publish and subscribe

`pubsub.Hub` delivers messages by topic to subscribers in this process. With a
broker it also carries them between every instance of the app, so a message
published on one pod reaches the WebSocket and SSE clients connected to the
others:

```go
import (
	"github.com/goichi-dev/goichi/pubsub"
	"github.com/goichi-dev/goichi/pubsub/redisbroker" // a module of its own
)

hub := pubsub.New(pubsub.Config{Broker: redisbroker.New(rdb)})
defer hub.Close()

app.GET("/rooms/:room/events", func(c goichi.Context) error {
	sub, err := hub.Subscribe("room:" + c.Param("room"))
	if err != nil {
		return err
	}
	return c.SSE(func(s *goichi.SSEStream) error {
		defer sub.Close()
		for {
			select {
			case m, ok := <-sub.C():
				if !ok {
					return sub.Err() // fell behind or the hub closed
				}
				if err := s.Send(goichi.SSEEvent{Data: string(m.Data)}); err != nil {
					return err
				}
			case <-s.Done():
				return nil
			}
		}
	})
}, middleware.JWT(jwtConfig))

app.POST("/rooms/:room", func(c goichi.Context) error {
	return hub.Publish(c.Context(), "room:"+c.Param("room"), c.Body())
}, middleware.JWT(jwtConfig))
```

Publish never waits for a subscriber. One that falls 64 messages behind
(`Config.Buffer`) is ended with `pubsub.ErrSlow`, so it never misses a message
without knowing and cannot hold up the rest. `Publish` keeps a copy of the
data; every subscriber shares that copy, so read `Message.Data`, do not change
it. A topic is at most 256 bytes of UTF-8 and a message at most 1 MiB.

Delivery is at most once. Local subscribers get a message even while Redis is
down (`Publish` then returns the broker's error); messages from other instances
are lost until the broker reconnects, which it does by itself and reports to
`Config.OnError`. The zero `Hub` works within one process. A topic often comes
from the URL, so check that the client may read it before subscribing. Each app
sharing a Redis server needs its own prefix (`redisbroker.WithPrefix`). A
message from another program on that channel is delivered as it is; the
broker's own messages start with `redisbroker.Header` and the id of the sender.

## Redis Sentinel

The Redis modules for sessions, rate limits, cached responses, idempotency keys
and pub/sub follow a failover when they get a client that asks the Sentinels:

```go
rdb := redis.NewFailoverClient(&redis.FailoverOptions{
	MasterName:       "mymaster",
	SentinelAddrs:    []string{"10.0.0.1:26379", "10.0.0.2:26379", "10.0.0.3:26379"},
	SentinelPassword: os.Getenv("SENTINEL_PASSWORD"),
	Password:         os.Getenv("REDIS_PASSWORD"),

	// Without these the app can stay with a Sentinel that no longer answers.
	Dialer:        (&net.Dialer{Timeout: time.Second}).DialContext,
	DialerRetries: 1,
	ReadTimeout:   time.Second,
	DialTimeout:   15 * time.Second,
})

app.Use(session.New(session.Config{Store: redisstore.New(rdb)}))
hub := pubsub.New(pubsub.Config{Broker: redisbroker.New(rdb)})
```

They need Redis 7.0 or later. Every night [goichi-probes](https://github.com/goichi-dev/goichi-probes)
takes the master away in four ways, on Redis 7.0 and on the newest version.

- **Keep the four timeouts.** go-redis (seen with v9.24.1) asks one Sentinel, and when
  that one goes silent, as when its machine loses power together with the master, it
  never asks another ([go-redis#4065](https://github.com/redis/go-redis/issues/4065)).
  With these limits it does: the time to connect and to read has to be well below
  `DialTimeout`, which is the time for the whole search.
- **How long it takes** is up to the Sentinels: `down-after-milliseconds`, then a
  second or two for the vote, and up to ten more when the Sentinel in use is gone too. Leave `MaxRetries` as it is: it sends a command that
  reached the old master again, to the new one.
- **The last writes can be lost.** Redis answers before its replicas have a write, so
  a session, a counted request or the key of a running request may be missing
  afterwards. `min-replicas-to-write 1` in `redis.conf` makes a master that is cut off
  from its replicas refuse writes that would be lost. It does not close the gap.
- **Messages sent during the failover are lost**, as with any break of pub/sub. The
  broker needs a Redis user that may run `INFO`; without it, it can stay with an old
  master that is still up.
- **Protect the Sentinels.** The app sends its Redis password to the address they
  name, so whoever controls one can collect it, or stop the app with a broken answer. Give them a password of their own
  (`requirepass` in `sentinel.conf`), keep them out of reach of clients, and use
  TLS where the network is not yours. With a `Dialer`, go-redis ignores `TLSConfig` and
  connects in clear text: use the `DialContext` of a `tls.Dialer` that has the
  configuration and the `net.Dialer` above.

## MongoDB

goichi has no layer of its own for MongoDB: the official driver
(`go.mongodb.org/mongo-driver/v2`) maps structs, pools connections and follows the
primary by itself. Make one client for the app:

```go
client, err := mongo.Connect(options.Client().
	ApplyURI(os.Getenv("MONGO_URI")).
	SetTimeout(5 * time.Second))
if err != nil {
	log.Fatal(err)
}
users := client.Database("app").Collection("users")

app.GET("/users/:id", func(c goichi.Context) error {
	id, err := bson.ObjectIDFromHex(c.Param("id"))
	if err != nil {
		return &goichi.HTTPError{Status: 404, Message: "not found"}
	}
	var u User
	err = users.FindOne(c.Context(), bson.D{{Key: "_id", Value: id}}).Decode(&u)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return &goichi.HTTPError{Status: 404, Message: "not found"}
	}
	if err != nil {
		return err
	}
	return c.JSON(u)
})

app.GET("/readyz", func(c goichi.Context) error {
	if err := client.Ping(c.Context(), nil); err != nil {
		return &goichi.HTTPError{Status: 503, Message: "not ready"}
	}
	return c.Text("ok")
})

app.OnShutdown(func() {
	_ = client.Disconnect(context.Background())
})
```

- **Set a timeout.** Without `SetTimeout` a query waits 30 seconds for a server that is
  gone. `c.Context()` ends when the request does, so its queries do not go on without it.
- **Bind into types, never into a filter.** `{"password": {"$ne": null}}` matches every
  user when the JSON of a client reaches a filter as `any`, `bson.M` or `map[string]any`.
  A `string` field answers it with 400. Values from `c.Param` and `c.Query` are always
  text. Never build `$where` or the name of a field from what a client sent.
- **Ask for majority on MongoDB 4.4.** There a write counts before another member of the
  replica set has it, and is gone when the primary dies in that moment: use
  `SetWriteConcern(writeconcern.Majority())`, the default from MongoDB 5.0 on.
- **Room for a primary that hangs.** One that dies is replaced in seconds. While one hangs, the other
  members may go on reading from it for up to a minute (`oplogInitialFindMaxSeconds` of `mongod`), and
  no write reaches a majority until they stop. Set `MaxBytes` of the request log to what comes in that
  time, or records are dropped.
- **Close the request log first.** `OnShutdown` runs its functions in order, so register
  `requests.Close` before `Disconnect`.

`middleware/mongolog` needs MongoDB 4.4 or later. Every night
[goichi-probes](https://github.com/goichi-dev/goichi-probes) kills, freezes and steps down
the primary under load, on MongoDB 4.4 and on the newest version, and counts that each
request is there once.

## MCP for AI agents

`mcp.HTTPServer` serves tools, resources and prompts over MCP's Streamable HTTP
transport, so Claude Code, Claude Desktop and other MCP clients connect to the
app by URL. With port multiplexing it shares the main port and its middleware
and JWT auth:

```go
app := goichi.New(goichi.Config{Server: goichi.ServerConfig{EnablePortMultiplexing: true}})

tools := mcp.NewMCPServer(mcp.MCPConfig{})
_ = tools.RegisterTool(&mcp.Tool{
	Name:        "order_status",
	Description: "Look up the status of an order",
	InputSchema: map[string]any{
		"type":       "object",
		"properties": map[string]any{"id": map[string]any{"type": "string"}},
		"required":   []string{"id"},
	},
	Handler: func(ctx context.Context, args map[string]any) (any, error) {
		claims := mcp.GetClaims(ctx) // the caller's JWT claims, when auth is on
		return orders.Status(ctx, claims, args["id"].(string))
	},
})
app.RegisterProtocol(mcp.NewHTTPServer(tools, mcp.HTTPConfig{Enabled: true, Path: "/mcp"}))
```

```bash
claude mcp add --transport http orders http://localhost:8080/mcp --header "Authorization: Bearer $TOKEN"
```

A string result is sent as text; any other value as JSON text, plus structured
content when it is an object; an error is reported to the model as a failed
tool call, with its text, so return one that is safe to show. Requests are checked one by one, with no session kept on the server:
the body must be `application/json` (a cross-site form cannot post one), and a
request from a browser page is refused unless its `Origin` is on this machine or
listed in `AllowedOrigins`, which stops DNS-rebinding attacks on a local server.
Each call gets `Timeout` seconds (default 30) and a panicking tool is answered
as a failed call. Server-to-client streams (GET) are not offered.

## Calling other services

`httpclient` sends requests, and is safe to point at a URL a user supplied, such
as a webhook or an image to fetch:

```go
import "github.com/goichi-dev/goichi/httpclient"

client := httpclient.New(httpclient.Config{}) // one for the whole app

res, err := client.Get(ctx, webhookURL)
if err != nil {
	return err
}
if !res.OK() {
	return fmt.Errorf("the webhook answered %d", res.Status)
}
var reply Reply
err = res.JSON(&reply)
```

It connects to public addresses only. Loopback, private and link-local networks
and cloud metadata services are refused, whatever name or redirect led there.
For services of your own, name their network and, better still, the hosts:

```go
internal := httpclient.New(httpclient.Config{
	AllowNetworks: []string{"10.1.0.0/16"},
	AllowHosts:    []string{"lab.example.internal", "*.queue.example.internal"},
})
res, err := internal.PostJSON(ctx, "http://lab.example.internal/orders", order)
```

A request takes at most 30 seconds and an answer at most 10 MiB. Redirects are
returned, not followed, unless `MaxRedirects` is set; on the way to another
origin tokens, cookies and bodies stay behind. `HTTP2: true` is for a server that
requires HTTP/2.

## Push notifications

Package `webpush` reaches browsers that allowed notifications, also while no page of the site is open. It
needs no account with anybody, and works in a Cloudflare Worker too:

```go
import "github.com/goichi-dev/goichi/webpush"

push, err := webpush.New(webpush.Config{
	PrivateKey: os.Getenv("VAPID_PRIVATE_KEY"),
	Subject:    "mailto:admin@example.com",
})

err = push.Send(ctx, subscription, webpush.Message{
	Body:    []byte(`{"title":"A new order"}`),
	TTL:     5 * time.Minute,
	Urgency: webpush.High,
})
if errors.Is(err, webpush.ErrGone) {
	// the user took the permission back: delete the subscription
}
```

`webpush.NewKey` makes the private key, once: subscriptions belong to it. A page passes `push.PublicKey()` as
`applicationServerKey` to `pushManager.subscribe` and sends you the result, which a `webpush.Subscription` binds from
its JSON. The body is encrypted for that browser, up to 3,993 bytes, and reaches the `push` event of its service worker as it is.

The URL in a subscription comes from the client. `Send` calls `https` only and no address outside the public Internet
(in a Worker only one that stands in the URL itself is seen); `Config.AllowHosts` narrows it to the push services you name. Store a subscription for a signed-in user only, and only a few for each: every
one costs a request. A refusal other than `ErrGone` is a `*webpush.StatusError`.

## net/http handlers

`WrapHTTP` serves a handler written for `net/http` on a goichi route, behind the
route's middleware: a gqlgen server, `http.FileServer`, or a library that only
speaks `net/http`:

```go
srv := handler.New(graph.NewExecutableSchema(graph.Config{Resolvers: resolver}))
app.POST("/graphql", goichi.WrapHTTP(srv), middleware.JWT(jwtConfig))

app.GET("/user/:id", goichi.WrapHTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	fmt.Fprint(w, r.PathValue("id"))
})))
```

The handler gets the path goichi routed on and its middleware checked, so it
cannot reach another one through `%2F` or `..`, and the query and the form,
URL-encoded or multipart, as goichi reads them, so a malformed or repeated
parameter or an odd `Content-Type` cannot read one way to the middleware and
another to the handler. Each cookie carries the value `Context.Cookie` gives;
one `net/http` would read differently, such as a value it skips so that a later
cookie of the same name wins, is left out. A request target `net/http` cannot
read, such as a path with a bad percent escape, is answered 400. Route
parameters arrive as `r.PathValue`. `r.Context()` holds the values and the deadline of
`Context.Context` and ends with it, for the same reason, or when the handler returns. Headers set by middleware, such as the security headers, stay
unless the handler sets the same one. A panic is logged and answered 500, or
closes the connection once the handler has hijacked it.

Streaming with `http.Flusher` and WebSocket libraries that hijack the connection
work, except behind `middleware.Timeout`, which holds the whole answer back:
there the handler gets a writer without them. After a hijack the server's
timeouts no longer apply, as in `net/http`: give the connection read deadlines
or pings, and set `MaxConnsPerIP`, which still counts it. The body is read whole first, within
`MaxRequestBodySize`. Each request costs a few microseconds and about 30
allocations more than a goichi handler, so keep hot routes native.

## API reference

`Docs` serves a reference generated from the routes, at `Path` (default `/docs`), and
its document at `/openapi.json` under that. An app that already has
Swagger or OpenAPI documents shows those, one page each:

```go
//go:embed docs/consent/swagger.json
var consentSpec []byte

app.AddDocs(goichi.DocsConfig{
	Path:      "/docs/consent",
	PageTitle: "Consent API",
	Spec:      consentSpec,
	Middleware: []goichi.Middleware{
		middleware.BasicAuth(middleware.BasicAuthConfig{Users: docsUsers}),
	},
})
```

With `Auto`, the document is built from the [typed handlers](#typed-handlers)
when the app starts, as OpenAPI 3.1: paths, parameters, request bodies and
answers come from `In` and `Out` and their `json`, `query`, `param`, `header`,
`form`, `validate`, `doc` and `example` tags, so the document says what the route checks.
Routes added with `GET`, `POST` and the other methods are left out. With `Spec`
too, the typed routes are added to that OpenAPI 3.1 document:

```go
app := goichi.New(goichi.Config{Docs: goichi.DocsConfig{Enable: true, Auto: true, Title: "Orders"}})
goichi.Get(app, "/orders/:id", getOrder).Summary("Read an order")
```

### Descriptions of fields

The page says what a field means with the first of these that has a text:

1. the tag `doc` of the field;
2. the functions in `DescribeFields`, in the order you list them.

```go
goichi.DocsConfig{
	Enable: true,
	Auto:   true,
	DescribeFields: []func(reflect.Type, reflect.StructField) string{
		apidocs.FieldComments,
		orm.ColumnComments(Unit{}, Asset{}),
	},
}
```

A field that none of them describes stays without a description; nothing makes you write one.

- `apidocs.FieldComments` is in a file you generate, as a compiled program no longer has its comments. It holds the comment above a
  field, or else the one after it on its line; `TODO`, `FIXME` and the like are left out:

  ```bash
  go run github.com/goichi-dev/goichi/cmd/fieldcomments -o apidocs/fields.go
  ```

  In CI the same command with `-check` fails when the file is out of date.
- `orm.ColumnComments` belongs to [goichi-orm](https://github.com/goichi-dev/goichi-orm): the `comment=` of the columns, also for a
  field of a request with the name of a column. It stands last, as the comment beside a field knows that field better.
- **Whoever can open the page reads these texts**, so pass on none that is for the team only.

The tag `example` shows a value: `example:"A-001"`, `example:"5"`, `example:"[1, 2]"`. The app does not start with one that the field
cannot hold or that its `validate` rules refuse.

`MissingDocs` lists what nothing describes yet. An app that wants a complete page can test for it:

```go
func TestDocsAreComplete(t *testing.T) {
	for _, m := range newApp().MissingDocs() {
		t.Error(m)
	}
}
```

### More about a route

A route says more about itself with `Description`, in Markdown, and `ResponseAt`,
once for each status it answers with; `nil` is an answer without a body:

```go
app.POST("/orders", createOrder).
	Description("Takes an order and **reserves** its items.").
	ResponseAt(201, Order{}).
	ResponseAt(409, OutOfStock{}).
	ResponseAt(503, nil)
```

Name several types when the body is one of them: `ResponseAt(200, Session{}, RegisterFirst{})`.
On a typed handler that returns a `Reply`, a success status named here takes the
place of the default one, so a `POST` that answers `200` does not show `201` too.

An app that checks its callers with middleware of its own tells the document so
with `Security`, and marks the routes anyone may call with `NoAuthDoc`. Both are
for the reader only: they check nothing.

```go
app := goichi.New(goichi.Config{
	Docs: goichi.DocsConfig{Enable: true, Auto: true, Security: openapi.SecurityBearer},
})
goichi.Post(app, "/login", login).NoAuthDoc()
```

With goichi's own `Config.JWT` the document follows `NoAuth` by itself.

Without `Middleware` anyone who reaches the server can read the page and the
document. The page loads a fixed version of [Scalar](https://scalar.com) from a
CDN and the browser checks its hash; `ScalarJSURL` points to a copy of your own.

[Swagger UI](https://swagger.io/tools/swagger-ui/) can show the same document, beside
Scalar or in its place:

| Pages | `DocsConfig` |
|---|---|
| Scalar | nothing to set |
| both | `SwaggerPath: "/swagger"` |
| Swagger UI | `SwaggerPath: "/swagger", DisableScalar: true` |

The document stays at `/openapi.json` under `Path`. Swagger UI is loaded like Scalar;
`SwaggerUIURL` is the folder of your own copy of `swagger-ui-dist`, for a network
without the CDN. The app does not start when a page has the path of another page or
of one of your routes.

## Testing

`App.Test` sends a request through the app — its middleware, router and
timeouts — without opening a port, so handlers can be tested with the standard
`testing` package:

```go
func TestPing(t *testing.T) {
	app := goichi.New()
	app.GET("/ping", func(c goichi.Context) error {
		return c.Ok(map[string]string{"message": "pong"})
	})

	resp, err := app.Test(httptest.NewRequest("GET", "/ping", nil))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
}
```

The response body is already read, so it may be inspected after `Test` returns.
Pass a timeout as a second argument to change the 5-second default.

## Multi-protocol example

Runnable examples — one per protocol, plus a server that starts every protocol
from a single process — live in
[goichi-dev/goichi-examples](https://github.com/goichi-dev/goichi-examples).

## Documentation

- [pkg.go.dev reference](https://pkg.go.dev/github.com/goichi-dev/goichi)
- [Multi-Protocol Support Guide](PROTOCOL_GUIDE.md) — per-protocol configuration,
  authentication details, and the production checklist.

## Contributing

Bug reports and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md)
for the build and review process, and [SECURITY.md](SECURITY.md) for reporting a
vulnerability privately.

## License

MIT — see [LICENSE](LICENSE).
