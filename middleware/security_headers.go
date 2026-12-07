package middleware

import (
	"bytes"

	"github.com/goichi-dev/goichi/core"
)

var (
	securityHeaders = [...][2][]byte{
		{[]byte("X-Content-Type-Options"), []byte("nosniff")},
		{[]byte("X-Frame-Options"), []byte("DENY")},
		{[]byte("Referrer-Policy"), []byte("no-referrer")},
	}
	hstsKey     = []byte("Strict-Transport-Security")
	hstsValue   = []byte("max-age=63072000; includeSubDomains; preload")
	cspKey      = []byte("Content-Security-Policy")
	cspValue    = []byte("default-src 'self'; script-src 'self' cdn.jsdelivr.net; style-src 'self' cdn.jsdelivr.net 'unsafe-inline';")
	textHTML    = []byte("text/html")
	schemeHTTPS = []byte("https")
)

// SecurityHeaders adds common HTTP security headers. Enable in production.
//
// X-Content-Type-Options, X-Frame-Options and Referrer-Policy go on every
// response. Strict-Transport-Security is sent only over HTTPS, where browsers
// honour it: on a TLS connection, or when a proxy that terminated TLS sets
// X-Forwarded-Proto: https. Content-Security-Policy is sent only on responses
// whose Content-Type is text/html, the only kind a browser applies it to.
func SecurityHeaders() core.Middleware {
	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			ctx := c.RequestCtx
			h := &ctx.Response.Header
			for _, kv := range securityHeaders {
				h.SetCanonical(kv[0], kv[1])
			}
			if ctx.IsTLS() || forwardedHTTPS(ctx.Request.Header.Peek("X-Forwarded-Proto")) {
				h.SetCanonical(hstsKey, hstsValue)
			}
			err := next(c)
			if ct := h.ContentType(); len(ct) >= len(textHTML) && bytes.EqualFold(ct[:len(textHTML)], textHTML) && len(h.PeekBytes(cspKey)) == 0 {
				h.SetCanonical(cspKey, cspValue)
			}
			return err
		}
	}
}

func forwardedHTTPS(v []byte) bool {
	if i := bytes.IndexByte(v, ','); i >= 0 {
		v = v[:i]
	}
	return bytes.EqualFold(bytes.TrimSpace(v), schemeHTTPS)
}
