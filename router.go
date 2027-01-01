package goichi

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"unsafe"

	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/logtext"
	"github.com/goichi-dev/goichi/internal/reqctx"
	"github.com/valyala/fasthttp"
)

var (
	contextPool     = sync.Pool{New: func() any { return new(pooledContext) }}
	anyMethods      = []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "HEAD"}
	standardMethods = [...]string{"GET", "POST", "PUT", "DELETE", "PATCH", "HEAD", "OPTIONS"}
)

const (
	allowLocalsKey = "goichi.allow"
	staticIndex    = "index.html"
)

// Router matches incoming requests against a radix tree per HTTP method and
// invokes the registered handler.
//
// Handlers are not composed with their middleware at registration time. The
// whole table is compiled once, on the first request or on an explicit Build
// call, so that middleware registered with Use after a route was declared still
// applies to it.
type Router struct {
	trees       map[string]*node
	standard    [len(standardMethods)]*node
	middlewares []Middleware

	// authMiddleware is kept out of middlewares so that routes marked NoAuth
	// can opt out of it while still receiving every other global middleware.
	authMiddleware Middleware

	entries []*routeEntry
	unknown []unknownPaths
	areas   *node

	// Routes describes every registered route. It backs the generated OpenAPI
	// document and is safe to read after registration.
	Routes []*RouteInfo

	// ErrorHandler, when set, receives any error returned by a handler.
	ErrorHandler core.ErrorHandler

	// NotFound, when set, answers a request no route matches, and
	// MethodNotAllowed one whose path exists for other methods. The status (404
	// or 405) and the Allow header are already set; the global middleware runs
	// around them, but not JWT auth. Set them before the app starts serving.
	NotFound         Handler
	MethodNotAllowed Handler

	// JSONCodec, when set, is handed to every request's Context.
	JSONCodec *core.JSONCodec

	// Validator, when set, is handed to every request's Context for Bind.
	Validator func(v any) error

	// Proxies, when set, is handed to every request's Context for ClientIP.
	Proxies *core.ProxyTrust

	// tokenLookup is handed to every request's Context as TokenLookup.
	tokenLookup string

	// StrictSlash distinguishes "/users" from "/users/" when true. When false
	// (the default) a trailing slash is ignored.
	StrictSlash bool

	// CaseSensitive matches literal path segments exactly when true. When false
	// (the default) "/Users" also matches a "/users" route. Parameter values
	// always keep their original casing.
	CaseSensitive bool

	buildOnce sync.Once
	fallback  *fallbackHandlers
	answer    core.ErrorHandler
	requests  *reqctx.Server
}

type pooledContext struct {
	ctx    core.Context
	params [8]capture
}

// routeEntry is a route as declared by the caller, before middleware is applied.
type routeEntry struct {
	method  string
	path    string
	handler Handler
	mws     []Middleware
	info    *RouteInfo
}

// fallbackHandlers hold the compiled chains used when no route matches, so that
// global middleware (CORS, logging, security headers) still runs on 404, 405 and
// automatic OPTIONS responses.
type fallbackHandlers struct {
	notFound   Handler
	notAllowed Handler
	options    Handler
}

// unknownPaths is a group that answers the requests no route of it takes.
type unknownPaths struct {
	prefix  string
	handler Handler
	mws     []Middleware
}

// RouteInfo is the metadata describing a single registered route.
type RouteInfo struct {
	Method        string
	Path          string
	Summary       string
	Description   string
	Tags          []string
	ResponseModel any
	Responses     map[int]any
	RequestModel  any
	NoAuth        bool
	HideDoc       bool
	ContentType   string

	in, out   reflect.Type
	bodyType  *string
	optsOut   bool
	noAuthDoc bool
}

// NewRouter returns a Router. See Router.StrictSlash and Router.CaseSensitive
// for the meaning of the two flags.
func NewRouter(strictSlash, caseSensitive bool) *Router {
	return &Router{
		trees:         make(map[string]*node),
		StrictSlash:   strictSlash,
		CaseSensitive: caseSensitive,
	}
}

// Use registers global middleware. Unlike most routers, Use may be called after
// routes have been declared; the middleware still applies to them.
func (r *Router) Use(m ...Middleware) {
	r.middlewares = append(r.middlewares, m...)
}

// setAuthMiddleware installs the middleware that routes marked NoAuth skip.
func (r *Router) setAuthMiddleware(m Middleware) {
	r.authMiddleware = m
}

// GET registers a handler for GET requests to path.
func (r *Router) GET(path string, h Handler, m ...Middleware) *Route {
	return r.addRoute("GET", path, h, m...)
}

