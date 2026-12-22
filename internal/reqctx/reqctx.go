// Package reqctx holds the context goichi hands out for a request. While the
// request runs it reads the request's user values from fasthttp; once the
// request has ended it reads a copy of them, so a goroutine that kept it never
// reads the values of another request fasthttp reused the context for.
package reqctx

import (
	"context"
	"sync"
	"time"

	"github.com/valyala/fasthttp"
)

var (
	// End ends the context of a core.Context once the router is done with
	// it. Package core sets it.
	End func(c any)

	serversMu sync.RWMutex
	servers   = map[<-chan struct{}]*Server{}
)

// Ctx is a request's context. It ends when End is called with cancel set, or
// when its server says so.
type Ctx struct {
	mu       sync.RWMutex
	rc       *fasthttp.RequestCtx
	server   <-chan struct{}
	app      *Server
	values   []userValue
	done     chan struct{}
	afters   []*afterFunc
	reg      *Server
	canceled bool
	detached bool
}

type afterFunc struct {
	f func()
}

type userValue struct {
	key, value any
}

// Server holds the contexts of one server that are being watched, to cancel
// them when it shuts down: Close ends those of answers that stream and
// connections a handler took over, which would not end by themselves, and
// Expire the rest, for the requests that did not finish in time. A context End
// left running, for an answer that streams or a connection the handler took
// over, ends when fasthttp is done with the request, so it is held until then.
type Server struct {
	mu       sync.Mutex
	ctxs     map[*Ctx]struct{}
	detached map[*Ctx]struct{}
	closed   bool
	expired  bool
}

type endKey struct{}

// ender ends a context End left running once fasthttp is done with its
// request: fasthttp closes the user values that are an io.Closer then, after
// the streamed body was written or the handler of a hijacked connection
// returned. A request may have several contexts: before is the ender of the one
// ended before.
type ender struct {
	c      *Ctx
	before any
}

func (e ender) Close() error {
	if b, ok := e.before.(ender); ok {
		_ = b.Close()
	}
	e.c.mu.Lock()
	e.c.cancel()
	e.c.mu.Unlock()
	return nil
}

// NewServer returns the Server of an app that calls Close and Expire itself.
func NewServer() *Server {
	return &Server{ctxs: map[*Ctx]struct{}{}, detached: map[*Ctx]struct{}{}}
}

// New returns the context of the request rc of app. Without an app it ends as
// soon as the fasthttp server shuts down.
func New(rc *fasthttp.RequestCtx, app *Server) *Ctx {
	if app != nil {
		return &Ctx{rc: rc, app: app}
	}
	return &Ctx{rc: rc, server: serverDone(rc)}
}

func (c *Ctx) Deadline() (time.Time, bool) { return time.Time{}, false }

func (c *Ctx) Done() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.done == nil {
		c.done = make(chan struct{})
		if c.canceled {
			close(c.done)
		} else {
			c.watchOnce()
		}
	}
	return c.done
}

// AfterFunc runs f in a goroutine of its own once c ends, unless stop is
// called first. With it, the context package derives contexts from c without
// starting a goroutine to watch c.
func (c *Ctx) AfterFunc(f func()) (stop func() bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.canceled {
		go f()
		return func() bool { return false }
	}
	a := &afterFunc{f: f}
	c.afters = append(c.afters, a)
	c.watchOnce()
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		for i, b := range c.afters {
			if b == a {
				last := len(c.afters) - 1
				c.afters[i] = c.afters[last]
				c.afters[last] = nil
				c.afters = c.afters[:last]
				return true
			}
		}
		return false
	}
}

func (c *Ctx) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.canceled && c.server != nil {
		select {
		case <-c.server:
			c.cancel()
		default:
		}
	}
	if !c.canceled && c.app != nil && c.app.ended(c.detached) {
		c.cancel()
	}
	if c.canceled {
		return context.Canceled
	}
	return nil
}

func (c *Ctx) Value(key any) any {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.rc != nil {
		return c.rc.Value(key)
	}
	if b, ok := key.([]byte); ok {
		key = string(b)
	}
	for _, v := range c.values {
		if v.key == key {
			return v.value
		}
	}
	return nil
}

