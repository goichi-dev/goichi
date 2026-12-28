package middleware

import (
	"strconv"
	"strings"

	"github.com/goichi-dev/goichi/core"
)

// HTTPSRedirect answers a request that came over plain HTTP with 308 Permanent
// Redirect to the same host, path and query over HTTPS on port, normally 443. A
// request that is HTTPS already (see Context.IsHTTPS) goes on to its handler.
//
// Give the plain port an app of its own, next to the one that serves HTTPS:
//
//	plain := goichi.New()
//	plain.Use(middleware.HTTPSRedirect(443))
//	go func() { log.Fatal(plain.Listen(":80")) }()
//
// It sends people who typed an address to HTTPS and does not enforce it: on the plain
// port a client gets past it by claiming X-Forwarded-Proto: https, so serve nothing else there.
//
// A missing or malformed Host header gets 400. The target is the host the client
// asked for, so put AllowedHosts first when a cache or a proxy could store the answer.
// HTTPSRedirect panics on a port outside 1 to 65535.
func HTTPSRedirect(port int) core.Middleware {
	if port < 1 || port > 65535 {
		panic("middleware.HTTPSRedirect: port " + strconv.Itoa(port) + " is outside 1 to 65535")
	}
	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			if c.IsHTTPS() {
				return next(c)
			}
			host, ok := hostName(c.RequestCtx.Host())
			if !ok {
				return c.BadRequest("invalid host")
			}
			if strings.Contains(host, ":") {
				host = "[" + host + "]"
			}
			if port != 443 {
				host += ":" + strconv.Itoa(port)
			}
			target := c.RequestCtx.Request.Header.RequestURI()
			if len(target) == 0 || target[0] != '/' {
				target = c.RequestCtx.URI().RequestURI()
			}
			resp := &c.RequestCtx.Response
			resp.ResetBody()
			resp.SetStatusCode(core.StatusPermanentRedirect)
			resp.Header.Set("Location", "https://"+host+string(target))
			return nil
		}
	}
}
