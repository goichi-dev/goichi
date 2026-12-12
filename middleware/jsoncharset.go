package middleware

import "github.com/goichi-dev/goichi/core"

// JSONCharset sends JSON answers as "application/json; charset=utf-8", errors
// included. JSON is UTF-8 by definition (RFC 8259) and browsers and HTTP
// libraries read it so without being told: add this only for a client that
// compares the whole Content-Type. Install it on the app, before middleware
// whose own answers it should cover.
func JSONCharset() core.Middleware {
	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			err := next(c)
			c.AnswerError(err)
			h := &c.RequestCtx.Response.Header
			if string(h.ContentType()) == "application/json" {
				h.SetContentType("application/json; charset=utf-8")
			}
			return err
		}
	}
}
