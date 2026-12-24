package netutil

import "github.com/valyala/fasthttp"

// KeepPrivate keeps the answer to a request with a token out of every cache. The
// middleware in front of a protocol server cannot see that the server checked one.
func KeepPrivate(ctx *fasthttp.RequestCtx) {
	if !ctx.Hijacked() && len(ctx.Response.Header.Peek("Cache-Control")) == 0 {
		ctx.Response.Header.Set("Cache-Control", "no-store")
	}
}
