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
	servers   = map[<-chan struct{}]context.Context{}
)

// Ctx is a request's context. It ends when the server shuts down or when End
// is called with cancel set.
type Ctx struct {
	mu       sync.RWMutex
	rc       *fasthttp.RequestCtx
	server   <-chan struct{}
	values   []userValue
	inner    context.Context
	cancel   context.CancelFunc
	canceled bool
}

type userValue struct {
	key, value any
}

// New returns the context of the request rc.
func New(rc *fasthttp.RequestCtx) *Ctx {
	return &Ctx{rc: rc, server: serverDone(rc)}
}

func (c *Ctx) Deadline() (time.Time, bool) { return time.Time{}, false }

func (c *Ctx) Done() <-chan struct{} { return c.cancelable().Done() }

func (c *Ctx) Err() error { return c.cancelable().Err() }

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
	if cancel && !c.canceled {
		c.canceled = true
		if c.cancel != nil {
			c.cancel()
		}
	}
}

func (c *Ctx) cancelable() context.Context {
	c.mu.RLock()
	inner := c.inner
	c.mu.RUnlock()
	if inner != nil {
		return inner
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inner == nil {
		c.inner, c.cancel = context.WithCancel(serverContext(c.server))
		if c.canceled {
			c.cancel()
		}
	}
	return c.inner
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

// serverContext is cancelled when done is closed, as fasthttp does when the
// server shuts down. Every request of a server shares it, so a request whose
// context is watched costs no goroutine of its own.
func serverContext(done <-chan struct{}) context.Context {
	if done == nil {
		return context.Background()
	}
	serversMu.RLock()
	ctx := servers[done]
	serversMu.RUnlock()
	if ctx != nil {
		return ctx
	}
	serversMu.Lock()
	defer serversMu.Unlock()
	if ctx = servers[done]; ctx != nil {
		return ctx
	}
	ctx, cancel := context.WithCancel(context.Background())
	servers[done] = ctx
	go func() {
		<-done
		cancel()
		serversMu.Lock()
		delete(servers, done)
		serversMu.Unlock()
	}()
	return ctx
}
