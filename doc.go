// Package goichi is a multi-protocol web API framework for Go.
//
// A single App can serve REST, WebSocket, GraphQL, gRPC, ConnectRPC, MQTT and
// MCP, optionally multiplexed onto one TCP port, behind one middleware chain and
// one JWT configuration.
//
// # Getting started
//
//	type Hello struct {
//		Name string `param:"name"`
//	}
//
//	app := goichi.New()
//
//	goichi.Get(app, "/hello/:name", func(c goichi.Context, in Hello) (map[string]string, error) {
//		return map[string]string{"message": "Hello, " + in.Name}, nil
//	})
//
//	app.Listen(":3000")
//
// [Get], [Post], [Put], [Patch] and [Delete] bind and validate the request into
// the handler's input and send its result; a handler that writes the answer
// itself, such as a stream, is added with App.GET and the other methods.
//
// # Routing
//
// Paths may contain ":name" parameters and a trailing "*rest" catch-all. Static
// segments win over parameters, which win over the catch-all, which also
// matches an empty rest ("/files/*path" answers "/files/"). A parameter takes its
// whole segment; the syntax of other routers for optional, typed or several
// parameters (":id?", ":id<int>", ":a-:b") panics at registration. By default the
// router ignores a trailing slash and matches literal segments without regard to
// ASCII case; see [RoutingConfig]. Parameter values always keep their original
// casing.
//
// Requests to a known path with an unregistered method receive 405 together with
// an Allow header, and OPTIONS is answered automatically, so CORS preflight works
// without declaring OPTIONS routes.
//
// # Middleware
//
// Middleware is a func(Handler) Handler. Register it globally with App.Use, per
// group, or per route. The route table is compiled once before the first request,
// so Use may be called after the routes it should wrap have been declared.
//
// [middleware.Recover] and [middleware.SecurityHeaders] are installed by default:
// fasthttp does not recover panics on its own, and an escaping panic would take
// down the process rather than the request. ServerConfig.DisableSecurityHeaders
// leaves the second one out.
//
// # Authentication
//
// Setting Config.JWT.Secret, or public keys in Config.JWT.PublicKey, Keys or JWKSURL,
// enables the same token verification for every protocol at once. Individual routes opt out with Route.NoAuth; the built-in
// docs, favicon and health endpoints already do. MustEnv reads a secret from the
// environment and panics when it is missing.
//
// # Protocols
//
// Protocol servers are registered with App.RegisterProtocol and started with the
// app. With Config.Server.EnablePortMultiplexing the HTTP-based protocols share
// the main port, including MCP's Streamable HTTP transport (mcp.HTTPServer), which
// AI clients such as Claude Code connect to by URL, and so do gRPC and MQTT. The
// raw-TCP MCP server (mcp.MCPServer) always listens on its own port.
//
// # Reverse proxying
//
// The proxy subpackage forwards routes to upstream services over HTTP, with
// load balancing, health checks and WebSocket passthrough, and also provides a
// layer-4 TCP proxy for byte-stream services such as Postgres or Redis. The TCP
// proxy is itself a protocol server, so it starts and stops with the app.
package goichi