func (c *Ctx) String() string { return "goichi request context" }

// End copies the request's user values and stops reading the request, which
// fasthttp may reuse from now on. With cancel the context also ends; without,
// it ends when fasthttp is done with the request.
func (c *Ctx) End(cancel bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rc != nil {
		c.rc.VisitUserValuesAll(func(k, v any) {
			c.values = append(c.values, userValue{k, v})
		})
		if !cancel {
			c.rc.SetUserValue(endKey{}, ender{c, c.rc.UserValue(endKey{})})
		}
		c.rc = nil
	}
	if cancel {
		c.cancel()
		return
	}
	c.detached = true
	if c.reg != nil && !c.reg.detach(c) {
		c.cancel()
	}
}

// cancel ends the context. c.mu is held.
func (c *Ctx) cancel() {
	if c.canceled {
		return
	}
	c.canceled = true
	if c.done != nil {
		close(c.done)
	}
	for _, a := range c.afters {
		go a.f()
	}
	c.afters = nil
	if c.reg != nil {
		c.reg.forget(c)
		c.reg = nil
	}
}

// watchOnce registers c with its server, to be cancelled when the server
// shuts down, unless that is done already. c.mu is held.
func (c *Ctx) watchOnce() {
	if c.reg == nil && (c.server != nil || c.app != nil) {
		c.watch()
	}
}

func (c *Ctx) watch() {
	s := c.app
	if s == nil {
		s = serverOf(c.server)
	}
	s.mu.Lock()
	if s.expired || s.closed && c.detached {
		s.mu.Unlock()
		c.cancel()
		return
	}
	s.ctxs[c] = struct{}{}
	s.mu.Unlock()
	c.reg = s
	if c.detached && !s.detach(c) {
		c.cancel()
	}
}

// detach moves c among the contexts Close ends. It returns false when the
// server is closed, so that c must be cancelled. c.mu is held.
func (s *Server) detach(c *Ctx) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.ctxs, c)
	if s.closed {
		return false
	}
	s.detached[c] = struct{}{}
	return true
}

// forget drops c, which has ended. c.mu is held.
func (s *Server) forget(c *Ctx) {
	s.mu.Lock()
	delete(s.ctxs, c)
	delete(s.detached, c)
	s.mu.Unlock()
}

func serverDone(rc *fasthttp.RequestCtx) (done <-chan struct{}) {
	if rc == nil {
		return nil
	}
	defer func() {
		if recover() != nil {
			done = nil
		}
	}()
	return rc.Done()
}

// serverOf returns the registry of the server whose done channel is done. The
// first call for a server starts the one goroutine that cancels the server's
// watched contexts when fasthttp closes the channel at shutdown.
func serverOf(done <-chan struct{}) *Server {
	serversMu.RLock()
	s := servers[done]
	serversMu.RUnlock()
	if s != nil {
		return s
	}
	serversMu.Lock()
	defer serversMu.Unlock()
	if s = servers[done]; s != nil {
		return s
	}
	s = NewServer()
	servers[done] = s
	go s.shutdownOn(done)
	return s
}

func (s *Server) shutdownOn(done <-chan struct{}) {
	<-done
	serversMu.Lock()
	delete(servers, done)
	serversMu.Unlock()
	s.Expire()
}

// Close cancels the contexts End left running, now and from now on.
func (s *Server) Close() { s.cancel(false) }

// Expire cancels every context, now and from now on.
func (s *Server) Expire() { s.cancel(true) }

func (s *Server) ended(detached bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.expired || s.closed && detached
}

func (s *Server) cancel(all bool) {
	s.mu.Lock()
	s.closed = true
	live := make([]*Ctx, 0, len(s.detached))
	for c := range s.detached {
		live = append(live, c)
	}
	clear(s.detached)
	if all {
		s.expired = true
		for c := range s.ctxs {
			live = append(live, c)
		}
		clear(s.ctxs)
	}
	s.mu.Unlock()
	for _, c := range live {
		c.mu.Lock()
		c.cancel()
		c.mu.Unlock()
	}
}
