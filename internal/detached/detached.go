// Package detached marks a request whose handler runs on a copy of it, as under
// the Timeout middleware: taking over the connection there has no effect.
package detached

import (
	"context"

	"github.com/valyala/fasthttp"
)

type key struct{}

// With marks ctx as that of a copy of rc.
func With(ctx context.Context, rc *fasthttp.RequestCtx) context.Context {
	return context.WithValue(ctx, key{}, serverDone(rc))
}

// Done returns the channel that closes when the server of the request copied
// shuts down, which the copy does not know, or nil when ctx is not marked.
func Done(ctx context.Context) <-chan struct{} {
	done, _ := ctx.Value(key{}).(<-chan struct{})
	return done
}

func serverDone(rc *fasthttp.RequestCtx) (done <-chan struct{}) {
	defer func() { _ = recover() }() // a context without a server
	return rc.Done()
}

// Is reports whether ctx is marked.
func Is(ctx context.Context) bool {
	return ctx.Value(key{}) != nil
}
