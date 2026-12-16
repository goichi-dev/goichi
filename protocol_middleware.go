package goichi

import (
	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/logtext"
	"github.com/goichi-dev/goichi/internal/reqctx"
	"github.com/goichi-dev/goichi/protocol"
	"github.com/valyala/fasthttp"
	"log"
	"sync"
)

type ProtocolFastHTTPMiddleware func(next fasthttp.RequestHandler) fasthttp.RequestHandler

type protocolMiddleware struct {
	wrap     ProtocolFastHTTPMiddleware
	onRouter bool
}

// UseProtocol registers middleware in front of the WebSocket, GraphQL and MCP
// HTTP servers, on a port of their own and on the shared one. ConnectServer gets
// it only on the shared port. gRPC, MQTT, raw MCP and the TCP proxy are not HTTP
// and never run it. Register it before Listen.
func (a *App) UseProtocol(m ...ProtocolFastHTTPMiddleware) {
	for _, mw := range m {
		a.protocolMiddlewares = append(a.protocolMiddlewares, protocolMiddleware{wrap: mw})
	}
}

func (a *App) wrapProtocolFastHTTP(next fasthttp.RequestHandler, behindRouter bool) fasthttp.RequestHandler {
	for i := len(a.protocolMiddlewares) - 1; i >= 0; i-- {
		if mw := a.protocolMiddlewares[i]; !mw.onRouter || !behindRouter {
			next = mw.wrap(next)
		}
	}
	return next
}

func (a *App) mountProtocol(h fasthttp.RequestHandler, paths []string) {
	wrapped := sync.OnceValue(func() fasthttp.RequestHandler { return a.wrapProtocolFastHTTP(h, true) })
	if len(paths) == 0 {
		paths = []string{"/*path"}
	}
	for _, p := range paths {
		a.Router.ANY(p, func(c *Context) error {
			reqctx.Hand(c.RequestCtx, c.Context())
			wrapped()(c.RequestCtx)
			return nil
		}).HideDoc()
	}
}

func MiddlewareAsProtocol(m Middleware) ProtocolFastHTTPMiddleware {
	return func(next fasthttp.RequestHandler) fasthttp.RequestHandler {
		return func(ctx *fasthttp.RequestCtx) {
			h := func(c *Context) error {
				next(ctx)
				return nil
			}
			h = m(h)
			c := &Context{RequestCtx: ctx}
			if err := h(c); err != nil {
				log.Printf("[ERROR] %s %s: %v", ctx.Method(), logtext.Safe(ctx.Path()), logtext.Value(err))
				ctx.SetStatusCode(StatusInternalServerError)
				_ = core.WriteJSONError(ctx, "internal server error")
			}
		}
	}
}

func (a *App) registerProtocolHooks(handler protocol.ProtocolHandler) {
	sw, ok := handler.(protocol.Switchable)
	if a.Config.Server.EnablePortMultiplexing && (!ok || sw.IsEnabled()) {
		// If it's an HTTP protocol, mount it on the main router
		if fa, ok := handler.(protocol.FastHTTPHandlerAware); ok {
			a.mountProtocol(fa.Handler(), handler.GetPaths())
		} else if ha, ok := handler.(protocol.HTTPHandlerAware); ok {
			a.mountProtocol(reqctx.Handler(ha.HTTPHandler(), nil), handler.GetPaths())
		}
	}

	if fa, ok := handler.(protocol.FastHTTPAware); ok {
		fa.SetFastHTTPOuterMiddleware(func(next fasthttp.RequestHandler) fasthttp.RequestHandler {
			return a.wrapProtocolFastHTTP(next, false)
		})
	}
}
