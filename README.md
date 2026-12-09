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
- **Unified middleware** — the same middleware chain (auth, logging, rate limiting, recovery, CORS, …) applies across protocols.
- **Unified JWT auth** — configure a signing secret or an identity provider's public key once and every protocol enforces it. Built on `github.com/golang-jwt/jwt/v5`, pinned to the algorithms of the configured key and requiring an expiry.
- **Secure by default** — panic recovery and security headers are installed for you, CORS allows no origins until you configure it, and errors never leak internals to clients.
- **Correct HTTP by default** — automatic `OPTIONS` (so CORS preflight works without extra routes), `405` with an `Allow` header, and `HEAD` served from the matching `GET`.
- **Reverse proxy, HTTP and TCP** — forward routes to upstream services, and proxy raw byte streams (Postgres, MySQL, Redis) with load balancing, health checks and stream inspection hooks.
- **Built-in API docs** — generate OpenAPI documentation from your routes.

## Install

```bash
go get github.com/goichi-dev/goichi
```

Requires Go 1.26 or later.

## Quick Start

```go
package main

import "github.com/goichi-dev/goichi"

func main() {
	app := goichi.New(goichi.Config{})

	app.GET("/hello/:name", func(c *goichi.Context) error {
		return c.JSON(map[string]string{
			"message": "Hello, " + c.Param("name"),
		})
	})

	app.Listen(":3000")
}
```

```bash
go run .
# GET http://localhost:3000/hello/world -> {"message":"Hello, world"}
```

## Routing

Paths support `:name` parameters and a trailing `*rest` catch-all. Static segments
take priority over parameters, which take priority over the catch-all.

By default a trailing slash is ignored and literal segments match without regard
to ASCII case — `/Users/42` reaches a `/users/:id` route. Parameter values always
keep their original casing. Both behaviours are configurable:

```go
app := goichi.New(goichi.Config{
	Routing: goichi.RoutingConfig{StrictSlash: true, CaseSensitive: true},
})
```

## Middleware

Middleware is a `func(goichi.Handler) goichi.Handler`. Register it globally, per
group, or per route:

```go
app.Use(middleware.Logger())

api := app.Group("/api", middleware.RateLimit(100, time.Minute))
api.GET("/users", listUsers, middleware.Cache(middleware.CacheConfig{TTL: 30 * time.Second}))
```

The route table is compiled once before the first request, so `Use` still applies
to routes that were declared before it.

## Authentication

One secret protects every protocol:

```go
app := goichi.New(goichi.Config{
	JWT: middleware.JWTConfig{Secret: os.Getenv("JWT_SECRET")},
})

app.GET("/public", handler).NoAuth() // opt out
```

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

## Reverse proxy

Forward a route to an upstream service. The proxy strips hop-by-hop headers,
chains `X-Forwarded-For` and reports the scheme the client actually used:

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

Set `WebSocket: true` to pass `Upgrade` requests straight through to the
upstream, connection and all.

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
app.POST("/login", func(c *goichi.Context) error {
	// ... check the credentials
	if err := c.SetCookie(goichi.Cookie{Name: "session", Value: token, MaxAge: 3600}); err != nil {
		return err
	}
	return c.NoContent()
})

app.GET("/me", func(c *goichi.Context) error {
	session := c.Cookie("session")
	if session == "" {
		return c.Unauthorized("not signed in")
	}
	// ... look the session up
	return c.NoContent()
})

app.POST("/logout", func(c *goichi.Context) error {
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

## Files

`SendFile` serves a file from a directory; the name can come straight from the
request, because it is opened through `os.Root` and cannot reach outside the
directory — not with `..`, an absolute path or a symbolic link:

```go
app.GET("/assets/*filepath", func(c *goichi.Context) error {
	return c.SendFile("./public", c.Param("filepath"))
})
```

Serve files that users uploaded with `Download`, which makes the browser save
the file instead of opening it. Served inline, an uploaded HTML or SVG file would
run as a page of your site:

```go
app.GET("/files/:id", func(c *goichi.Context) error {
	f := lookUpFile(c.Param("id")) // your storage
	return c.Download("./uploads", f.StoredName, f.OriginalName)
})
```

The download name may hold any characters, Thai included. Both answer
`If-Modified-Since`, `Range` and `HEAD` requests. `SendFS` and `DownloadFS` do
the same from an `fs.FS`, such as an `embed.FS`.

## Redirects

`Redirect` sends the client to a path on your own site, and refuses anything
that would leave it, so a destination taken from the request is safe to pass:

```go
app.POST("/login", func(c *goichi.Context) error {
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
app.GET("/orders/:id/events", func(c *goichi.Context) error {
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

## Testing

`App.Test` sends a request through the app — its middleware, router and
timeouts — without opening a port, so handlers can be tested with the standard
`testing` package:

```go
func TestPing(t *testing.T) {
	app := goichi.New(goichi.Config{})
	app.GET("/ping", func(c *goichi.Context) error {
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
