package middleware

import (
	"fmt"
	"net/url"

	"github.com/goichi-dev/goichi/core"
)

// CSRFConfig configures CSRF.
type CSRFConfig struct {
	// TrustedOrigins are other origins allowed to send state-changing requests,
	// each written as scheme://host[:port], e.g. "https://admin.example.com".
	TrustedOrigins []string
	// ErrorHandler answers a rejected request. Defaults to 403 with a JSON error.
	ErrorHandler func(c *core.Context) error
}

// CSRF rejects cross-origin state-changing requests from browsers, the same
// check as net/http's CrossOriginProtection. GET, HEAD and OPTIONS always pass.
// Any other method passes when the browser's Sec-Fetch-Site says same-origin
// or none (typed in, bookmarked); failing that header, when the Origin's host
// equals the Host header; when neither header is present, which is a client
// other than a browser and so not a CSRF risk; or when Origin is one of
// TrustedOrigins. Everything else gets 403. It needs no tokens or state, and
// protects cookie sessions without changes to forms.
//
// GET and HEAD routes must not change state, or they stay open to CSRF. CSRF
// panics on a TrustedOrigins entry that is not a bare origin.
//
// A site that gives its own name the address of the app (DNS rebinding) is the
// same origin to a browser and passes. AllowedHosts stops it.
func CSRF(cfg ...CSRFConfig) core.Middleware {
	var c CSRFConfig
	if len(cfg) > 0 {
		c = cfg[0]
	}
	trusted := make(map[string]bool, len(c.TrustedOrigins))
	for _, o := range c.TrustedOrigins {
		if err := checkOrigin(o); err != nil {
			panic(err)
		}
		trusted[o] = true
	}
	reject := c.ErrorHandler
	if reject == nil {
		reject = func(ctx *core.Context) error {
			return ctx.Status(core.StatusForbidden).JSON(map[string]string{"error": "cross-origin request rejected"})
		}
	}

	return func(next core.Handler) core.Handler {
		return func(ctx *core.Context) error {
			switch string(ctx.RequestCtx.Method()) {
			case "GET", "HEAD", "OPTIONS":
				return next(ctx)
			}
			h := &ctx.RequestCtx.Request.Header
			origin := h.Peek("Origin")
			switch string(h.Peek("Sec-Fetch-Site")) {
			case "":
			case "same-origin", "none":
				return next(ctx)
			default:
				if len(origin) > 0 && trusted[string(origin)] {
					return next(ctx)
				}
				return reject(ctx)
			}
			if len(origin) == 0 {
				return next(ctx)
			}
			if o, err := url.Parse(string(origin)); err == nil && o.Host != "" && o.Host == string(ctx.RequestCtx.Host()) {
				return next(ctx)
			}
			if trusted[string(origin)] {
				return next(ctx)
			}
			return reject(ctx)
		}
	}
}

func checkOrigin(origin string) error {
	u, err := url.Parse(origin)
	if err != nil {
		return fmt.Errorf("middleware: invalid CSRF trusted origin %q: %w", origin, err)
	}
	if u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("middleware: invalid CSRF trusted origin %q: scheme and host are required", origin)
	}
	if u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return fmt.Errorf("middleware: invalid CSRF trusted origin %q: only scheme://host[:port] is allowed", origin)
	}
	return nil
}
