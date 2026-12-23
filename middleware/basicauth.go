package middleware

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"strings"

	"github.com/goichi-dev/goichi/core"
)

// BasicAuthUserKey is the Context key under which BasicAuth stores the
// authenticated user name; read it with c.Get(BasicAuthUserKey).
const BasicAuthUserKey = "goichi.basicauth.user"

// BasicAuthConfig configures BasicAuth.
type BasicAuthConfig struct {
	// Users maps user names to passwords. A user with an empty password, as from
	// an environment variable that is not set, cannot log in.
	Users map[string]string
	// Validator, when set, decides instead of Users. It must compare secrets in
	// constant time itself.
	Validator func(user, password string) bool
	// Realm is shown by browsers in the login prompt. Defaults to "Restricted".
	Realm string
	// ErrorHandler answers a rejected request. Defaults to 401 with a
	// WWW-Authenticate challenge and a JSON error.
	ErrorHandler func(c *core.Context) error
}

// BasicAuth requires HTTP Basic credentials that match Users or Validator.
// With neither set every request is rejected. Passwords are compared in
// constant time, also for unknown users, so response timing does not reveal
// which user names exist. Basic credentials travel in clear text: serve it
// over HTTPS only. A Realm holding a quote, backslash or control character
// panics.
func BasicAuth(cfg BasicAuthConfig) core.Middleware {
	realm := cfg.Realm
	if realm == "" {
		realm = "Restricted"
	}
	for _, r := range realm {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\\' {
			panic("middleware: BasicAuth realm must not contain quotes, backslashes or control characters")
		}
	}
	challenge := `Basic realm="` + realm + `", charset="UTF-8"`

	hashes := make(map[string][32]byte, len(cfg.Users))
	for u, p := range cfg.Users {
		if p != "" {
			hashes[u] = sha256.Sum256([]byte(p))
		}
	}
	dummy := sha256.Sum256([]byte("goichi-basicauth-no-such-user"))

	valid := cfg.Validator
	if valid == nil {
		valid = func(user, password string) bool {
			want, ok := hashes[user]
			if !ok {
				want = dummy
			}
			got := sha256.Sum256([]byte(password))
			return subtle.ConstantTimeCompare(got[:], want[:]) == 1 && ok
		}
	}
	reject := cfg.ErrorHandler
	if reject == nil {
		reject = func(c *core.Context) error {
			c.RequestCtx.Response.Header.Set("WWW-Authenticate", challenge)
			return c.Status(core.StatusUnauthorized).JSON(map[string]string{"error": "unauthorized"})
		}
	}

	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			user, password, ok := parseBasic(c.RequestCtx.Request.Header.Peek("Authorization"))
			if !ok || !valid(user, password) {
				return reject(c)
			}
			c.SetPrivate()
			c.Set(BasicAuthUserKey, user)
			return next(c)
		}
	}
}

func parseBasic(h []byte) (user, password string, ok bool) {
	const prefix = "basic "
	if len(h) < len(prefix) || !strings.EqualFold(string(h[:len(prefix)]), prefix) {
		return "", "", false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(h[len(prefix):])))
	if err != nil {
		return "", "", false
	}
	user, password, ok = strings.Cut(string(raw), ":")
	return user, password, ok
}
