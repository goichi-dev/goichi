//go:build js && wasm

// Package workers serves a goichi Router as a Cloudflare Worker.
//
//	func main() {
//		r := workers.NewRouter()
//		r.GET("/hello/:name", hello)
//		workers.Serve(r)
//	}
//
// Build it with GOOS=js GOARCH=wasm next to the worker.mjs of this package and
// the wasm_exec.js of the Go distribution. A Worker cannot listen on a port, so
// goichi.New and what it starts have no use here.
//
// A program answers one request at a time. When it is done it may get another
// one, and requests that overlap get programs of their own, so main runs many
// times and what is kept in memory may or may not be there for the next request.
// Sessions, rate limits, caches and idempotency keys in memory therefore do not
// work in a Worker. Keep them in a store outside it, or count with RateLimiter.
package workers

import (
	"errors"
	"io"
	"log"
	"net"
	"net/netip"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall/js"
	"time"

	"github.com/goichi-dev/goichi"
	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/logtext"
	"github.com/goichi-dev/goichi/middleware"
	"github.com/valyala/fasthttp"
)

const (
	defaultMaxBody = 4 << 20
	streamChunk    = 32 << 10
)

var (
	uint8Array = js.Global().Get("Uint8Array")
	host       = js.Global().Get("goichi")
)

// Config holds the limits of Serve. The zero value is ready to use.
type Config struct {
	// MaxRequestBodySize is the largest body a request may have; a larger one
	// is answered 413 without reaching a handler. Zero means 4 MB. A Worker has
	// 128 MB of memory for all requests it runs at the same time.
	MaxRequestBodySize int
	// Scheduled runs for each cron trigger of the Worker, with its pattern and the
	// time it was due. Only Cloudflare can start it, no request can. An error or a
	// panic is logged and marks the run as failed; Cloudflare does not repeat it.
	Scheduled func(cron string, at time.Time) error
	// Queue runs for each message of the queues the Worker consumes, one after the
	// other. An error or a panic is logged and has that message alone delivered again, until
	// the max_retries of its queue. A message can arrive twice, so work that must not be
	// done twice has to look at its ID or at what it holds.
	Queue func(m *Message) error
}

// NewRouter returns a Router with panic recovery and security headers
// installed, as goichi.New has them.
func NewRouter() *goichi.Router {
	r := goichi.NewRouter(false, false)
	r.Use(middleware.Recover(), middleware.SecurityHeaders())
	return r
}

// Env returns a binding, variable or secret of the Worker by its name, and
// undefined when there is none.
func Env(name string) js.Value {
	return host.Get("env").Get(name)
}

// Serve answers the request of the Worker with r. It does not return.
func Serve(r *goichi.Router, configs ...Config) {
	var config Config
	if len(configs) > 0 {
		config = configs[0]
	}
	if config.MaxRequestBodySize <= 0 {
		config.MaxRequestBodySize = defaultMaxBody
	}
	r.Build()
	if host.Get("warming").Truthy() {
		r = warmRouter()
	}
	watchShutdown()
	atRest := 0
	settled := func() {
		if atRest == 0 {
			atRest = runtime.NumGoroutine()
		}
	}
	handle := js.FuncOf(func(_ js.Value, args []js.Value) any {
		settled()
		method, target, name, scheme, ip, head := args[0].String(), args[1].String(), args[2].String(), args[3].String(), args[4].String(), args[5].String()
		body, answer := fromJS(args[6]), args[7]
		go serve(r, method, target, name, scheme, ip, head, body, answer)
		return nil
	})
	clean := js.FuncOf(func(js.Value, []js.Value) any { return runtime.NumGoroutine() <= atRest })
	host.Call("ready", map[string]any{
		"handle":    handle,
		"clean":     clean,
		"maxBody":   config.MaxRequestBodySize,
		"waits":     js.FuncOf(func(js.Value, []js.Value) any { return len(tasks.queue) > 0 && !tasks.running }),
		"work":      js.FuncOf(func(js.Value, []js.Value) any { go tasks.run(); return nil }),
		"scheduled": js.FuncOf(func(_ js.Value, args []js.Value) any { settled(); go schedule(config.Scheduled, args); return nil }),
		"message":   js.FuncOf(func(_ js.Value, args []js.Value) any { settled(); go receive(config.Queue, args); return nil }),
	})
	select {}
}

// watchShutdown starts the goroutine that waits for the server to stop, which the
// first handler that uses its Context would start. It must not look like something
// that request left running.
func watchShutdown() {
	ctx := new(fasthttp.RequestCtx)
	ctx.Init(&fasthttp.Request{}, nil, nil)
	c := core.Context{RequestCtx: ctx}
	_ = c.Context().Done()
}

