package goichi

import "strings"

type Group struct {
	prefix      string
	router      *Router
	middlewares []Middleware
}

// Group returns a nested group whose prefix and middleware extend this one.
func (g *Group) Group(prefix string, m ...Middleware) *Group {
	parent := strings.TrimSuffix(g.prefix, "/")
	child := "/" + strings.TrimPrefix(prefix, "/")
	return &Group{
		prefix: parent + child,
		router: g.router,
		// merge copies into a fresh slice: appending directly to g.middlewares
		// would let sibling groups share a backing array and overwrite each
		// other's middleware.
		middlewares: g.merge(m),
	}
}

func (g *Group) GET(path string, h Handler, m ...Middleware) *Route {
	return g.router.addRoute("GET", g.fullPath(path), h, g.merge(m)...)
}

func (g *Group) POST(path string, h Handler, m ...Middleware) *Route {
	return g.router.addRoute("POST", g.fullPath(path), h, g.merge(m)...)
}

func (g *Group) PUT(path string, h Handler, m ...Middleware) *Route {
	return g.router.addRoute("PUT", g.fullPath(path), h, g.merge(m)...)
}

func (g *Group) PATCH(path string, h Handler, m ...Middleware) *Route {
	return g.router.addRoute("PATCH", g.fullPath(path), h, g.merge(m)...)
}

func (g *Group) DELETE(path string, h Handler, m ...Middleware) *Route {
	return g.router.addRoute("DELETE", g.fullPath(path), h, g.merge(m)...)
}

func (g *Group) HEAD(path string, h Handler, m ...Middleware) *Route {
	return g.router.addRoute("HEAD", g.fullPath(path), h, g.merge(m)...)
}

func (g *Group) OPTIONS(path string, h Handler, m ...Middleware) *Route {
	return g.router.addRoute("OPTIONS", g.fullPath(path), h, g.merge(m)...)
}

// NotFound answers the requests below the group's prefix that no route takes, behind
// the group's middleware. Without it they skip that middleware, as the app answers
// them, and a client without a token learns from a 404 which paths do not exist:
//
//	admin := app.Group("/admin", auth)
//	admin.NotFound(nil) // 401 without a token, for paths that do not exist too
//
// The status is already 404 when h runs. A nil h leaves the answer to the app's
// SetNotFound, and a path that exists for other methods is always answered by
// SetMethodNotAllowed, also behind the group's middleware. An OPTIONS request to a path that
// exists is still answered with 204. SetJWTAuth does not run here: give the
// group middleware.JWT. Of nested groups the innermost with a NotFound answers;
// a second NotFound for the same prefix panics.
func (g *Group) NotFound(h Handler) {
	g.router.addUnknown(g.fullPath(""), h, g.merge(nil))
}

func (g *Group) ANY(path string, h Handler, m ...Middleware) Routes {
	methods := []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "HEAD"}
	routes := make(Routes, len(methods))
	for i, method := range methods {
		routes[i] = g.router.addRoute(method, g.fullPath(path), h, g.merge(m)...)
	}
	return routes
}

func (g *Group) Static(prefix, root string) {
	g.router.Static(g.prefix+prefix, root)
}

func (g *Group) fullPath(path string) string {
	prefix := strings.TrimSuffix(g.prefix, "/")
	if path == "" || path == "/" {
		if prefix == "" {
			return "/"
		}
		return prefix
	}
	p := "/" + strings.TrimPrefix(path, "/")
	return prefix + p
}

func (g *Group) merge(m []Middleware) []Middleware {
	merged := make([]Middleware, 0, len(g.middlewares)+len(m))
	merged = append(merged, g.middlewares...)
	return append(merged, m...)
}
