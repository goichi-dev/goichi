// Package refuse answers a request without dropping what middleware has set.
package refuse

import "github.com/valyala/fasthttp"

// Text answers with status and msg. RequestCtx.Error resets the response, and
// with it the security headers, the request ID and the CORS headers.
func Text(ctx *fasthttp.RequestCtx, status int, msg string) {
	ctx.SetStatusCode(status)
	ctx.SetContentType("text/plain; charset=utf-8")
	ctx.SetBodyString(msg)
}
