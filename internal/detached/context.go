package detached

import (
	"context"
	"sync"
	"time"

	"github.com/valyala/fasthttp"
)

// Ctx is the context of a handler that runs on a copy of a request, for a
// limited time. Nothing watches the parent or the clock: whoever made it waits
// for both and calls End.
type Ctx struct {
	parent   context.Context
	server   <-chan struct{}
	deadline time.Time

	mu     sync.Mutex
	done   chan struct{}
	err    error
	afters map[*func()]struct{}
}

// New returns a context marked as that of a copy of rc, with the values of
// parent, that says it ends after d.
func New(parent context.Context, rc *fasthttp.RequestCtx, d time.Duration) *Ctx {
	deadline := time.Now().Add(d)
	if p, ok := parent.Deadline(); ok && p.Before(deadline) {
		deadline = p
	}
	return &Ctx{parent: parent, server: serverDone(rc), deadline: deadline}
}

// End ends the context with err. Only the first call counts.
func (c *Ctx) End(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return
	}
	c.err = err
	if c.done != nil {
		close(c.done)
	}
	for f := range c.afters {
		go (*f)()
	}
	c.afters = nil
}

func (c *Ctx) Deadline() (time.Time, bool) { return c.deadline, true }

func (c *Ctx) Done() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.done == nil {
		c.done = make(chan struct{})
		if c.err != nil {
			close(c.done)
		}
	}
	return c.done
}

func (c *Ctx) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *Ctx) Value(k any) any {
	if k == (key{}) {
		return c.server
	}
	return c.parent.Value(k)
}

func (c *Ctx) String() string { return "goichi timeout context" }

// AfterFunc runs f in a goroutine of its own once c ends, unless stop is called
// first. With it, the context package derives contexts from c without starting
// a goroutine to watch c.
func (c *Ctx) AfterFunc(f func()) (stop func() bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		go f()
		return func() bool { return false }
	}
	if c.afters == nil {
		c.afters = map[*func()]struct{}{}
	}
	c.afters[&f] = struct{}{}
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, waiting := c.afters[&f]
		delete(c.afters, &f)
		return waiting
	}
}
