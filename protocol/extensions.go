package protocol

import (
	"github.com/valyala/fasthttp"
	"net/http"
)

// Switchable is implemented by protocols that can be switched off in their
// configuration. One that is off is not mounted on a shared port either.
type Switchable interface {
	ProtocolHandler
	IsEnabled() bool
}

type FastHTTPAware interface {
	ProtocolHandler
	SetFastHTTPOuterMiddleware(func(next fasthttp.RequestHandler) fasthttp.RequestHandler)
}

type FastHTTPHandlerAware interface {
	ProtocolHandler
	Handler() func(ctx *fasthttp.RequestCtx)
}

type HTTPHandlerAware interface {
	ProtocolHandler
	HTTPHandler() http.Handler
}
