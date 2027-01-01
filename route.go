package goichi

import (
	"fmt"
	"slices"

	"github.com/valyala/fasthttp"

	"github.com/goichi-dev/goichi/internal/autodoc"
)

type Route struct {
	info *RouteInfo
}

type Routes []*Route

func newRoute(info *RouteInfo) *Route {
	return &Route{info: info}
}

func (rs Routes) Summary(s string) Routes {
	for _, r := range rs {
		r.Summary(s)
	}
	return rs
}

// Description is Route.Description for every route.
func (rs Routes) Description(s string) Routes {
	for _, r := range rs {
		r.Description(s)
	}
	return rs
}

func (rs Routes) Tags(tags ...string) Routes {
	for _, r := range rs {
		r.Tags(tags...)
	}
	return rs
}

func (rs Routes) ResponseModel(model any) Routes {
	for _, r := range rs {
		r.ResponseModel(model)
	}
	return rs
}

// ResponseAt is Route.ResponseAt for every route.
func (rs Routes) ResponseAt(status int, model any) Routes {
	for _, r := range rs {
		r.ResponseAt(status, model)
	}
	return rs
}

func (rs Routes) RequestModel(model any) Routes {
	for _, r := range rs {
		r.RequestModel(model)
	}
	return rs
}

func (rs Routes) NoAuth() Routes {
	for _, r := range rs {
		r.NoAuth()
	}
	return rs
}

func (rs Routes) HideDoc() Routes {
	for _, r := range rs {
		r.HideDoc()
	}
	return rs
}

func (r *Route) ContentType(ct string) *Route {
	r.info.ContentType = ct
	return r
}

func (rs Routes) ContentType(ct string) Routes {
	for _, r := range rs {
		r.ContentType(ct)
	}
	return rs
}

func (r *Route) Summary(s string) *Route {
	r.info.Summary = s
	return r
}

// Description is a longer text about the route for the API reference, which shows
// it as Markdown.
func (r *Route) Description(s string) *Route {
	r.info.Description = s
	return r
}

func (r *Route) Tags(tags ...string) *Route {
	r.info.Tags = tags
	return r
}

func (r *Route) ResponseModel(model any) *Route {
	r.info.ResponseModel = model
	return r
}

// ResponseAt documents another answer of the route: a status and the type of its
// JSON body, or nil for an answer without one. Name several types when the body is
// one of them. For status 200 it takes the place of ResponseModel, and on a typed
// handler that of what its Out says about that status. On a typed handler that
// returns a Reply, a status from 200 to 299 also takes the place of the method's
// default, such as 201 of a POST: name that one too when h leaves Status at 0.
// It panics when status is not between 100 and 599.
func (r *Route) ResponseAt(status int, models ...any) *Route {
	if status < fasthttp.StatusContinue || status > 599 {
		panic(fmt.Sprintf("goichi: ResponseAt(%d) of %s %s: no such status", status, r.info.Method, r.info.Path))
	}
	if r.info.Responses == nil {
		r.info.Responses = map[int]any{}
	}
	switch len(models) {
	case 0:
		r.info.Responses[status] = nil
	case 1:
		r.info.Responses[status] = models[0]
	default:
		if slices.Contains(models, nil) {
			panic(fmt.Sprintf("goichi: ResponseAt(%d) of %s %s: nil among several types", status, r.info.Method, r.info.Path))
		}
		r.info.Responses[status] = autodoc.AnyOf(slices.Clone(models))
	}
	return r
}

// ResponseContentType is the Content-Type of what a typed handler returns as []byte
// or string, such as image/png, in the answer and in the document. Without it that is
// application/octet-stream or text/plain. For []byte a Content-Type the handler itself
// has set comes first; a string always has the type of its route. It panics on any
// other route, and when ct is empty.
func (r *Route) ResponseContentType(ct string) *Route {
	if r.info.bodyType == nil {
		panic(fmt.Sprintf("goichi: ResponseContentType of %s %s: not a typed handler that returns []byte or string", r.info.Method, r.info.Path))
	}
	if ct == "" {
		panic(fmt.Sprintf("goichi: ResponseContentType of %s %s is empty", r.info.Method, r.info.Path))
	}
	*r.info.bodyType = ct
	return r
}

func (r *Route) RequestModel(model any) *Route {
	r.info.RequestModel = model
	return r
}

// NoAuth exempts the route from unified JWT auth. Without a key in Config.JWT or
// SetJWTAuth every route is open, and an app that marks one refuses to start.
func (r *Route) NoAuth() *Route {
	r.info.optsOut = true
	return r.noAuth()
}

// NoAuthDoc shows the route without a lock in the documents of an app that checks
// its callers with middleware of its own, which DocsConfig.Security tells the
// documents about. It changes nothing for a request. An app with unified JWT auth
// that marks a route so refuses to start: NoAuth is the one to use there.
func (r *Route) NoAuthDoc() *Route {
	r.info.noAuthDoc = true
	return r
}

func (rs Routes) NoAuthDoc() Routes {
	for _, r := range rs {
		r.NoAuthDoc()
	}
	return rs
}

func (r *Route) noAuth() *Route {
	r.info.NoAuth = true
	return r
}

func (r *Route) HideDoc() *Route {
	r.info.HideDoc = true
	return r
}
