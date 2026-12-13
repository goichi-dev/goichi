package goichi

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"sync"
	"time"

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
// The request carries the route's parameters as path values (r.PathValue). Its
// context holds the values and the deadline of Context.Context and ends with
// it, when the server shuts down, or when the handler returns. r.URL.Path is
// the path goichi routed on and its middleware saw: decoded, with dot segments
// and repeated slashes removed, so the handler cannot reach another path than
// the one they checked. The query and the form, URL-encoded or multipart, are
// read as goichi reads them, so a malformed or repeated parameter or an odd
// Content-Type means the same on both sides.
// r.RemoteAddr is the address of the connection; Context.ClientIP knows about
// trusted proxies and is the one to use for decisions.
//
// A header set by middleware in front of the route, such as SecurityHeaders or
// CORS, stays unless the handler sets the same one. A panic is logged and
// answered 500, as in any goichi handler. Streaming (http.Flusher) and
// WebSocket (http.Hijacker) work, but not behind middleware.Timeout, which
// buffers the answer: there the handler gets a writer without them. Once the
// handler hijacks the connection the server's timeouts no longer apply, as in
// net/http: give it read deadlines or pings, and set ServerConfig.MaxConnsPerIP,
// which still counts it.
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
		req := &netHTTPRequest{h: h, c: c, buffered: detached.Is(c.Context())}
		fasthttpadaptor.NewFastHTTPHandler(req)(ctx)
		if hc := req.hijacked; hc != nil {
			ctx.Hijack(hc.serve)
		}
		return nil
	}
}

var asidePool = sync.Pool{New: func() any { return new(fasthttp.ResponseHeader) }}

type netHTTPRequest struct {
	h        http.Handler
	c        *Context
	buffered bool
	hijacked *hijackedConn
}

type bufferedWriter struct{ http.ResponseWriter }

type netWriter struct {
	http.ResponseWriter
	req     *netHTTPRequest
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
	hc := &hijackedConn{ready: make(chan struct{}), done: make(chan struct{})}
	if w.req.hijacked == nil {
		w.req.hijacked = hc
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		if w.req.hijacked == hc {
			w.req.hijacked = nil
		}
		return conn, rw, err
	}
	hc.Conn = conn
	conn, rw = hc, bufio.NewReadWriter(bufio.NewReader(hc), rw.Writer)
	if w.status == 0 || w.flushed {
		return conn, rw, nil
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

// hijackedConn is read through the connection fasthttp hands a hijack handler,
// which also returns the bytes it had read past the request, such as a first
// WebSocket message sent with the handshake. WrapHTTP installs serve as that
// handler once the adaptor has returned, on the goroutine fasthttp reads it
// from. fasthttp takes the connection back only after the last Read has
// returned: its reader goes back to a pool shared by every connection.
type hijackedConn struct {
	net.Conn
	from   net.Conn
	ready  chan struct{}
	done   chan struct{}
	mu     sync.RWMutex
	closed bool
	once   sync.Once
}

func (c *hijackedConn) serve(from net.Conn) {
	c.from = from
	close(c.ready)
	<-c.done
}

func (c *hijackedConn) Read(p []byte) (int, error) {
	select {
	case <-c.ready:
	case <-c.done:
		return 0, net.ErrClosed
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.closed {
		return 0, net.ErrClosed
	}
	return c.from.Read(p)
}

func (c *hijackedConn) Close() error {
	err := net.ErrClosed
	c.once.Do(func() {
		err = c.Conn.Close()
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		close(c.done)
	})
	return err
}

func (w *netWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

type handlerPanicked struct{}

func (handlerPanicked) String() string { return "see the [PANIC] line logged before" }

func (n *netHTTPRequest) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c := n.c
	ctx, cancel := requestContext(c.Context())
	defer cancel()
	r = r.WithContext(ctx)
	if p := c.RequestCtx.Path(); string(p) != r.URL.Path || r.URL.RawPath != "" {
		r.URL.Path, r.URL.RawPath = string(p), ""
	}
	sameArgs(c, r)
	for _, p := range c.Params {
		if p.Key != "" {
			r.SetPathValue(p.Key, p.Value)
		}
	}
	if n.buffered {
		w = bufferedWriter{w}
	} else {
		w = &netWriter{ResponseWriter: w, req: n}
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

// requestContext gives the handler a context of its own with the values of
// parent. A fasthttp RequestCtx cannot be its parent: when Shutdown finishes,
// its Done turns nil again and its Err nil, and the context package panics,
// in a goroutine nobody can recover, when a derived context sees that after
// the close.
func requestContext(parent context.Context) (context.Context, context.CancelFunc) {
	inner, cancel := context.WithCancel(context.WithoutCancel(parent))
	ctx := &handlerContext{Context: inner}
	ctx.deadline, ctx.timed = parent.Deadline()
	if done := doneOf(parent); done != nil {
		go func() {
			select {
			case <-done:
				cancel()
			case <-inner.Done():
			}
		}()
	}
	return ctx, cancel
}

func doneOf(ctx context.Context) (done <-chan struct{}) {
	defer func() {
		if recover() != nil {
			done = nil
		}
	}()
	return ctx.Done()
}

// handlerContext reports the deadline of the context it was made from, which
// ends it, without a timer of its own: the handler must not see the deadline
// pass before middleware.Timeout does.
type handlerContext struct {
	context.Context
	deadline time.Time
	timed    bool
}

func (h *handlerContext) Deadline() (time.Time, bool) { return h.deadline, h.timed }

func (h *handlerContext) Err() error {
	err := h.Context.Err()
	if err != nil && h.timed && !time.Now().Before(h.deadline) {
		return context.DeadlineExceeded
	}
	return err
}

// sameArgs makes the query and the form the handler reads the ones goichi
// parsed, so a malformed or repeated parameter, or a Content-Type the two read
// differently, cannot mean one thing to the middleware and another to the
// handler. A multipart body is parsed by net/http with goichi's boundary.
func sameArgs(c *Context, r *http.Request) {
	rc := c.RequestCtx
	if r.URL.RawQuery != "" {
		r.URL.RawQuery = string(rc.QueryArgs().AppendBytes(nil))
	}
	ct := rc.Request.Header.ContentType()
	if isMediaType(ct, "multipart/form-data") {
		canonical := "multipart/form-data"
		if b := rc.Request.Header.MultipartFormBoundary(); len(b) > 0 {
			if v := mime.FormatMediaType(canonical, map[string]string{"boundary": string(b)}); v != "" {
				canonical = v
			}
		}
		r.Header.Set("Content-Type", canonical)
		return
	}
	if mt, _, err := mime.ParseMediaType(string(ct)); err == nil && mt == "multipart/form-data" {
		r.MultipartForm = &multipart.Form{Value: map[string][]string{}, File: map[string][]*multipart.FileHeader{}}
	}
	if !bytes.HasPrefix(bytes.ToLower(ct), []byte("application/x-www-form-urlencoded")) {
		return
	}
	post := url.Values{}
	for k, v := range rc.PostArgs().All() {
		post.Add(string(k), string(v))
	}
	form := make(url.Values, len(post))
	for k, v := range post {
		form[k] = append(form[k], v...)
	}
	for k, v := range r.URL.Query() {
		form[k] = append(form[k], v...)
	}
	r.PostForm, r.Form = post, form
}

func isMediaType(ct []byte, mt string) bool {
	if len(ct) < len(mt) || !bytes.EqualFold(ct[:len(mt)], []byte(mt)) {
		return false
	}
	return len(ct) == len(mt) || ct[len(mt)] == ';' || ct[len(mt)] == ' '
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
