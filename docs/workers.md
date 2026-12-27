# goichi on Cloudflare Workers

The package `workers` serves a `Router` as a Worker, compiled to WebAssembly by the Go toolchain.

```go
//go:build js && wasm

package main

import (
	"github.com/goichi-dev/goichi"
	"github.com/goichi-dev/goichi/workers"
)

func main() {
	r := workers.NewRouter()
	r.GET("/hello/:name", func(c goichi.Context) error {
		return c.JSON(goichi.Map{"hi": c.Param("name")})
	})
	workers.Serve(r)
}
```

Build it into one directory with the JavaScript side of the package and the `wasm_exec.js` of the
Go version that compiles it:

```sh
mkdir -p build
GOOS=js GOARCH=wasm go build -trimpath -ldflags "-s -w" -o build/app.wasm .
cp "$(go list -m -f '{{.Dir}}' github.com/goichi-dev/goichi)/workers/worker.mjs" build/
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" build/
npx wrangler dev
```

`wrangler.toml` names the entry point:

```toml
name = "my-worker"
main = "build/worker.mjs"
compatibility_date = "2026-09-01"
```

## What is different in a Worker

- **A program answers one request at a time, and may answer another one after it.** Requests that overlap get a
  program each, and `main` runs again for each program. What is kept in memory may or may not be there for the
  next request, so `RateLimit`, `Session`, `Cache` and `Idempotency` with their default store in memory do not
  work: a rate limit never counts all requests. Use the rate limiting rules of Cloudflare, or a store outside the
  Worker. Keep nothing of one client in a package variable.
- A program that still has a goroutine or a timer of its last request, or that streamed its answer or grew over
  32 MB, gets no other request. What it still wanted to do is lost: finish the work before the handler returns.
- `main` also runs once while the Worker starts, for no request, so that the first one finds the code compiled.
  Nothing outside the Worker can be reached at that moment: `main` should read settings and add routes.
- `workers.NewRouter` installs `Recover` and `SecurityHeaders`, like `goichi.New`. `goichi.New` starts a
  server and has no use here.
- `Context.ClientIP` is the address in `CF-Connecting-IP`, which Cloudflare sets itself, and
  `Context.IsHTTPS` follows the URL of the request. `X-Forwarded-For` and `X-Forwarded-Proto` from the
  client are not believed.
- A body may have 4 MB. Set `workers.Config.MaxRequestBodySize` for another limit; a Worker has 128 MB of
  memory for all requests it runs at the same time.
- JSON may nest 1,000 deep, and `Bind` answers 400 to more: the stack of a Worker is small. A program that runs out of
  it, or that a panic in a goroutine ends, answers 500 and takes no other request with it. The reason is in the log.
- A header sent twice arrives as one, its values joined by a comma, where a server reads the first.
- WebSocket, gRPC, MQTT and everything else that listens on a port or takes over a connection does
  not work. Streams and server-sent events do.
- Variables, secrets and bindings come from `workers.Env`.

## CPU time and size

Starting a program takes far more CPU than an answer. Measured on Cloudflare in December 2026 with a small JSON
API: 12 to 42 ms for a request that starts a program, 1 to 3 ms for one that a finished program answers. The first
request in a data center and those that overlap start one, and Cloudflare decides how long a program is kept. The free
plan allows 10 ms per request, so an app that may not fail needs the paid plan or a server.
Read `cpuTime` in `wrangler tail --format json` for yours; `wrangler dev` does not show it.

A REST app is about 2.6 MB gzipped, and the free plan takes 3 MB. Measure with
`gzip -9c build/app.wasm | wc -c`.
