package goichi

import (
	"errors"
	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/detached"
	"github.com/goichi-dev/goichi/internal/logtext"
	"github.com/goichi-dev/goichi/internal/reqctx"
	"github.com/goichi-dev/goichi/protocol"
	"github.com/valyala/fasthttp"
	"log"
	"slices"
	"strings"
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
// and never run it; the app logs a warning when it starts one. Register it before
// Listen.
func (a *App) UseProtocol(m ...ProtocolFastHTTPMiddleware) {
	for _, mw := range m {
		a.protocolMiddlewares = append(a.protocolMiddlewares, protocolMiddleware{wrap: mw})
	}
}

// warnUncovered names the started protocols that run none of the middleware the
// application gave to UseAll or UseProtocol.
func (a *App) warnUncovered(started []protocol.ProtocolHandler) {
	if len(a.protocolMiddlewares) <= a.builtinProtocolMiddlewares {
		return
	}
	var names []string
	for _, h := range started {
		if _, covered := h.(protocol.FastHTTPAware); !covered && h.IsRunning() {
			names = append(names, h.GetName())
		}
	}
	if len(names) > 0 {
		slices.Sort(names)
		log.Printf("[WARN] Middleware of UseAll and UseProtocol does not run for %s: authentication and rate limits in it do not protect them", strings.Join(names, ", "))
	}
}

func (a *App) wrapProtocolFastHTTP(next fasthttp.RequestHandler, behindRouter bool) fasthttp.RequestHandler {
	for i := len(a.protocolMiddlewares) - 1; i >= 0; i-- {
		if mw := a.protocolMiddlewares[i]; !mw.onRouter || !behindRouter {
			next = mw.wrap(next)
		}
	}
	return func(ctx *fasthttp.RequestCtx) {
		handLookup(ctx, a.Router.tokenLookup)
		next(ctx)
	}
}

type lookupKey struct{}

// handLookup gives middleware made by MiddlewareAsProtocol, which has no app, the
// place unified auth reads the token from.
func handLookup(ctx *fasthttp.RequestCtx, lookup string) {
	if lookup != "" {
		ctx.SetUserValue(lookupKey{}, lookup)
	}
}

func (a *App) mountProtocol(h fasthttp.RequestHandler, paths []string) {
	wrapped := sync.OnceValue(func() fasthttp.RequestHandler { return a.wrapProtocolFastHTTP(h, true) })
	if len(paths) == 0 {
		paths = []string{"/*path"}
	}
	for _, p := range paths {
		a.Router.ANY(p, func(c *Context) error {
			reqctx.Hand(c.RequestCtx, c.Context())
			withOuter(c, wrapped())
			return refuseHijack(c)
		}).HideDoc()
	}
}

type outerKey struct{}

// withOuter runs next with c where the middleware inside it finds it. Each has a
// Context of its own, but they serve one request: what one sets the others see.
func withOuter(c *Context, next fasthttp.RequestHandler) {
	c.RequestCtx.SetUserValue(outerKey{}, c)
	next(c.RequestCtx)
	c.RequestCtx.RemoveUserValue(outerKey{})
}

// passState gives to what the middleware that ran on from has set.
func passState(from, to *Context) {
	to.Locals, to.JWTClaims = from.Locals, from.JWTClaims
	if from.Private() {
		to.SetPrivate()
	}
}

// MiddlewareAsProtocol turns router middleware into middleware for UseProtocol.
// It has no app, so ClientIP in it trusts no proxy and JSON uses the default
// codec; UseAll gives m both.
func MiddlewareAsProtocol(m Middleware) ProtocolFastHTTPMiddleware {
	return asProtocol(m, nil)
}

func asProtocol(m Middleware, r *Router) ProtocolFastHTTPMiddleware {
	return func(next fasthttp.RequestHandler) fasthttp.RequestHandler {
		return func(ctx *fasthttp.RequestCtx) {
			h := func(c *Context) error {
				if c.RequestCtx != ctx {
					reqctx.Hand(c.RequestCtx, c.Context())
					handLookup(c.RequestCtx, c.TokenLookup)
				}
				withOuter(c, next)
				return refuseHijack(c)
			}
			h = m(h)
			c := &Context{RequestCtx: ctx}
			if r != nil {
				c.Codec, c.Proxies, c.TokenLookup = r.JSONCodec, r.Proxies, r.tokenLookup
			} else {
				c.TokenLookup, _ = ctx.UserValue(lookupKey{}).(string)
			}
			if given := reqctx.Handed(ctx); given != nil {
				c.SetContext(given)
			}
			defer reqctx.End(c)
			outer, _ := ctx.UserValue(outerKey{}).(*Context)
			if outer != nil {
				passState(outer, c)
			}
			err := h(c)
			if outer != nil {
				passState(c, outer)
			}
			if err != nil {
				log.Printf("[ERROR] %s %s: %v", ctx.Method(), logtext.Safe(ctx.Path()), logtext.Value(err))
				ctx.SetStatusCode(StatusInternalServerError)
				_ = core.WriteJSONError(ctx, "internal server error")
			}
		}
	}
}

// refuseHijack answers a WebSocket upgrade accepted behind Timeout with an
// error: the handler had a copy of the request, without the connection.
func refuseHijack(c *Context) error {
	if !c.RequestCtx.Hijacked() || !detached.Is(c.Context()) {
		return nil
	}
	c.RequestCtx.Response.Reset()
	return errors.New("the Timeout middleware cannot wrap a WebSocket server")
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