// warmRouter answers the request worker.mjs makes before the first real one. The
// routes of the app are not called.
func warmRouter() *goichi.Router {
	r := NewRouter()
	r.POST("/", func(c goichi.Context) error {
		var in struct {
			Name  string `json:"name" validate:"required,max=20"`
			Count int    `json:"count" validate:"min=1"`
		}
		if err := c.Bind(&in); err != nil {
			return err
		}
		return c.JSON(goichi.Map{"name": in.Name, "count": in.Count})
	})
	r.Build()
	return r
}

func serve(r *goichi.Router, method, target, name, scheme, ip, head string, body []byte, answer js.Value) {
	ctx := new(fasthttp.RequestCtx)
	ctx.Init(&fasthttp.Request{}, remoteAddr(ip), nil)
	h := &ctx.Request.Header
	h.SetMethod(method)
	h.SetRequestURI(target)
	for line := range strings.Lines(head) {
		key, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), ":")
		if !skipped(key) {
			h.Add(key, value)
		}
	}
	h.SetHost(name)
	h.Set("X-Forwarded-Proto", scheme)
	if body != nil {
		ctx.Request.SetBodyRaw(body)
	}
	tasks = afterwards{}
	route(r, ctx)
	send(ctx, answer)
	tasks.over = len(tasks.queue) == 0
}

// skipped are the headers that describe a connection the Worker does not have,
// and those serve sets from what the runtime says and not from the client.
func skipped(key string) bool {
	switch key {
	case "host", "content-length", "transfer-encoding", "connection", "upgrade", "x-forwarded-proto":
		return true
	}
	return false
}

func remoteAddr(ip string) net.Addr {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return nil
	}
	return net.TCPAddrFromAddrPort(netip.AddrPortFrom(addr, 0))
}

func route(r *goichi.Router, ctx *fasthttp.RequestCtx) {
	defer func() {
		if v := recover(); v != nil {
			log.Printf("[PANIC] %s %s: %v\n%s", ctx.Method(), logtext.Safe(ctx.Path()), logtext.Value(v), debug.Stack())
			ctx.Response.Reset()
			ctx.SetStatusCode(core.StatusInternalServerError)
			_ = core.WriteJSONError(ctx, "internal server error")
		}
	}()
	r.HandleRequest(ctx)
}

func send(ctx *fasthttp.RequestCtx, answer js.Value) {
	res := &ctx.Response
	if res.BodyStream() == nil && len(res.Body()) == 0 {
		res.Header.SetNoDefaultContentType(true)
	}
	var head strings.Builder
	for key, value := range res.Header.All() {
		switch string(key) {
		case "Content-Length", "Transfer-Encoding", "Connection", "Date", "Server":
			continue
		}
		head.Write(key)
		head.WriteByte(':')
		head.Write(value)
		head.WriteByte('\n')
	}
	if a, ok := res.BodyStream().(*asset); ok && a.reader.IsUndefined() {
		answer.Invoke(res.StatusCode(), head.String(), a.body)
		return
	}
	if stream := res.BodyStream(); stream != nil {
		read, stop := reader(res, stream)
		answer.Invoke(res.StatusCode(), head.String(), js.Null(), read, stop)
		return
	}
	answer.Invoke(res.StatusCode(), head.String(), bytesOf(res.Body()))
}

func fromJS(a js.Value) []byte {
	if !a.Truthy() {
		return nil
	}
	b := make([]byte, a.Get("length").Int())
	js.CopyBytesToGo(b, a)
	return b
}

func bytesOf(b []byte) js.Value {
	a := uint8Array.New(len(b))
	js.CopyBytesToJS(a, b)
	return a
}

// reader gives the two functions of a ReadableStream: read hands the next chunk
// to its argument, null at the end; stop ends a stream whose client has gone.
func reader(res *fasthttp.Response, stream io.Reader) (read, stop js.Func) {
	buf := make([]byte, streamChunk)
	end := func() {
		_ = res.CloseBodyStream()
		read.Release()
		stop.Release()
	}
	read = js.FuncOf(func(_ js.Value, args []js.Value) any {
		got := args[0]
		go func() {
			n, err := stream.Read(buf)
			for n == 0 && err == nil {
				n, err = stream.Read(buf)
			}
			if n > 0 {
				got.Invoke(bytesOf(buf[:n]))
				return
			}
			if !errors.Is(err, io.EOF) {
				log.Printf("[ERROR] response stream: %v", logtext.Value(err))
			}
			got.Invoke(js.Null())
			end()
		}()
		return nil
	})
	stop = js.FuncOf(func(js.Value, []js.Value) any {
		go end()
		return nil
	})
	return read, stop
}
