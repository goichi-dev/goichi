package goichi

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"runtime/debug"
	"sync"

	"github.com/goichi-dev/goichi/internal/detached"
	"github.com/goichi-dev/goichi/internal/logtext"
	"github.com/valyala/fasthttp"
	"github.com/valyala/fasthttp/fasthttpadaptor"
)

// WrapHTTP serves a net/http handler on a goichi route, behind the route's
// middleware: a gqlgen server, http.FileServer, a handler from another library.
//
//	app.POST("/graphql", goichi.WrapHTTP(gqlServer), middleware.JWT(jwtConfig))
//	app.GET("/static/*", goichi.WrapHTTP(http.StripPrefix("/static", http.FileServer(dir))))
//
// The request carries the route's parameters as path values (r.PathValue) and
// Context.Context as its context, so a deadline set by middleware.Timeout ends
// it. r.URL.Path is the path goichi routed on and its middleware saw: decoded,
// with dot segments and repeated slashes removed, so the handler cannot reach
// another path than the one they checked. r.RemoteAddr is the address of the
// connection; Context.ClientIP knows about trusted proxies and is the one to use
// for decisions.
//
// A header set by middleware in front of the route, such as SecurityHeaders or
// CORS, stays unless the handler sets the same one. A panic is logged and
// answered 500, as in any goichi handler. Streaming (http.Flusher) and
// WebSocket (http.Hijacker) work, but not behind middleware.Timeout, which
// buffers the answer: there the handler gets a writer without them.
//
// The request body is read whole before the handler runs, within
// ServerConfig.MaxRequestBodySize. Converting each request costs a few
// microseconds and some allocations, so write hot routes as goichi handlers.
func WrapHTTP(h http.Handler) Handler {
	return func(c *Context) error {
		ctx := c.RequestCtx
		if aside := setAside(&ctx.Response.Header); aside != nil {
			defer putBack(&ctx.Response.Header, aside)
		}
		fasthttpadaptor.NewFastHTTPHandler(netHTTPRequest{h: h, c: c, buffered: detached.Is(c.Context())})(ctx)
		return nil
	}
}

var asidePool = sync.Pool{New: func() any { return new(fasthttp.ResponseHeader) }}

type netHTTPRequest struct {
	h        http.Handler
	c        *Context
	buffered bool
}

type bufferedWriter struct{ http.ResponseWriter }

type netWriter struct {
	http.ResponseWriter
	status  int
	flushed bool
}

func (w *netWriter) WriteHeader(code int) {
	if w.status == 0 && (code >= 200 || code == http.StatusSwitchingProtocols) {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *netWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func (w *netWriter) Flush() {
	w.flushed = true
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *netWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("goichi: the connection cannot be hijacked")
	}
	conn, rw, err := hj.Hijack()
	if err != nil || w.status == 0 || w.flushed {
		return conn, rw, err
	}
	var head bytes.Buffer
	fmt.Fprintf(&head, "HTTP/1.1 %d %s\r\n", w.status, http.StatusText(w.status))
	_ = w.Header().Write(&head)
	head.WriteString("\r\n")
	if _, err := conn.Write(head.Bytes()); err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return conn, rw, nil
}

func (w *netWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type handlerPanicked struct{}

func (handlerPanicked) String() string { return "see the [PANIC] line logged before" }

func (n netHTTPRequest) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c := n.c
	if ctx := c.Context(); ctx != c.RequestCtx {
		r = r.WithContext(ctx)
	}
	if p := c.RequestCtx.Path(); string(p) != r.URL.Path || r.URL.RawPath != "" {
		r.URL.Path, r.URL.RawPath = string(p), ""
	}
	for _, p := range c.Params {
		if p.Key != "" {
			r.SetPathValue(p.Key, p.Value)
		}
	}
	if n.buffered {
		w = bufferedWriter{w}
	} else {
		w = &netWriter{ResponseWriter: w}
	}
	method, path := r.Method, r.URL.Path
	defer func() {
		if v := recover(); v != nil {
			if v == http.ErrAbortHandler {
				panic(v)
			}
			log.Printf("[PANIC] %s %s: %v\n%s", method, logtext.Safe(path), logtext.Value(v), debug.Stack())
			panic(handlerPanicked{})
		}
	}()
	n.h.ServeHTTP(w, r)
}

func ownHeader(key []byte) bool {
	switch string(key) {
	case fasthttp.HeaderSetCookie, fasthttp.HeaderContentType, fasthttp.HeaderContentLength,
		fasthttp.HeaderServer, fasthttp.HeaderDate, fasthttp.HeaderConnection, fasthttp.HeaderTransferEncoding:
		return false
	}
	return true
}

func setAside(h *fasthttp.ResponseHeader) *fasthttp.ResponseHeader {
	aside := asidePool.Get().(*fasthttp.ResponseHeader)
	h.CopyTo(aside)
	n := 0
	for k := range aside.All() {
		if ownHeader(k) {
			h.DelBytes(k)
			n++
		}
	}
	if n == 0 {
		aside.Reset()
		asidePool.Put(aside)
		return nil
	}
	return aside
}

func putBack(h, aside *fasthttp.ResponseHeader) {
	var small [32]bool
	set := small[:0]
	for k := range aside.All() {
		set = append(set, ownHeader(k) && h.PeekBytes(k) != nil)
	}
	i := 0
	for k, v := range aside.All() {
		if ownHeader(k) && !set[i] {
			h.AddBytesKV(k, v)
		}
		i++
	}
	aside.Reset()
	asidePool.Put(aside)
}
