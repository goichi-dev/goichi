// Package origin says whether a page may open a WebSocket.
package origin

import (
	"log"
	"strings"

	"github.com/valyala/fasthttp"
)

// Allowed defends against cross-site WebSocket hijacking: a browser sends the cookies of a
// site for a WebSocket that any page opens. Without a list the Origin has to be the host of
// the request. Clients that are not browsers send no Origin.
func Allowed(ctx *fasthttp.RequestCtx, allowed []string) bool {
	origin := strings.TrimSpace(string(ctx.Request.Header.Peek("Origin")))
	if origin == "" {
		return true
	}
	for _, o := range allowed {
		if o == "*" || strings.EqualFold(o, origin) {
			return true
		}
	}
	if len(allowed) == 0 {
		from := origin
		if _, host, ok := strings.Cut(origin, "://"); ok {
			from = host
		}
		if from != "" && strings.EqualFold(from, string(ctx.Host())) {
			return true
		}
	}
	log.Printf("[WebSocket] Rejected connection from disallowed origin: %q", origin)
	return false
}
