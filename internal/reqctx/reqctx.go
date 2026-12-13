// Package reqctx holds the context goichi hands out for a request. While the
// request runs it reads the request's user values from fasthttp; once the
// request has ended it reads a copy of them, so a goroutine that kept it never
// reads the values of another request fasthttp reused the context for.
package reqctx

import (
	"context"
	"runtime"
	"sync"
	"time"
	"weak"

	"github.com/valyala/fasthttp"
)

var (
	// End ends the context of a core.Context once the router is done with
	// it. Package core sets it.
	End func(c any)

	serversMu sync.RWMutex
	servers   = map[<-chan struct{}]*server{}
)

// Ctx is a request's context. It ends when the server shuts down or when End
// is called with cancel set.
type Ctx struct {
	mu       sync.RWMutex
	rc       *fasthttp.RequestCtx
	server   <-chan struct{}
	values   []userValue
	done     chan struct{}
	afters   []*afterFunc
	reg      *server
	canceled bool
	detached bool
}

type afterFunc struct {
	f func()
}

type userValue struct {
	key, value any
}

// server holds the contexts of one server that are being watched, to cancel
// them when it shuts down. A context End left running, for an answer that
// streams or a connection the handler took over, is held weakly: once nothing
// can reach it, it needs no cancelling and leaves nothing behind.
type server struct {
	mu       sync.Mutex
	ctxs     map[*Ctx]struct{}
	detached map[weak.Pointer[Ctx]]struct{}
	closed   bool
}

type registration struct {
	s *server
	p weak.Pointer[Ctx]
}

// New returns the context of the request rc.
func New(rc *fasthttp.RequestCtx) *Ctx {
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
// fasthttp may reuse from now on. With cancel the context also ends.
func (c *Ctx) End(cancel bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rc != nil {
		c.rc.VisitUserValuesAll(func(k, v any) {
			c.values = append(c.values, userValue{k, v})
		})
		c.rc = nil
	}
	if cancel {
		c.cancel()
		return
	}
	c.detached = true
	if c.reg != nil {
		c.reg.detach(c)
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
	if c.reg == nil && c.server != nil {
		c.watch()
	}
}

func (c *Ctx) watch() {
	s := serverOf(c.server)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		c.cancel()
		return
	}
	s.ctxs[c] = struct{}{}
	s.mu.Unlock()
	c.reg = s
	if c.detached {
		s.detach(c)
	}
}

// detach holds c weakly from now on and drops it once nothing can reach it.
// c.mu is held.
func (s *server) detach(c *Ctx) {
	p := weak.Make(c)
	s.mu.Lock()
	delete(s.ctxs, c)
	if !s.closed {
		s.detached[p] = struct{}{}
	}
	s.mu.Unlock()
	runtime.AddCleanup(c, func(r registration) { r.s.drop(r.p) }, registration{s, p})
}

// forget drops c, which has ended. c.mu is held.
func (s *server) forget(c *Ctx) {
	s.mu.Lock()
	if c.detached {
		delete(s.detached, weak.Make(c))
	} else {
		delete(s.ctxs, c)
	}
	s.mu.Unlock()
}

func (s *server) drop(p weak.Pointer[Ctx]) {
	s.mu.Lock()
	delete(s.detached, p)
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
func serverOf(done <-chan struct{}) *server {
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
	s = &server{ctxs: map[*Ctx]struct{}{}, detached: map[weak.Pointer[Ctx]]struct{}{}}
	servers[done] = s
	go s.shutdownOn(done)
	return s
}

func (s *server) shutdownOn(done <-chan struct{}) {
	<-done
	serversMu.Lock()
	delete(servers, done)
	serversMu.Unlock()
	s.mu.Lock()
	s.closed = true
	live := make([]*Ctx, 0, len(s.ctxs)+len(s.detached))
	for c := range s.ctxs {
		live = append(live, c)
	}
	for p := range s.detached {
		if c := p.Value(); c != nil {
			live = append(live, c)
		}
	}
	clear(s.ctxs)
	clear(s.detached)
	s.mu.Unlock()
	for _, c := range live {
		c.mu.Lock()
		c.cancel()
		c.mu.Unlock()
	}
}