// POST registers a handler for POST requests to path.
func (r *Router) POST(path string, h Handler, m ...Middleware) *Route {
	return r.addRoute("POST", path, h, m...)
}

// PUT registers a handler for PUT requests to path.
func (r *Router) PUT(path string, h Handler, m ...Middleware) *Route {
	return r.addRoute("PUT", path, h, m...)
}

// PATCH registers a handler for PATCH requests to path.
func (r *Router) PATCH(path string, h Handler, m ...Middleware) *Route {
	return r.addRoute("PATCH", path, h, m...)
}

// DELETE registers a handler for DELETE requests to path.
func (r *Router) DELETE(path string, h Handler, m ...Middleware) *Route {
	return r.addRoute("DELETE", path, h, m...)
}

// HEAD registers a handler for HEAD requests to path. Without one the GET route
// of the path answers them, and its body is left out.
func (r *Router) HEAD(path string, h Handler, m ...Middleware) *Route {
	return r.addRoute("HEAD", path, h, m...)
}

// OPTIONS registers a handler for OPTIONS requests to path. Without one the router
// answers them with 204 and the Allow header. A CORS preflight does not reach
// either when middleware.CORS is installed.
func (r *Router) OPTIONS(path string, h Handler, m ...Middleware) *Route {
	return r.addRoute("OPTIONS", path, h, m...)
}

// ANY registers the same handler for every common HTTP method.
func (r *Router) ANY(path string, h Handler, m ...Middleware) Routes {
	routes := make(Routes, len(anyMethods))
	for i, method := range anyMethods {
		routes[i] = r.addRoute(method, path, h, m...)
	}
	return routes
}

func (r *Router) addRoute(method, path string, h Handler, m ...Middleware) *Route {
	if path == "" {
		path = "/"
	}
	if path[0] != '/' {
		path = "/" + path
	}

	if _, err := routeKeys(r.matchPath(path)); err != nil {
		panic(err)
	}

	info := &RouteInfo{Method: method, Path: path}
	r.Routes = append(r.Routes, info)

	mws := make([]Middleware, len(m))
	copy(mws, m)

	r.entries = append(r.entries, &routeEntry{
		method:  method,
		path:    path,
		handler: h,
		mws:     mws,
		info:    info,
	})
	return newRoute(info)
}

// Build compiles the route table. It is called automatically before the first
// request; calling it earlier surfaces registration problems at startup.
func (r *Router) Build() {
	r.buildOnce.Do(r.build)
}

func (r *Router) build() {
	r.trees = make(map[string]*node, len(r.trees))
	r.answer = r.answerError

	for _, e := range r.entries {
		chain := make([]Middleware, 0, len(r.middlewares)+len(e.mws)+1)
		chain = append(chain, r.middlewares...)
		if r.authMiddleware != nil && !e.info.NoAuth {
			chain = append(chain, r.authMiddleware)
		}
		chain = append(chain, e.mws...)

		handler := e.handler
		for i := len(chain) - 1; i >= 0; i-- {
			handler = chain[i](handler)
		}
		handler = withRoute(e.path, handler)

		if r.trees[e.method] == nil {
			r.trees[e.method] = &node{path: "", nType: static}
		}
		path := r.matchPath(e.path)
		if path == "/" {
			r.trees[e.method].handler = handler
		} else {
			keys, _ := routeKeys(path)
			r.trees[e.method].insert(path[1:], handler, keys, r.foldCase())
		}
	}

	for i, m := range standardMethods {
		r.standard[i] = r.trees[m]
	}
	r.fallback = r.buildFallbacks()

	for _, u := range r.unknown {
		if r.areas == nil {
			r.areas = &node{}
		}
		handler := r.unknownHandler(u)
		path := r.matchPath(u.prefix)
		keys, _ := routeKeys(path)
		if path == "/" {
			r.areas.handler = handler
		} else {
			r.areas.insert(path[1:], handler, keys, r.foldCase())
			path += "/"
		}
		r.areas.insert(path[1:]+"*", handler, append(slices.Clone(keys), "*"), r.foldCase())
	}
}

