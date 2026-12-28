package goichi

import (
	"fmt"

	"github.com/valyala/fasthttp"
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
// JSON body, or nil for an answer without one. For status 200 it takes the place of
// ResponseModel, and on a typed handler that of what its Out says about that status.
// It panics when status is not between 100 and 599.
func (r *Route) ResponseAt(status int, model any) *Route {
	if status < fasthttp.StatusContinue || status > 599 {
		panic(fmt.Sprintf("goichi: ResponseAt(%d) of %s %s: no such status", status, r.info.Method, r.info.Path))
	}
	if r.info.Responses == nil {
		r.info.Responses = map[int]any{}
	}
	r.info.Responses[status] = model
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

func (r *Route) noAuth() *Route {
	r.info.NoAuth = true
	return r
}

func (r *Route) HideDoc() *Route {
	r.info.HideDoc = true
	return r
}
