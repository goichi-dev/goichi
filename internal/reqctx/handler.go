package reqctx

import (
	"context"
	"net/http"

	"github.com/goichi-dev/goichi/internal/detached"
	"github.com/valyala/fasthttp"
	"github.com/valyala/fasthttp/fasthttpadaptor"
)

type handedKey struct{}

// Hand makes ctx the context Handler gives the request rc.
func Hand(rc *fasthttp.RequestCtx, ctx context.Context) { rc.SetUserValue(handedKey{}, ctx) }

// Handed returns the context Hand gave rc, or nil.
func Handed(rc *fasthttp.RequestCtx) context.Context {
	ctx, _ := rc.UserValue(handedKey{}).(context.Context)
	return ctx
}

// Handler serves h over fasthttp. fasthttpadaptor alone gives it the RequestCtx
// as its context, which ends as soon as the server starts to shut down and, when
// that is done, breaks a context derived from it. h gets the context from Hand
// instead, or else one that app ends.
func Handler(h http.Handler, app *Server) fasthttp.RequestHandler {
	adapted := fasthttpadaptor.NewFastHTTPHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if given, ok := r.Context().Value(handedKey{}).(context.Context); ok {
			ctx, cancel := context.WithCancel(given)
			defer cancel()
			r = r.WithContext(ctx)
			if detached.Is(given) {
				w = struct{ http.ResponseWriter }{w}
			}
		}
		defer KeepBody(r).End()
		h.ServeHTTP(w, r)
	}))
	return func(rc *fasthttp.RequestCtx) {
		if rc.UserValue(handedKey{}) == nil {
			c := New(rc, app)
			Hand(rc, c)
			defer func() { c.End(!rc.Hijacked() && !rc.Response.IsBodyStream()) }()
		}
		adapted(rc)
	}
}
