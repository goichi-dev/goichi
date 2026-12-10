package protocol

import (
	"github.com/valyala/fasthttp"
	"net/http"
)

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
