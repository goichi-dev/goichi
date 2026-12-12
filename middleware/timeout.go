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
	"sync/atomic"
	"time"
)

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
// response. Only if the handler finishes first do we copy that response back to
// the real client; on timeout the detached work is simply discarded.
//
// Values the handler stores with Set reach the middleware around Timeout only
// when the handler finishes first. A panic in the handler continues in that
// middleware, as an error holding the original value and stack, or is logged
// when the request has already timed out.
func Timeout(d time.Duration) core.Middleware {
	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			type result struct {
				err      error
				sub      *fasthttp.RequestCtx
				panicked *handlerPanic
			}
			done := make(chan result, 1)
			var settled atomic.Bool

			// Snapshot the request so the goroutine never touches the shared ctx.
			sub := new(fasthttp.RequestCtx)
			sub.Init2(c.RequestCtx.Conn(), log.Default(), true)
			sub.SetRemoteAddr(c.RequestCtx.RemoteAddr())
			c.RequestCtx.Request.CopyTo(&sub.Request)
			c.RequestCtx.Response.CopyTo(&sub.Response)

			base := context.Background()
			if _, ok := c.Context().(*fasthttp.RequestCtx); !ok {
				base = c.Context()
			}
			ctx, cancel := context.WithTimeout(base, d)
			defer cancel()

			subCtx := *c // shallow copy: JWTClaims is shared with the timeout path
			subCtx.Params = slices.Clone(c.Params)
			subCtx.Locals = maps.Clone(c.Locals)
			subCtx.SetContext(detached.With(ctx))
			subCtx.RequestCtx = sub
			go func() {
				defer func() {
					r := recover()
					if r == nil {
						return
					}
					p := &handlerPanic{value: r, stack: debug.Stack()}
					if settled.CompareAndSwap(false, true) {
						done <- result{panicked: p}
						return
					}
					log.Printf("[PANIC] after the request timed out: %v", logtext.Value(p))
				}()
				err := next(&subCtx)
				done <- result{err: err, sub: sub}
			}()

			finish := func(r result) error {
				if r.panicked != nil {
					panic(r.panicked)
				}
				// Handler won: publish its response to the real context.
				r.sub.Response.CopyTo(&c.RequestCtx.Response)
				c.Locals = subCtx.Locals
				if subCtx.Private() {
					c.SetPrivate()
				}
				return r.err
			}

			select {
			case r := <-done:
				return finish(r)
			case <-ctx.Done():
				if !settled.CompareAndSwap(false, true) {
					return finish(<-done)
				}
				return c.Status(core.StatusServiceUnavailable).
					JSON(map[string]string{"error": "request timeout"})
			}
		}
	}
}
