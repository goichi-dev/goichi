# goichi on Cloudflare Workers

The package `workers` serves a `Router` as a Worker, compiled to WebAssembly by the Go toolchain.

**Starting a new Worker? Look at [goichi-rs](https://github.com/goichi-dev/goichi-rs/blob/master/docs/workers.md) first.** Starting a Go program takes more
CPU than the 10 ms the free plan allows for a request. In Rust a small JSON API with two queries to D1 took 2 ms for the median
request and 7 ms at most, in 24 requests on Cloudflare. It is experimental (`0.0.x`) and has the same routes, middleware and
Worker functions. Use this package when the code is in Go already, on the paid plan or where a request lost now and then does no harm.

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
cp -f "$(go list -m -f '{{.Dir}}' github.com/goichi-dev/goichi)/workers/worker.mjs" build/
cp -f "$(go env GOROOT)/lib/wasm/wasm_exec.js" build/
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
  work: a rate limit never counts all requests. Use `workers.RateLimiter`, the rate limiting rules of Cloudflare, or a store outside the
  Worker. Keep nothing of one client in a package variable.
- A program that still has a goroutine or a timer of its last request, or that streamed its answer or grew over
  32 MB, gets no other request, and the programs that wait for one hold 64 MB together at most. What it still wanted to do is lost: finish the work before the handler returns, or give it to
  `workers.WaitUntil`.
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
- The WebSocket handlers of goichi, gRPC, MQTT and everything else that listens on a port or takes over a connection do
  not work. Streams and server-sent events do, and `workers.Hub` sends to browsers over WebSockets.
- **An open stream holds its program**, some 10 MB of the 128 MB a Worker has, so a dozen server-sent event streams fill it
  and one client can open them. Use `workers.Hub` for what stays open, and streams for answers that end.
- A body has 60 seconds to arrive and takes no program until it is there. A slower one is answered 408.
- Variables, secrets and bindings come from `workers.Env`.

## What a Worker has and a server does not

### Work after the answer

```go
r.POST("/orders/:id/cancel", func(c goichi.Context) error {
	id := c.Param("id")
	if err := cancel(c.Context(), id); err != nil {
		return err
	}
	workers.WaitUntil(c, func() {
		if err := notify(context.Background(), id); err != nil {
			log.Print("notify: ", err)
		}
	})
	return c.JSON(goichi.Map{"ok": true})
})
```

The client does not wait for it. Copy what the work needs out of `c` first: `c` is empty by then, and its `Context`
has ended. Cloudflare allows it 30 seconds after the answer, and may end it without a word.

### Cron triggers

```go
workers.Serve(r, workers.Config{
	Scheduled: func(cron string, at time.Time) error {
		return sendReminders(context.Background(), at)
	},
})
```

```toml
[triggers]
crons = ["*/15 * * * *"]
```

`cron` is the pattern that was due, for a Worker with several. An error or a panic is logged and marks the run as failed.
No request reaches it on Cloudflare. `wrangler dev` runs it for
`curl "http://localhost:8787/cdn-cgi/handler/scheduled?cron=*/15+*+*+*+*"`, which has to come with a local `Host`.

### Rate limits

```go
r.Use(workers.RateLimiter(workers.RateLimiterConfig{Binding: "RL_API"}))
```

```toml
[[ratelimits]]
name = "RL_API"
namespace_id = "1001"
simple = { limit = 240, period = 60 }
```

Clients are told apart by address, IPv6 ones by their `/64`; `Key` names them otherwise. Cloudflare counts in each location
for itself, so this stops floods and is no exact budget: count logins in a database. A binding that is missing answers
500, one that fails lets the request through.

### Static files and single page apps

```go
r.NotFound = func(c goichi.Context) error {
	if strings.HasPrefix(c.Path(), "/api/") {
		return &goichi.HTTPError{Status: 404, Message: "not found"}
	}
	return workers.Assets(c, "ASSETS")
}
```

```toml
[assets]
directory = "dist"
binding = "ASSETS"
not_found_handling = "single-page-application"
run_worker_first = true
```

The answer keeps the status, headers and body of the binding and gets the headers of your middleware. A method other than
`GET` and `HEAD` is answered 404. A file does not
pass through the memory of the program. With `run_worker_first = ["/api/*"]` Cloudflare sends the other files itself, which costs
no request, but then without your middleware.

### Files in R2

```go
var images = workers.NewBucket("IMAGES")

r.PUT("/images/:name", func(c goichi.Context) error {
	kind := c.Header("Content-Type")
	if kind != "image/jpeg" && kind != "image/png" {
		return &goichi.HTTPError{Status: 400, Message: "send a JPEG or a PNG"}
	}
	key := "images/" + userID(c) + "/" + c.Param("name")
	if err := images.Put(key, c.Body(), kind); err != nil {
		return err
	}
	return c.NoContent()
}, signedIn)

r.GET("/images/:user/:name", func(c goichi.Context) error {
	if err := images.Send(c, "images/"+c.Param("user")+"/"+c.Param("name")); err != nil {
		return err
	}
	c.SetHeader("Cache-Control", "public, max-age=86400")
	return nil
})
```

```toml
[[r2_buckets]]
binding = "IMAGES"
bucket_name = "my-images"
```

`Put` writes over what is there, so keep the files of one user under a name that no other can choose, here `userID` of your login.
`Send` answers 404 without an object and 304 when the client has it already, and the file does not pass through the memory of the
program. All but PDF files get `Content-Security-Policy: sandbox`, so that HTML or SVG somebody uploaded runs no scripts on your
site; set the header again after `Send` for pages of your own. `Get` reads up to 32 MiB into memory, `Delete` takes any number of
keys. Lists, parts of an object and uploads in parts are methods of `workers.Env("IMAGES")`.

### Messages to browsers

`workers.Hub` keeps WebSockets open and sends to them from any request, cron run or queue:

```go
var shop = workers.NewHub("HUB", "shop")

r.GET("/live", func(c goichi.Context) error {
	user, err := signedIn(c)
	if err != nil {
		return err
	}
	return shop.Connect(c, workers.Connection{
		Tags:  []string{"staff", "user-" + user.ID},
		Until: user.Expires,
	})
})

r.POST("/orders", func(c goichi.Context) error {
	// ...
	if _, err := shop.Send([]string{"staff"}, goichi.Map{"event": "order", "id": id}); err != nil {
		return err
	}
	return c.NoContent()
})
```

```toml
[[durable_objects.bindings]]
name = "HUB"
class_name = "GoichiHub"

[[migrations]]
tag = "v1"
new_sqlite_classes = ["GoichiHub"]
```

A room is one Durable Object that all of its messages go through. It sleeps while nothing is sent, with its
connections open. Browsers reach a room by the route you give them only: check who asks before `Connect`, and take the
tags from what you know about the user, not from the request. A page of any site can open a WebSocket with the cookies of
yours, so only pages of the request's own host may connect unless you list others.

What a browser sends is dropped, but for the text `ping`, which the room answers `pong` without waking up. A browser that
was away has missed what was sent meanwhile, so load the state again after every connect. A connection that has expired
gets no message and is closed with the code `4001` when the next one would be sent on it; one that `Disconnect` closes gets
the same code.

A room does not count the connections of a user, and each text a browser sends other than `ping` wakes it: put
`workers.RateLimiter` before `Connect`, with the user as its key.

### Queues

```go
type Mail struct {
	To    string `json:"to"`
	Order int64  `json:"order"`
}

var mails = workers.NewQueue[Mail]("MAILS")

r.POST("/orders", func(c goichi.Context) error {
	// ...
	return mails.Send(Mail{To: order.Email, Order: order.ID})
})

workers.Serve(r, workers.Config{
	Queue: func(m *workers.Message) error {
		var mail Mail
		if err := m.Bind(&mail); err != nil {
			return err
		}
		return send(context.Background(), mail)
	},
})
```

```toml
[[queues.producers]]
binding = "MAILS"
queue = "my-mails"

[[queues.consumers]]
queue = "my-mails"
max_retries = 3
dead_letter_queue = "my-lost-mails"
```

Messages are worked through one after the other. An error or a panic has that message alone delivered again, up to `max_retries`
times, after which it goes to the dead letter queue, or is gone without one. A message can arrive twice, so work that must not be done
twice has to look at the message. `Message.Queue` tells several queues apart.

A message is JSON of up to 127,900 bytes. Its integers must fit a number of JavaScript, up to 2^53: `Send` refuses larger
ones, which would arrive changed. Send those as strings.

### Calls to other servers

Package `httpclient` opens connections itself and does not work in a Worker. `workers.Client` has its rules on the
`fetch` of the runtime:

```go
var line = workers.NewClient(workers.ClientConfig{
	AllowHosts: []string{"api.line.me"},
	Timeout:    5 * time.Second,
})

res, err := line.Do(ctx, &workers.Request{
	Method: "POST",
	URL:    "https://api.line.me/v2/bot/message/push",
	Header: map[string]string{"Authorization": "Bearer " + token},
	JSON:   message,
})
if err != nil {
	return err
}
if !res.OK() {
	return fmt.Errorf("line: %d", res.Status)
}
```

A request ends after 30 seconds, an answer may have 10 MiB unpacked, and a redirect is returned unless `MaxRedirects` is
set. An address in a URL that is not public is refused, in any way of writing it. A Worker cannot see the address a name leads to. Set
`AllowHosts` when a client has a say in the URL, or at least the compatibility flag `global_fetch_strictly_public`, and keep in mind that in
`wrangler dev` a name may lead to your machine. The client needs a `compatibility_date` of 2024-11-11 or later.

#### An API that takes minutes

An API that thinks for minutes needs a longer timeout and a place to wait. A cron run and a queue consumer have 15 minutes, a
request has the time its client stays, and waiting costs no CPU. This asks Claude from a queue:

```go
var claude = workers.NewClient(workers.ClientConfig{
	AllowHosts: []string{"api.anthropic.com"},
	Timeout:    10 * time.Minute,
})

func ask(question string) (string, error) {
	res, err := claude.Do(context.Background(), &workers.Request{
		Method: "POST",
		URL:    "https://api.anthropic.com/v1/messages",
		Header: map[string]string{
			"x-api-key":         workers.Env("ANTHROPIC_KEY").String(),
			"anthropic-version": "2026-10-21",
		},
		JSON: goichi.Map{
			"model":      "claude-opus-5-6",
			"max_tokens": 16000,
			"messages":   []goichi.Map{{"role": "user", "content": question}},
		},
	})
	if err != nil {
		return "", err
	}
	if !res.OK() {
		return "", fmt.Errorf("claude: %d: %.200s", res.Status, res.Body)
	}
	var answer struct {
		StopReason string `json:"stop_reason"`
		Content    []struct{ Type, Text string }
	}
	if err := res.JSON(&answer); err != nil {
		return "", err
	}
	if answer.StopReason != "end_turn" {
		return "", fmt.Errorf("claude stopped: %s", answer.StopReason)
	}
	var text strings.Builder
	for _, block := range answer.Content {
		if block.Type == "text" {
			text.WriteString(block.Text)
		}
	}
	return text.String(), nil
}
```

`429` and `5xx` are worth another try, which the queue gives when its consumer returns an error; the other `4xx` fail the same way again. A
file goes to `POST /v1/files` as `multipart/form-data` with the part `file`, and `DELETE /v1/files/:id` removes it. Keep the key
in a secret (`wrangler secret put ANTHROPIC_KEY`) and out of what you log.

### Push notifications

Package `webpush` works in a Worker as on a server, see the [README](../README.md#push-notifications). A message takes
some 3 ms of CPU, so send to many subscribers from a queue. The Worker needs the `compatibility_date` of the client above.

A Worker does not see which address a name leads to, so an endpoint under a name of your own network is called, if the Worker can
reach it. Name the push services you take in `AllowHosts`, or set the compatibility flag `global_fetch_strictly_public`.

### Passwords

```go
salt := make([]byte, 16)
rand.Read(salt)
hash, err := workers.PBKDF2([]byte(password), salt, 100_000)

ok, err := workers.VerifyPBKDF2([]byte(password), salt, 100_000, hash)
```

The runtime computes PBKDF2-HMAC-SHA-256 itself. Cloudflare refuses more than 100,000 iterations and `wrangler dev` does not, so
goichi refuses them in both. That is less than the 600,000 OWASP recommends for this hash: ask for long passwords, limit the
rate of logins, and run the password through HMAC with a secret of the Worker first, so that a stolen database alone is no use.

## CPU time and size

Starting a program takes far more CPU than an answer. Measured on Cloudflare in December 2026 with a small JSON
API: 12 to 42 ms for a request that starts a program, 1 to 3 ms for one that a finished program answers. The first
request in a data center and those that overlap start one, and Cloudflare decides how long a program is kept. The free
plan allows 10 ms per request, so an app that may not fail needs the paid plan or a server.
Read `cpuTime` in `wrangler tail --format json` for yours; `wrangler dev` does not show it.

In a program that runs already, a file from R2 took 2 to 4 ms whatever its size, reading the body of a request 1 ms up to
100 KB, 3 ms for 1 MB and 13 ms for 4 MB, and a push notification some 3 ms for each subscriber. A queue hands over up to ten messages in one
event, and their CPU counts together: set `max_batch_size` for work that takes several milliseconds.

A REST app is about 2.6 MB gzipped, and the free plan takes 3 MB. Measure with
`gzip -9c build/app.wasm | wc -c`.

A smaller program also starts faster. Go 1.27 can leave out the second version of its JSON package, which takes about
240 KB off the gzipped size: `GOEXPERIMENT=nojsonv2 GOOS=js GOARCH=wasm go build ...`. It is a switch for the time of
the change, and a later Go may drop it.

### What fits in 3 MB

Libraries take the room, not routes or data. Measured in December 2026 on a small API with goichi-orm and D1, built
with `nojsonv2`, which starts at 2.64 MB:

| Added | Gzipped |
|---|---|
| a table with five routes: search, read, add, change, delete | 16 KB |
| everything of "What a Worker has and a server does not" | 50 KB |
| `html/template` | 0.23 MB |
| calls to another API with `net/http` | 1.04 MB, over the limit |

That is room for about 20 such tables. It suits a small tool or an API few people use at once; for many users at the
same moment, or an app that needs larger libraries, take the paid plan (10 MB) or a server.

## A database: Cloudflare D1

[goichi-orm](https://github.com/goichi-dev/goichi-orm) reads and writes D1 through the driver of
[workers-go](https://github.com/syumai/workers-go), which looks for the bindings in the global `context`. Two small files
next to `wrangler.toml` give it that, with `main = "entry.mjs"`:

```js
// d1.mjs
import { env } from "cloudflare:workers";
globalThis.context = { env };
```

```js
// entry.mjs: the order matters
import "./d1.mjs";
export { default, GoichiHub } from "./build/worker.mjs";
```

`GoichiHub` is the class of [`workers.NewHub`](#messages-to-browsers); Cloudflare looks for it in the file `main` names.

`main` opens the database once for each program, which does not wait for it:

```go
import (
	orm "github.com/goichi-dev/goichi-orm"
	"github.com/goichi-dev/goichi-orm/d1js"
	_ "github.com/syumai/workers-go/cloudflare/d1"
)

db, err := orm.Open(context.Background(), "d1", "DB", orm.D1,
	orm.D1Batch(d1js.Batch(workers.Env("DB"))),
)
```

The program is then close to the 3 MB of the free plan, 2.8 MB gzipped with a small API. Reading 50 rows took 3 to 10 ms of CPU in a
finished program and 16 to 79 ms with the start of one, measured in December 2026. The `worker-d1` example of
[goichi-examples](https://github.com/goichi-dev/goichi-examples) is such an app, with its tests.
