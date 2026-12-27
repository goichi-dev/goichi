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

- **Every request runs in a program of its own.** `main` runs again for each one, which takes a few
  milliseconds of CPU, and nothing in memory is there for the next request. `RateLimit`, `Session`,
  `Cache` and `Idempotency` with their default store in memory therefore do nothing: a rate limit
  never reaches its limit. Use the rate limiting rules of Cloudflare, or a store outside the Worker.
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

A REST app is about 2.6 MB gzipped, and the free plan takes 3 MB. Measure with
`gzip -9c build/app.wasm | wc -c`.
