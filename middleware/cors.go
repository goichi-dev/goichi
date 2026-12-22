package middleware

import (
	"github.com/goichi-dev/goichi/core"
	"strings"
)

// CORSConfig controls cross-origin access. No origin is allowed until
// AllowOrigins or AllowOriginFunc is set.
type CORSConfig struct {
	AllowOrigins []string
	// AllowOriginFunc decides on an origin AllowOrigins does not list, such as
	// "https://app.example.com". Compare the whole origin: a check for a suffix
	// without its leading dot also allows https://evilexample.com. It is never
	// called for a request without an Origin header or for the origin "null",
	// which any site can send from a sandboxed frame. It runs on every
	// cross-origin request and must be safe for concurrent use.
	AllowOriginFunc func(origin string) bool
	// AllowMethods lists the methods a page may use besides GET, HEAD and POST,
	// which browsers always allow. Empty in a CORSConfig of your own allows no
	// others.
	AllowMethods []string
	// AllowHeaders lists the request headers a page may send. Browsers do not
	// count Authorization as part of "*", and take "*" literally on a request
	// with credentials: list the headers by name.
	AllowHeaders []string
	// ExposeHeaders lists the response headers a page may read besides the few
	// browsers always allow, such as Content-Disposition or X-Request-ID.
	ExposeHeaders []string
	// AllowCredentials lets the allowed origins send cookies and read the
	// answer, so each of them can act as the signed-in user. Leave it off when
	// the client sends a token in a header of its own.
	AllowCredentials bool
	MaxAge           int
}

// DefaultCORSConfig allows the common methods and headers but no origin.
var DefaultCORSConfig = CORSConfig{
	AllowOrigins: []string{}, // require explicit configuration in production
	AllowMethods: []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
	AllowHeaders: []string{"Origin", "Content-Type", "Authorization", "Accept"},
	MaxAge:       86400,
}

// CORS answers preflight requests and adds the access-control headers. The
// router dispatches OPTIONS to this middleware automatically, so preflight works
// without declaring OPTIONS routes. It panics when AllowCredentials is combined
// with the origin "*" or "null", which would open the app to every site.
func CORS(cfg ...CORSConfig) core.Middleware {
	c := DefaultCORSConfig
	if len(cfg) > 0 {
		c = cfg[0]
	}
	if c.AllowCredentials {
		for _, o := range c.AllowOrigins {
			if o == "*" || o == "null" {
				panic("middleware: CORS cannot allow credentials from the origin " + o + ", list the origins instead")
			}
		}
	}

	methods := strings.Join(c.AllowMethods, ", ")
	headers := strings.Join(c.AllowHeaders, ", ")
	exposed := strings.Join(c.ExposeHeaders, ", ")

	return func(next core.Handler) core.Handler {
		return func(ctx *core.Context) error {
			origin := ctx.RequestCtx.Request.Header.PeekCanonical(keyOrigin)

			allowed := ""
			for _, o := range c.AllowOrigins {
				if o == "*" || o == string(origin) {
					allowed = o
					break
				}
			}

			if allowed == "" && c.AllowOriginFunc != nil && len(origin) > 0 && string(origin) != "null" {
				if o := string(origin); c.AllowOriginFunc(o) {
					allowed = o
				}
			}

			// Responses vary by Origin whenever the allowlist is origin-specific,
			// so shared caches must not serve one origin's response to another.
			ctx.RequestCtx.Response.Header.Add("Vary", "Origin")

			if allowed != "" {
				ctx.RequestCtx.Response.Header.Set("Access-Control-Allow-Origin", allowed)
				ctx.RequestCtx.Response.Header.Set("Access-Control-Allow-Methods", methods)
				ctx.RequestCtx.Response.Header.Set("Access-Control-Allow-Headers", headers)
				if exposed != "" {
					ctx.RequestCtx.Response.Header.Set("Access-Control-Expose-Headers", exposed)
				}
				if c.AllowCredentials {
					ctx.RequestCtx.Response.Header.Set("Access-Control-Allow-Credentials", "true")
				}

				if c.MaxAge > 0 {
					ctx.RequestCtx.Response.Header.Set("Access-Control-Max-Age",
						strings.Join([]string{itoa(c.MaxAge)}, ""))
				}
			}

			if string(ctx.RequestCtx.Method()) == "OPTIONS" {
				ctx.RequestCtx.SetStatusCode(core.StatusNoContent)
				return nil
			}

			return next(ctx)
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	buf := [20]byte{}
	pos := len(buf)
	for n > 0 {
		pos--
		buf[pos] = byte(n%10) + '0'
		n /= 10
	}
	return string(buf[pos:])
}
