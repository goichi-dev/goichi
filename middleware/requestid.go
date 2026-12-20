package middleware

import (
	"uuid"

	"github.com/goichi-dev/goichi/core"
)

const maxRequestIDLen = 128

// RequestID gives every request an X-Request-ID, on the request and on the
// response. An incoming X-Request-ID is kept only when it is at most 128
// characters of letters, digits and "-_.:"; anything else is replaced with a
// new UUIDv7, so the header cannot carry arbitrary text into logs.
func RequestID() core.Middleware {
	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			id := c.Header("X-Request-ID")
			if !validRequestID(id) {
				id = newRequestID()
			}

			c.RequestCtx.Request.Header.Set("X-Request-ID", id)
			c.RequestCtx.Response.Header.Set("X-Request-ID", id)

			return next(c)
		}
	}
}

func newRequestID() string {
	return uuid.NewV7().String()
}

func validRequestID(id string) bool {
	if id == "" || len(id) > maxRequestIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		b := id[i]
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' ||
			b == '-' || b == '_' || b == '.' || b == ':') {
			return false
		}
	}
	return true
}
