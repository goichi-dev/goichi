//go:build js && wasm

package workers

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"strconv"
	"strings"
	"syscall/js"
	"time"

	"github.com/goichi-dev/goichi"
	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/logtext"
)

const (
	pbkdf2Size       = 32
	pbkdf2Iterations = 100_000
)

// RateLimiterConfig configures RateLimiter.
type RateLimiterConfig struct {
	// Binding is the name of an entry under ratelimits in the wrangler configuration,
	// which also holds the limit and its period. It is required.
	Binding string
	// Key says who sent the request, such as the user a token names. An empty key
	// falls back to the address of the client. Keys are hashed before they are sent.
	//
	// With a key the client chooses freely, such as the user name of a login form,
	// anyone can use up the budget of someone else.
	Key func(c goichi.Context) string
	// RetryAfter is what a client over the limit is told to wait. Set it to the
	// period of the binding. Defaults to one minute.
	RetryAfter time.Duration
}

// RateLimiter answers clients over the limit of a ratelimits binding with 429 and a
// Retry-After header. Clients are told apart by Context.ClientIP, IPv6 clients by
// their /64, as middleware.RateLimit does it.
//
// Cloudflare counts in each of its locations for itself and not to the request, so it
// stops floods and is no exact budget. A binding that is missing is answered 500; one
// that fails lets the request through and is logged.
func RateLimiter(cfg RateLimiterConfig) goichi.Middleware {
	if cfg.Binding == "" {
		panic("workers: RateLimiter needs a Binding")
	}
	if cfg.RetryAfter <= 0 {
		cfg.RetryAfter = time.Minute
	}
	wait := strconv.FormatInt(int64((cfg.RetryAfter+time.Second-1)/time.Second), 10)
	return func(next goichi.Handler) goichi.Handler {
		return func(c goichi.Context) error {
			allowed, err := await(host.Call("limit", cfg.Binding, limitKey(c, cfg.Key)))
			switch {
			case err != nil:
				log.Printf("[ERROR] rate limit %q failed, the request goes on: %v", cfg.Binding, logtext.Value(err))
			case allowed.IsUndefined():
				return missing("ratelimits", cfg.Binding)
			case !allowed.Truthy():
				c.SetHeader("Retry-After", wait)
				return c.Status(core.StatusTooManyRequests).JSON(goichi.Map{"error": "too many requests, slow down"})
			}
			return next(c)
		}
	}
}

// limitKey writes a key as the stores of middleware.RateLimiter get it: the letter
// keeps a name that looks like an address apart from the address.
func limitKey(c goichi.Context, named func(goichi.Context) string) string {
	if named != nil {
		if name := named(c); name != "" {
			sum := sha256.Sum256([]byte(name))
			return "k" + hex.EncodeToString(sum[:16])
		}
	}
	ip := c.ClientIP()
	b := ip.As16()
	if ip.Is6() && !ip.Is4In6() {
		clear(b[8:])
	}
	return "i" + hex.EncodeToString(b[:])
}

func missing(kind, name string) error {
	return fmt.Errorf("workers: the Worker has no %s binding %q", kind, name)
}

// Assets answers with the file the static assets binding has for the URL of the
// request. The status is the one of the binding, 200 for a single page app that asks
// for a path of its own, also as the NotFound handler of a Router:
//
//	r.NotFound = func(c goichi.Context) error {
//		return workers.Assets(c, "ASSETS")
//	}
//
// Other methods than GET and HEAD are answered 404. A redirect of the binding goes to
// the client. A binding that is missing is an error.
func Assets(c goichi.Context, binding string) error {
	method := c.Method()
	if method != "GET" && method != "HEAD" {
		return core.WriteJSONError(c.Status(core.StatusNotFound).RequestCtx, "not found")
	}
	res, err := await(host.Call("asset", binding, method))
	if err != nil {
		return fmt.Errorf("workers: Assets: %w", err)
	}
	if res.IsUndefined() {
		return missing("assets", binding)
	}
	c.Status(res.Get("status").Int())
	fill(c, res)
	return nil
}

// fill gives the answer of c the headers and the body of res.
func fill(c goichi.Context, res js.Value) {
	c.RequestCtx.Response.Header.SetNoDefaultContentType(true)
	for line := range strings.Lines(res.Get("head").String()) {
		key, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), ":")
		c.RequestCtx.Response.Header.Set(key, value)
	}
	if body := res.Get("body"); body.Truthy() {
		c.RequestCtx.Response.SetBodyStream(&asset{body: body}, -1)
	}
}

// asset is a ReadableStream. It goes back to the runtime without passing through the
// program, unless a middleware reads it.
type asset struct {
	body   js.Value
	reader js.Value
	rest   []byte
}

func (a *asset) Read(p []byte) (int, error) {
	if a.reader.IsUndefined() {
		a.reader = a.body.Call("getReader")
	}
	for len(a.rest) == 0 {
		next, err := await(a.reader.Call("read"))
		if err != nil {
			return 0, err
		}
		if next.Get("done").Bool() {
			return 0, io.EOF
		}
		a.rest = fromJS(next.Get("value"))
	}
	n := copy(p, a.rest)
	a.rest = a.rest[n:]
	return n, nil
}

// PBKDF2 derives 32 bytes from a password with PBKDF2-HMAC-SHA-256. The runtime
// computes it, which takes far less CPU than Go does in WebAssembly. Give every
// password a random salt of 16 bytes. Cloudflare allows 100,000 iterations at most, so
// more are an error, also where wrangler dev would take them.
func PBKDF2(password, salt []byte, iterations int) ([]byte, error) {
	if iterations <= 0 || iterations > pbkdf2Iterations {
		return nil, fmt.Errorf("workers: PBKDF2: %d iterations, want 1 to %d", iterations, pbkdf2Iterations)
	}
	key, err := await(host.Call("pbkdf2", bytesOf(password), bytesOf(salt), iterations))
	if err != nil {
		return nil, fmt.Errorf("workers: PBKDF2: %w", err)
	}
	return fromJS(key), nil
}

// VerifyPBKDF2 reports whether PBKDF2 of password is want, in a time that does not
// tell how much of it is right. A want of another length than 32 bytes is an error.
func VerifyPBKDF2(password, salt []byte, iterations int, want []byte) (bool, error) {
	if len(want) != pbkdf2Size {
		return false, fmt.Errorf("workers: VerifyPBKDF2: want has %d bytes, not %d", len(want), pbkdf2Size)
	}
	got, err := PBKDF2(password, salt, iterations)
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}
