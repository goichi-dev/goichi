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

	mu         sync.Mutex
	done       chan struct{}
	err        error
	withParent bool
	afters     map[*func()]struct{}
}

// New returns a context marked as that of a copy of rc, with the values of
// parent, that says it ends at deadline, or with parent if that is sooner.
func New(parent context.Context, rc *fasthttp.RequestCtx, deadline time.Time) *Ctx {
	if p, ok := parent.Deadline(); ok && p.Before(deadline) {
		deadline = p
	}
	server := Done(parent) // rc may be a copy itself, which does not know
	if server == nil {
		server = serverDone(rc)
	}
	return &Ctx{parent: parent, server: server, deadline: deadline}
}

// End ends the context with err. Only the first end counts.
func (c *Ctx) End(err error) { c.end(err, false) }

// EndWithParent ends the context the way its parent ended.
func (c *Ctx) EndWithParent() { c.end(c.parent.Err(), true) }

func (c *Ctx) end(err error, withParent bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return
	}
	c.err, c.withParent = err, withParent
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
	v := c.parent.Value(k)
	if _, ok := v.(context.Context); ok && !c.endedWithParent() {
		// context.Cause looks for the context that knows the cause this way.
		// The parent's cause is not that of c, unless it ended c.
		return context.WithoutCancel(c.parent).Value(k)
	}
	return v
}

func (c *Ctx) endedWithParent() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.withParent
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
