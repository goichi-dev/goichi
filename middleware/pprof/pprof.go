// Package pprof serves Go's runtime profiles from a goichi app. It is kept out
// of package middleware because importing it, like importing net/http/pprof,
// also registers the profiles on http.DefaultServeMux.
package pprof

import (
	"net"

	"github.com/goichi-dev/goichi/core"
	"github.com/valyala/fasthttp/pprofhandler"
)

var forwardHeaders = []string{"X-Forwarded-For", "X-Real-IP", "Forwarded", "CF-Connecting-IP", "True-Client-IP"}

// Config configures Handler.
type Config struct {
	// Allow decides who may read the profiles. Defaults to requests whose
	// connection comes from a loopback address and that carry no forwarding
	// header, so a reverse proxy on the same host does not open them to the
	// network.
	Allow func(c *core.Context) bool
}

// Handler serves the profiles under /debug/pprof/; mount it on both the index
// and the profiles beneath it:
//
//	h := pprof.Handler()
//	app.GET("/debug/pprof", h)
//	app.GET("/debug/pprof/*", h)
//
// Profiles reveal memory contents, goroutine stacks and the command line, and
// a CPU profile or trace keeps the server busy for its duration. By default
// only local requests are answered; anyone else gets 404. To allow remote use,
// set Allow and put authentication in front, for example BasicAuth.
func Handler(cfg ...Config) core.Handler {
	allow := localOnly
	if len(cfg) > 0 && cfg[0].Allow != nil {
		allow = cfg[0].Allow
	}
	return func(c *core.Context) error {
		if !allow(c) {
			return c.Status(core.StatusNotFound).JSON(map[string]string{"error": "not found"})
		}
		pprofhandler.PprofHandler(c.RequestCtx)
		return nil
	}
}

func localOnly(c *core.Context) bool {
	addr, ok := c.RequestCtx.RemoteAddr().(*net.TCPAddr)
	if !ok || !addr.IP.IsLoopback() {
		return false
	}
	for _, h := range forwardHeaders {
		if len(c.RequestCtx.Request.Header.Peek(h)) > 0 {
			return false
		}
	}
	return true
}
