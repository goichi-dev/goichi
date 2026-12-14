package middleware

import (
	"fmt"

	"github.com/goichi-dev/goichi/core"
	"github.com/valyala/fasthttp"
)

// BodyLimit answers 413 when a request body is larger than maxBytes, for routes
// that should accept less than the server allows. It runs after the body has
// been read, so it does not save memory: the server-wide
// ServerConfig.MaxRequestBodySize is what stops a large body from being read.
func BodyLimit(maxBytes int) core.Middleware {
	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			if bodySize(&c.RequestCtx.Request) > maxBytes {
				c.RequestCtx.SetStatusCode(core.StatusRequestEntityTooLarge)
				c.RequestCtx.SetContentType("application/json")
				c.RequestCtx.SetBodyString(fmt.Sprintf(`{"error":"request body exceeds limit of %s"}`, formatBytes(maxBytes)))
				return nil
			}
			return next(c)
		}
	}
}

// bodySize is the size of the body the client sent. A multipart body is kept
// by fasthttp as its form only, and Request.Body writes it again, which costs
// a copy of every file and gives a short error message instead when a value
// holds the boundary: its size is the Content-Length it was read with.
func bodySize(r *fasthttp.Request) int {
	n := r.Header.ContentLength()
	if n >= 0 && len(r.Header.MultipartFormBoundary()) > 0 {
		return n
	}
	return max(n, len(r.Body()))
}

func formatBytes(b int) string {
	switch {
	case b >= 1024*1024:
		return fmt.Sprintf("%d MB", b/1024/1024)
	case b >= 1024:
		return fmt.Sprintf("%d KB", b/1024)
	default:
		return fmt.Sprintf("%d B", b)
	}
}
