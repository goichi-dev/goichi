package middleware

import (
	"crypto/sha256"
	"crypto/subtle"

	"github.com/goichi-dev/goichi/core"
)

// KeyAuthConfig configures KeyAuth.
type KeyAuthConfig struct {
	// Keys are the accepted API keys.
	Keys []string
	// Validator, when set, decides instead of Keys. It must compare secrets in
	// constant time itself.
	Validator func(key string) bool
	// Header carries the key. Defaults to X-API-Key.
	Header string
	// ErrorHandler answers a rejected request. Defaults to 401 with a JSON error.
	ErrorHandler func(c *core.Context) error
}

// KeyAuth requires an API key in a request header that matches Keys or
// Validator. With neither set, or with an empty key, every request is
// rejected. Every key is compared in constant time, so timing reveals neither
// a key nor how many there are. Keys are read only from a header, never from
// the URL, where they would end up in logs and browser history.
func KeyAuth(cfg KeyAuthConfig) core.Middleware {
	header := cfg.Header
	if header == "" {
		header = "X-API-Key"
	}
	hashes := make([][32]byte, 0, len(cfg.Keys))
	for _, k := range cfg.Keys {
		if k != "" {
			hashes = append(hashes, sha256.Sum256([]byte(k)))
		}
	}
	valid := cfg.Validator
	if valid == nil {
		valid = func(key string) bool {
			got := sha256.Sum256([]byte(key))
			match := 0
			for i := range hashes {
				match |= subtle.ConstantTimeCompare(got[:], hashes[i][:])
			}
			return match == 1
		}
	}
	reject := cfg.ErrorHandler
	if reject == nil {
		reject = func(c *core.Context) error {
			return c.Status(core.StatusUnauthorized).JSON(map[string]string{"error": "invalid or missing API key"})
		}
	}

	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			key := c.RequestCtx.Request.Header.Peek(header)
			if len(key) == 0 || !valid(string(key)) {
				return reject(c)
			}
			c.SetPrivate()
			return next(c)
		}
	}
}
