# Goichi Multi-Protocol Support - Guide

Goichi supports WebSocket, GraphQL, gRPC, MQTT and MCP (5 protocols), plus a TCP
reverse proxy that fronts any byte-stream service. This guide covers quick-start,
configuration examples, and production recommendations.

---

## Protocols Overview

| Protocol | Typical Port | Use Case |
|----------|--------------|----------|
| WebSocket | 8080 | Real-time bidirectional communication |
| GraphQL | 8081 | Flexible queries and mutations (no subscriptions) |
| gRPC | 8082 | High-performance RPC using HTTP/2 and protobuf |
| MQTT | 1883 | Lightweight IoT pub/sub broker |
| MCP | 8093 (HTTP), 8083 (raw TCP) | AI tool/context protocol for agents |
| TCP proxy | any | Layer-4 reverse proxy for Postgres, MySQL, Redis, SMTP |

---

## Quick Start

A runnable server that starts every protocol from a single process is maintained
in [goichi-dev/goichi-examples](https://github.com/goichi-dev/goichi-examples),
alongside one example per protocol.

It serves REST, gRPC, ConnectRPC, GraphQL, MQTT and WebSocket on one multiplexed
port (`127.0.0.1:8080`), with MCP on `:8085`. Open
http://127.0.0.1:8080/docs for the generated API documentation.

---

## Security & Behavior Defaults

- `goichi.New(goichi.Config{})` installs the Recover and SecurityHeaders middleware by default. SecurityHeaders sets X-Frame-Options, X-Content-Type-Options and Referrer-Policy on every response, HSTS over HTTPS (a TLS connection, or `X-Forwarded-Proto: https` from a proxy that terminated TLS), and CSP on `text/html` responses that do not set their own; `ServerConfig.DisableSecurityHeaders` leaves it out. Recover is not optional in practice: fasthttp does not recover panics itself, so without it a panic in any handler terminates the whole process.
- JWT auth uses the official `github.com/golang-jwt/jwt/v5` library. Verification is pinned to HMAC (HS256/384/512) with `Secret`, or to the algorithms of the configured public key (RS/PS for RSA, ES256/384/512 by curve, EdDSA for Ed25519) with `PublicKey`, `Keys` or the key set at `JWKSURL`, and a valid `exp` claim is required. The `EncodeJWT` / `EncodeJWTWithTTL` / `DecodeJWT` helpers are available for convenience; `EncodeJWT` adds a one-hour `exp` when the claims do not carry one.
- CORS is conservative by default: `AllowOrigins` is empty, so you must set explicit allowed origins for browser clients. A `Vary: Origin` header is always emitted.
- The cache middleware neither stores nor answers from the cache a request that carries an Authorization or Cookie header, or that JWT, KeyAuth or BasicAuth let in, so per-user data is never served from a shared cache. Authentication of your own must call `Context.SetPrivate`.
- The recover middleware logs panics with a stack trace server-side but returns a generic "internal server error" to clients — no stack trace is exposed. Router and protocol error paths behave the same way: a generic message to the client, the real error logged server-side. Two messages are sent as you wrote them: that of a `goichi.HTTPError`, and the error an MCP tool or prompt returns, which is meant for the model. Do not return a raw database error from a tool.
- The gRPC server recovers panics itself, in handlers and in interceptors: the call fails with `INTERNAL` "internal server error" and the panic is logged with its stack. Interceptors added with `GRPCServer.UseUnary` / `UseStream` run after recovery and the unified JWT check, and see a handler's panic as that `INTERNAL` error, so logs and traces record it. gRPC lives only in `protocol/grpc`, so an app that does not import it does not link gRPC.
- The router answers `OPTIONS` automatically and returns `405` with an `Allow` header for a known path used with the wrong method, so CORS preflight works without declaring `OPTIONS` routes. `HEAD` is served from the matching `GET` route with the body stripped.
- The unified JWT chain skips the generated docs, `/favicon.ico` and the health endpoint; mark any other public route with `.NoAuth()`.
- MCP has two transports over the same tools. `mcp.HTTPServer` speaks Streamable HTTP at one path (default `/mcp`) and is mounted on the main port with `EnablePortMultiplexing`; clients such as Claude Code connect to it by URL. `mcp.MCPServer` speaks JSON-RPC over a raw TCP socket: it always listens on its own port, has no URL path and cannot be reached with `curl`.
- The app exposes protocol registry helpers: `RegisterProtocol`, `GetProtocols`, `StartProtocols`, `StartAllProtocols` and `StopAllProtocols`. `Listen` starts and stops the registered protocols itself.
- The TCP proxy (`proxy.NewTCPProxy`) is a protocol server like any other: register it with `RegisterProtocol` and it starts and stops with the app. It forwards bytes and does not parse them, so it carries no JWT enforcement of its own — authentication stays with the upstream service, and `OnConnect` is the place for connection-level policy such as an IP allow-list.

### Unified authentication across protocols

Configure a JWT secret or public key once via `SetJWTAuth` / `Config.JWT`, and every protocol enforces it:

- **WebSocket** — the JWT is validated on the upgrade request (per `TokenLookup`; use `query:token` for browsers). `AllowedOrigins` defends against Cross-Site WebSocket Hijacking (same-origin by default), and `MaxConnections` is enforced.
- **GraphQL** — queries require a valid JWT. The playground and schema introspection are **disabled by default** (`EnablePlayground` / `EnableIntrospection`). `MaxComplexity` limits expensive/nested queries.
- **gRPC / ConnectRPC** — validated via interceptor / HTTP middleware, always from the `authorization` metadata or header, whatever `TokenLookup` says. `MaxConcurrentStreams`, message sizes and keepalive apply to `GRPCServer` only; limit a Connect service with the options of its handler, such as `connect.WithReadMaxBytes`.
- **MQTT** — a single auth hook governs CONNECT: with a secret set, the CONNECT password must be a valid JWT. Without one the broker accepts anonymous clients only from the same machine; `AllowAnonymous` accepts them from anywhere, and `AuthEnabled` refuses every client.
- **MCP** — over HTTP every request carries the token (per `TokenLookup`); over raw TCP clients authenticate in the `initialize` call (`params.token`), and all other methods are rejected until then. Without a secret or `RequireAuth` only clients on the same machine are served, unless `AllowAnonymous` is set. Requests are size-capped (`MaxRequestBytes`) and idle-timeout bounded.

"Same machine" means a loopback peer address (`127.0.0.0/8`, `::1`). A proxy or port forwarder on the host makes every client look local, so behind one, configure auth rather than rely on this.
- **TCP proxy** — not covered by unified auth: it is a byte pipe, and the upstream service (Postgres, Redis, …) performs its own authentication. Use `OnConnect` to reject a connection before an upstream is dialled.

### Built-in TLS

Each protocol config (and `ServerConfig`) accepts `TLSCertFile` / `TLSKeyFile`. When both are set, the protocol serves over TLS (https / wss / grpcs / mqtts) directly; you can also terminate TLS upstream instead.

---

## Production Checklist (recommended)

- [ ] TLS/SSL: Terminate TLS (or enable on servers) for WebSocket (wss), gRPC (TLS) and MQTT (TLS).
- [ ] Configure CORS with explicit allowed origins; avoid wildcard "*" in production.
- [ ] Provide a strong JWT secret or a public key, and read it with `goichi.MustEnv`: a `Config.JWT` with only an empty `Secret` leaves auth off, and the app refuses to start only when another field is set or a route is marked `NoAuth()`. With `SetJWTAuth` and no key it never starts.
- [ ] With keys of an identity provider (`JWKSURL`, `PublicKey`), set `Audience` and `Issuer`, read with `goichi.MustEnv` when they come from the environment: an empty one is not checked, and tokens the provider signed for other applications are accepted.
- [ ] Enable rate-limiting and request body limits.
- [ ] Ensure secure logging (do not log Authorization or PII).
- [ ] Behind a load balancer or reverse proxy, list it in `ServerConfig.TrustedProxies` (and set `ProxyHeader` when it does not send `X-Forwarded-For`), or every client shares one rate limit.
- [ ] Review cache rules to avoid caching authenticated responses.
- [ ] Add monitoring and health-check endpoints.
- [ ] For a TCP proxy in front of a database, set `MaxConnections` and `IdleTimeout` so a client cannot exhaust the upstream's connection slots, and enable `HealthCheck` so a failed replica leaves the pool.
- [ ] Do not expose a TCP proxy to an untrusted network on the assumption that the proxy authenticates: it does not. Restrict it at the network layer or in `OnConnect`.

---

For code examples and protocol-specific configuration, see the `protocol/*` subpackages in the repository.
