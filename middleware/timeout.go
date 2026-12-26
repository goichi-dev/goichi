package middleware

import (
	"context"
	"fmt"
	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/detached"
	"github.com/goichi-dev/goichi/internal/logtext"
	"github.com/valyala/fasthttp"
	"log"
	"maps"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

var timers = sync.Pool{New: func() any {
	t := time.NewTimer(time.Hour)
	t.Stop()
	return t
}}

// startTimer returns a timer that fires after d, one used before if it can. A
// timer must not get into or out of a testing/synctest bubble, whose clock has no
// monotonic reading, which shows in the deadline.
func startTimer(d time.Duration, deadline time.Time) (t *time.Timer, shared bool) {
	if deadline == deadline.Round(0) {
		return time.NewTimer(d), false
	}
	t = timers.Get().(*time.Timer)
	t.Reset(d)
	return t, true
}

func stopTimer(t *time.Timer, shared bool) {
	t.Stop()
	if shared {
		timers.Put(t)
	}
}

// timedRun is one handler running on a copy of its request.
type timedRun struct {
	sub      fasthttp.RequestCtx
	ctx      core.Context
	until    time.Time
	done     chan struct{}
	settled  atomic.Bool
	err      error
	panicked *handlerPanic
}

type handlerPanic struct {
	value any
	stack []byte
}

func (p *handlerPanic) Error() string {
	return fmt.Sprintf("%v\n%s", p.value, p.stack)
}

func (p *handlerPanic) Unwrap() error {
	err, _ := p.value.(error)
	return err
}

// Timeout aborts a request with 503 if the handler runs longer than d. The
// handler's Context() is cancelled at that moment, so work that honours it,
// such as a database query, stops instead of running on for nobody.
//
// fasthttp reuses *RequestCtx across requests, so a handler left running after
// a timeout could race (or corrupt) a later request if it kept writing to the
// shared context. To make the timeout race-free, the handler runs against an
// isolated context built from a *copy* of the request and writes into its own
// response. Only if the handler finishes in time do we copy that response back to
// the real client; on timeout the detached work is simply discarded.
//
// An answer that streams, such as SSE or a file, has begun once the handler
// returns: d does not limit how long it takes to send. The handler's Context()
// has ended by then.
//
// Values the handler stores with Set reach the middleware around Timeout only
// when the handler finishes first. A panic in the handler continues in that
// middleware, as an error holding the original value and stack, or is logged
// when the request has already timed out.
func Timeout(d time.Duration) core.Middleware {
	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			r := &timedRun{done: make(chan struct{}, 1)}

			// Snapshot the request so the goroutine never touches the shared ctx.
			r.sub.Init2(c.RequestCtx.Conn(), log.Default(), true)
			r.sub.SetRemoteAddr(c.RequestCtx.RemoteAddr())
			c.RequestCtx.Request.CopyTo(&r.sub.Request)
			c.RequestCtx.Response.CopyTo(&r.sub.Response)

			r.until = time.Now().Add(d)
			parent := c.Context()
			ctx := detached.New(parent, c.RequestCtx, r.until)
			defer ctx.End(context.Canceled)
			if parent.Err() != nil {
				ctx.EndWithParent()
			} else if d <= 0 {
				ctx.End(context.DeadlineExceeded)
			}

			r.ctx = *c // shallow copy: JWTClaims is shared with the timeout path
			r.ctx.Params = slices.Clone(c.Params)
			r.ctx.Locals = maps.Clone(c.Locals)
			r.ctx.SetContext(ctx)
			r.ctx.RequestCtx = &r.sub
			go r.run(next)

			timer, shared := startTimer(d, r.until)
			defer stopTimer(timer, shared)
			byParent := false
			select {
			case <-r.done:
				return r.finish(c)
			case <-timer.C:
			case <-parent.Done():
				byParent = true
			}
			// The answer is settled before the handler learns that its time is up: it may
			// return at once, and its error would go out instead of the 503.
			answered := !r.settled.CompareAndSwap(false, true)
			if byParent {
				ctx.EndWithParent()
			} else {
				ctx.End(context.DeadlineExceeded)
			}
			if answered {
				<-r.done
				return r.finish(c)
			}
			return c.Status(core.StatusServiceUnavailable).
				JSON(map[string]string{"error": "request timeout"})
		}
	}
}

// run calls the handler. Whoever sets settled first decides whether its answer
// counts: err and panicked are only read after done says so.
func (r *timedRun) run(next core.Handler) {
	growStack(-1)
	defer func() {
		v := recover()
		if v == nil {
			return
		}
		p := &handlerPanic{value: v, stack: debug.Stack()}
		if r.inTime() {
			r.panicked = p
			r.done <- struct{}{}
			return
		}
		log.Printf("[PANIC] after the request timed out: %v", logtext.Value(p))
	}()
	err := next(&r.ctx)
	if r.inTime() {
		r.err = err
		r.done <- struct{}{}
		return
	}
	_ = r.sub.Response.CloseBodyStream()
}

//go:noinline
func growStack(i int) byte {
	if i < 0 {
		return 0
	}
	var room [8 << 10]byte
	return room[i]
}

// inTime reports whether the answer of the handler that has just ended counts. A
// connection that got the deadline of the handler's context gives up at the same
// moment as the timer fires, and the handler may be here before it: late all the
// same.
func (r *timedRun) inTime() bool {
	return time.Now().Before(r.until) && r.settled.CompareAndSwap(false, true)
}

// finish publishes the answer of a handler that ended in time to the real
// context.
func (r *timedRun) finish(c *core.Context) error {
	if r.panicked != nil {
		panic(r.panicked)
	}
	res := &c.RequestCtx.Response
	r.sub.Response.CopyTo(res)
	if stream := r.sub.Response.BodyStream(); stream != nil {
		res.SetBodyStream(stream, r.sub.Response.Header.ContentLength())
		res.ImmediateHeaderFlush = r.sub.Response.ImmediateHeaderFlush
	}
	c.Locals = r.ctx.Locals
	if r.ctx.Private() {
		c.SetPrivate()
	}
	return r.err
}