// unknownHandler compiles the answer of a group to a path or method none of its
// routes takes: the global middleware, that of the group, then the 404 or 405.
func (r *Router) unknownHandler(u unknownPaths) Handler {
	notFound, notAllowed := u.handler, r.MethodNotAllowed
	if notFound == nil {
		notFound = r.NotFound
	}
	if notFound == nil {
		notFound = jsonNotFound
	}
	if notAllowed == nil {
		notAllowed = jsonNotAllowed
	}
	h := func(c Context) error {
		if allow, _ := c.Get(allowLocalsKey).(string); allow != "" {
			setAllowHeader(c)
			c.RequestCtx.SetStatusCode(core.StatusMethodNotAllowed)
			return notAllowed(c)
		}
		c.RequestCtx.SetStatusCode(core.StatusNotFound)
		return notFound(c)
	}
	for _, m := range slices.Backward(slices.Concat(r.middlewares, u.mws)) {
		h = m(h)
	}
	return h
}

func (r *Router) addUnknown(prefix string, h Handler, mws []Middleware) {
	path := r.matchPath(prefix)
	if _, err := routeKeys(path); err != nil {
		panic(err)
	}
	if strings.Contains(path, "*") {
		panic(fmt.Errorf("goichi: NotFound of the group %q: a prefix with a catch-all has nothing below it", prefix))
	}
	for _, u := range r.unknown {
		if have := r.matchPath(u.prefix); have == path || r.foldCase() && strings.EqualFold(have, path) {
			panic(fmt.Errorf("goichi: NotFound of the group %q is set twice", prefix))
		}
	}
	r.unknown = append(r.unknown, unknownPaths{prefix: prefix, handler: h, mws: mws})
}

func jsonNotFound(c Context) error { return core.WriteJSONError(c.RequestCtx, "not found") }

func jsonNotAllowed(c Context) error {
	return core.WriteJSONError(c.RequestCtx, "method not allowed")
}

// root returns the tree of method. The standard methods are found without
// hashing; any other method a route was registered for comes from the map.
func (r *Router) root(method []byte) *node {
	switch string(method) {
	case "GET":
		return r.standard[0]
	case "POST":
		return r.standard[1]
	case "PUT":
		return r.standard[2]
	case "DELETE":
		return r.standard[3]
	case "PATCH":
		return r.standard[4]
	case "HEAD":
		return r.standard[5]
	case "OPTIONS":
		return r.standard[6]
	}
	return r.trees[string(method)]
}

// buildFallbacks compiles the 404 / 405 / OPTIONS responders through the global
// middleware chain, so a rejected request still gets CORS and security headers.
func (r *Router) buildFallbacks() *fallbackHandlers {
	wrap := func(h Handler) Handler {
		for i := len(r.middlewares) - 1; i >= 0; i-- {
			h = r.middlewares[i](h)
		}
		return h
	}

	notFound, notAllowed := r.NotFound, r.MethodNotAllowed
	if notFound == nil {
		notFound = jsonNotFound
	}
	if notAllowed == nil {
		notAllowed = jsonNotAllowed
	}

	return &fallbackHandlers{
		notFound: wrap(func(c Context) error {
			c.RequestCtx.SetStatusCode(core.StatusNotFound)
			return notFound(c)
		}),
		notAllowed: wrap(func(c Context) error {
			setAllowHeader(c)
			c.RequestCtx.SetStatusCode(core.StatusMethodNotAllowed)
			return notAllowed(c)
		}),
		options: wrap(func(c Context) error {
			setAllowHeader(c)
			c.RequestCtx.SetStatusCode(core.StatusNoContent)
			return nil
		}),
	}
}

func setAllowHeader(c Context) {
	if allow, ok := c.Get(allowLocalsKey).(string); ok && allow != "" {
		c.RequestCtx.Response.Header.Set("Allow", allow)
	}
}

// foldCase reports whether literal segments should be matched ignoring ASCII
// case. It is the inverse of CaseSensitive.
func (r *Router) foldCase() bool { return !r.CaseSensitive }

// matchPath normalises a path for matching according to StrictSlash and
// CaseSensitive. Casing is handled during the tree walk so that parameter
// values keep their original form; only the trailing slash is rewritten here.
func (r *Router) matchPath(path string) string {
	if !r.StrictSlash && len(path) > 1 && path[len(path)-1] == '/' {
		path = strings.TrimRight(path, "/")
		if path == "" {
			path = "/"
		}
	}
	return path
}

// samePath says whether a request for path a is always one for path b.
func (r *Router) samePath(a, b string) bool {
	a, b = r.matchPath(a), r.matchPath(b)
	return a == b || r.foldCase() && strings.EqualFold(a, b)
}

// allowedMethods lists the methods that have a route matching path.
func (r *Router) allowedMethods(path string) []string {
	var allowed []string
	var scratch [8]capture
	for method, root := range r.trees {
		if root == nil {
			continue
		}
		if h, _ := root.search(path[1:], r.foldCase(), !r.StrictSlash, scratch[:0]); h != nil {
			allowed = append(allowed, method)
		}
	}
	slices.Sort(allowed)
	return allowed
}

// HandleRequest is the fasthttp entry point for the router.
func (r *Router) HandleRequest(ctx *fasthttp.RequestCtx) {
	r.buildOnce.Do(r.build)

	pc := contextPool.Get().(*pooledContext)
	defer releaseContext(pc)

	raw := ctx.Path()
	path := r.matchPath(unsafe.String(unsafe.SliceData(raw), len(raw)))
	if path == "" {
		path = "/"
	}

	if root := r.root(ctx.Method()); root != nil {
		if path == "/" && root.handler != nil {
			r.run(pc, ctx, root.handler, nil, nil)
			return
		}
		if handler, params := root.search(path[1:], r.foldCase(), !r.StrictSlash, pc.params[:0]); handler != nil {
			r.run(pc, ctx, handler, ownValues(path, params), nil)
			return
		}
	}

	// The path exists under other methods: answer OPTIONS ourselves and return
	// 405 (with an Allow header) instead of a misleading 404.
	if allowed := r.allowedMethods(path); len(allowed) > 0 {
		method := string(ctx.Method())
		if method == "OPTIONS" {
			allowed = appendIfMissing(allowed, "OPTIONS")
			r.run(pc, ctx, r.fallback.options, nil, allowed)
			return
		}
		if method == "HEAD" && slices.Contains(allowed, "GET") {
			if root := r.standard[0]; root != nil {
				if handler, params := root.search(path[1:], r.foldCase(), !r.StrictSlash, pc.params[:0]); handler != nil {
					r.run(pc, ctx, handler, ownValues(path, params), nil)
					ctx.Response.ResetBody()
					return
				}
			}
		}
		allowed = appendIfMissing(allowed, "OPTIONS")
		r.runUnknown(pc, ctx, path, r.fallback.notAllowed, allowed)
		return
	}

	r.runUnknown(pc, ctx, path, r.fallback.notFound, nil)
}

// runUnknown answers a request no route takes: through the innermost group around
// path that has a NotFound, or else through fallback.
func (r *Router) runUnknown(pc *pooledContext, ctx *fasthttp.RequestCtx, path string, fallback Handler, allowed []string) {
	if r.areas != nil {
		if handler, params := r.areas.search(path[1:], r.foldCase(), !r.StrictSlash, pc.params[:0]); handler != nil {
			r.run(pc, ctx, handler, ownValues(path, params), allowed)
			return
		}
	}
	r.run(pc, ctx, fallback, nil, allowed)
}

// ownValues points the values of params, which are views into path, at one
// copy of path. path is matched without a copy, as a view into the request's
// buffer, which fasthttp reuses for the next request; a value a handler keeps
// must not change under it. A route without parameters needs no copy at all.
func ownValues(path string, params []capture) []capture {
	if len(params) == 0 {
		return params
	}
	owned := strings.Clone(path)
	base := uintptr(unsafe.Pointer(unsafe.StringData(path)))
	for i := range params {
		v := params[i].Value
		if v == "" {
			continue
		}
		off := int(uintptr(unsafe.Pointer(unsafe.StringData(v))) - base)
		params[i].Value = owned[off : off+len(v)]
	}
	return params
}

func withRoute(route string, next Handler) Handler {
	return func(c Context) error {
		c.Route = route
		return next(c)
	}
}

func releaseContext(pc *pooledContext) {
	reqctx.End(&pc.ctx)
	*pc = pooledContext{}
	contextPool.Put(pc)
}

func (r *Router) run(pc *pooledContext, ctx *fasthttp.RequestCtx, handler Handler, params []capture, allowed []string) {
	c := &pc.ctx
	c.RequestCtx, c.Params, c.Codec, c.Proxies, c.TokenLookup = ctx, params, r.JSONCodec, r.Proxies, r.tokenLookup
	c.Validator = r.Validator
	if len(allowed) > 0 {
		c.Set(allowLocalsKey, strings.Join(allowed, ", "))
	}
	c.ErrorHandler, c.Requests = r.answer, r.requests
	if err := handler(c); err != nil {
		c.AnswerError(err)
	}
}

func (r *Router) answerError(c Context, err error) error {
	r.handleError(c, err)
	return nil
}

func (r *Router) handleError(c Context, err error) {
	if r.ErrorHandler != nil {
		_ = r.ErrorHandler(c, err)
		return
	}
	ctx := c.RequestCtx
	// Never leak the raw error to clients; log it server-side and return a
	// generic message (goichi's own validation errors are safe to show).
	if he, ok := errors.AsType[*core.HTTPError](err); ok && he != nil && he.Status >= 400 && he.Status <= 599 {
		if he.Status >= 500 {
			log.Printf("[ERROR] %s %s: %v", ctx.Method(), logtext.Safe(ctx.Path()), logtext.Value(err))
		}
		ctx.SetStatusCode(he.Status)
		msg := he.Message
		if msg == "" {
			msg = statusText(he.Status)
		}
		_ = core.WriteJSONError(ctx, msg)
		return
	}
	if ve, ok := errors.AsType[*core.ValidationError](err); ok {
		ctx.SetStatusCode(core.StatusUnprocessableEntity)
		if ve.Err != nil {
			_ = core.WriteJSONError(ctx, "validation failed")
		} else {
			_ = core.WriteJSONError(ctx, ve.Error())
		}
		return
	}
	if be, ok := errors.AsType[*core.BindError](err); ok {
		ctx.SetStatusCode(core.StatusBadRequest)
		if be.Field != "" {
			_ = core.WriteJSONError(ctx, "invalid value for field "+be.Field)
		} else {
			_ = core.WriteJSONError(ctx, "invalid request body")
		}
		return
	}
	log.Printf("[ERROR] %s %s: %v", ctx.Method(), logtext.Safe(ctx.Path()), logtext.Value(err))
	ctx.SetStatusCode(core.StatusInternalServerError)
	_ = core.WriteJSONError(ctx, "internal server error")
}

func statusText(status int) string {
	if t := fasthttp.StatusMessage(status); t != "Unknown Status Code" {
		return strings.ToLower(t)
	}
	return "error"
}

func appendIfMissing(list []string, s string) []string {
	if slices.Contains(list, s) {
		return list
	}
	return append(list, s)
}

// EnableDocs serves a static HTML page at path.
func (r *Router) EnableDocs(path string, htmlContent string) {
	r.GET(path, func(c Context) error {
		c.RequestCtx.SetContentType("text/html")
		c.RequestCtx.SetBodyString(htmlContent)
		return nil
	})
}

// Static serves the files under root at the given URL prefix, through
// Context.SendFile: a request cannot reach outside root, and a missing file, a
// directory without an index.html and a refused name all get the same 404. A
// directory is served by its index.html; a request for a directory without
// the trailing slash is redirected to the path with it.
func (r *Router) Static(prefix, root string) {
	if prefix == "" {
		prefix = "/"
	}
	if prefix[0] != '/' {
		prefix = "/" + prefix
	}

	routePath := prefix
	if routePath[len(routePath)-1] == '/' {
		routePath += "*filepath"
	} else {
		routePath += "/*filepath"
	}

	handler := func(c Context) error {
		path := string(c.RequestCtx.Path())
		name := strings.Trim(c.Param("filepath"), "/")
		switch {
		case strings.HasSuffix(path, "/"):
			if name != "" {
				name += "/"
			}
			return c.SendFile(root, name+staticIndex)
		case name == "" || isStaticDir(root, name):
			return c.Redirect(path+"/", core.StatusMovedPermanently)
		}
		return c.SendFile(root, name)
	}
	r.GET(routePath, handler).HideDoc()

	// With StrictSlash the catch-all does not match the prefix without its
	// slash. Route the prefix itself too, unless the application already does.
	bare := strings.TrimSuffix(prefix, "/")
	if bare == "" {
		bare = "/"
	}
	paths := []string{bare}
	if r.StrictSlash && bare != "/" {
		paths = append(paths, bare+"/")
	}
	for _, p := range paths {
		if !r.hasRoute("GET", p) {
			r.GET(p, handler).HideDoc()
		}
	}
}

// hasRoute reports whether a route for method and path has been registered.
func (r *Router) hasRoute(method, path string) bool {
	for _, info := range r.Routes {
		if info.Method == method && info.Path == path {
			return true
		}
	}
	return false
}

// isStaticDir reports whether name, a path Static may serve, is a directory
// inside root. Names SendFile would refuse are not.
func isStaticDir(root, name string) bool {
	if !fs.ValidPath(name) {
		return false
	}
	local, err := filepath.Localize(name)
	if err != nil {
		return false
	}
	rt, err := os.OpenRoot(root)
	if err != nil {
		return false
	}
	defer rt.Close()
	info, err := rt.Stat(local)
	return err == nil && info.IsDir()
}

// B64Encode returns the standard base64 encoding of s.
func B64Encode(s string) string {
	return base64.StdEncoding.EncodeToString([]byte(s))
}
