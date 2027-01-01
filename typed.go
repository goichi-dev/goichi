package goichi

import (
	"encoding"
	"fmt"
	"mime/multipart"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/goichi-dev/goichi/internal/json"

	"github.com/goichi-dev/goichi/core"
)

const (
	outJSON outKind = iota
	outText
	outBytes
	outEmpty
)

var (
	stringType      = reflect.TypeFor[string]()
	bytesType       = reflect.TypeFor[[]byte]()
	fileHeaderType  = reflect.TypeFor[*multipart.FileHeader]()
	fileHeadersType = reflect.TypeFor[[]*multipart.FileHeader]()
	replierType     = reflect.TypeFor[replier]()
	timeType        = reflect.TypeFor[time.Time]()
	decoderTypes    = [...]reflect.Type{
		reflect.TypeFor[json.Unmarshaler](),
		reflect.TypeFor[json.UnmarshalerContext](),
		reflect.TypeFor[encoding.TextUnmarshaler](),
	}
	replyPkg = reflect.TypeFor[Reply[struct{}]]().PkgPath()

	_ Registrar = (*App)(nil)
	_ Registrar = (*Group)(nil)
	_ Registrar = (*Router)(nil)
)

type outKind uint8

// Registrar is where Get, Post, Put, Patch and Delete add their routes: an
// *App, a *Group or a *Router.
type Registrar interface {
	GET(path string, h Handler, m ...Middleware) *Route
	POST(path string, h Handler, m ...Middleware) *Route
	PUT(path string, h Handler, m ...Middleware) *Route
	PATCH(path string, h Handler, m ...Middleware) *Route
	DELETE(path string, h Handler, m ...Middleware) *Route
}

// Reply is the answer of a typed handler that sets its own status. A zero
// Status keeps the method's default; Body is written as the handler's Out
// would be. A Status outside 200-599 is answered 500, as an error would be: a
// 1xx answer would make the client take the next answer on the connection for
// this one.
type Reply[T any] struct {
	Status int
	Body   T
}

type replier interface {
	handler(call any, status int, kind outKind, bodyType *string) Handler
}

func (Reply[T]) handler(call any, status int, kind outKind, bodyType *string) Handler {
	f := call.(func(Context) (Reply[T], error))
	return func(c Context) error {
		dropType(c, kind)
		r, err := f(c)
		if err != nil {
			return err
		}
		if r.Status != 0 {
			if r.Status < 200 || r.Status > 599 {
				return fmt.Errorf("goichi: Reply status %d is outside 200-599", r.Status)
			}
			return writeOut(c, r.Status, kind, bodyType, r.Body)
		}
		return writeOut(c, status, kind, bodyType, r.Body)
	}
}

type typedRoute struct {
	handler  Handler
	in, out  reflect.Type
	bodyType *string
}

func (t typedRoute) record(r *Route) *Route {
	r.info.in, r.info.out, r.info.bodyType = t.in, t.out, t.bodyType
	return r
}

// Get registers h for GET requests to path on r. The request is bound into In
// with Context.Bind, which also validates it, unless In is a struct without
// fields such as struct{}. Out is the answer: a string is sent as text/plain, a
// []byte as application/octet-stream, a struct without fields as 204 with no
// body, a Reply with its own status, and anything else as JSON with status 200. A
// string goes out as another type only when the route has a ResponseContentType, so
// that text never turns into HTML by accident. A []byte also takes the Content-Type
// that h sets itself.
// A query, param, header or form field of In whose type Bind cannot fill, such
// as time.Time, panics here instead of staying empty on every request.
// An error from Bind or h is answered as if a plain handler had returned it:
// return an *HTTPError for a status and message of your own, such as 404. When
// the error is nil, Out is the answer, unless h already wrote an answer with a
// status of 400 or more through the Context, such as with NotFound: that answer
// stands and Out is dropped.
func Get[In, Out any](r Registrar, path string, h func(Context, In) (Out, error), m ...Middleware) *Route {
	t := newTypedRoute("GET", path, h)
	return t.record(r.GET(path, t.handler, m...))
}

// Post registers h for POST requests to path on r, as Get does, except that a
// JSON, text or byte answer gets status 201.
func Post[In, Out any](r Registrar, path string, h func(Context, In) (Out, error), m ...Middleware) *Route {
	t := newTypedRoute("POST", path, h)
	return t.record(r.POST(path, t.handler, m...))
}

// Put registers h for PUT requests to path on r, as Get does.
func Put[In, Out any](r Registrar, path string, h func(Context, In) (Out, error), m ...Middleware) *Route {
	t := newTypedRoute("PUT", path, h)
	return t.record(r.PUT(path, t.handler, m...))
}

// Patch registers h for PATCH requests to path on r, as Get does.
func Patch[In, Out any](r Registrar, path string, h func(Context, In) (Out, error), m ...Middleware) *Route {
	t := newTypedRoute("PATCH", path, h)
	return t.record(r.PATCH(path, t.handler, m...))
}

// Delete registers h for DELETE requests to path on r, as Get does. Return
// struct{} to answer 204 with no body.
func Delete[In, Out any](r Registrar, path string, h func(Context, In) (Out, error), m ...Middleware) *Route {
	t := newTypedRoute("DELETE", path, h)
	return t.record(r.DELETE(path, t.handler, m...))
}

func newTypedRoute[In, Out any](method, path string, h func(Context, In) (Out, error)) typedRoute {
	if h == nil {
		panic(fmt.Sprintf("goichi: %s %s has a nil handler", method, path))
	}
	inT, outT := reflect.TypeFor[In](), reflect.TypeFor[Out]()
	if inT.Kind() != reflect.Struct {
		panic(fmt.Sprintf("goichi: %s %s: the input %s is not a struct", method, path, inT))
	}
	bind := inT.NumField() > 0
	if name, tag, ft := unbindable(inT, map[reflect.Type]bool{}); name != "" {
		panic(fmt.Sprintf("goichi: %s %s: the field %s, tagged %s, is a %s, which Bind cannot fill", method, path, name, tag, ft))
	}

	bodyT, isReply := outT, isReplyType(outT)
	if isReply {
		bodyT = outT.Field(1).Type
	} else if outT.Kind() == reflect.Pointer && isReplyType(outT.Elem()) {
		panic(fmt.Sprintf("goichi: %s %s: return %s, not a pointer to it", method, path, outT.Elem()))
	}
	switch bodyT.Kind() {
	case reflect.Chan, reflect.Func, reflect.UnsafePointer, reflect.Complex64, reflect.Complex128:
		panic(fmt.Sprintf("goichi: %s %s: the output %s cannot be sent", method, path, bodyT))
	}
	kind := outKindOf(bodyT)
	status := defaultStatus(method, kind)

	var bodyType *string
	if kind == outText || kind == outBytes {
		bodyType = new(string)
	}

	read := readIn[In](bind)
	t := typedRoute{in: inT, out: outT, bodyType: bodyType}
	if isReply {
		var zero Out
		t.handler = any(zero).(replier).handler(func(c Context) (Out, error) {
			in, err := read(c)
			if err != nil {
				return zero, err
			}
			return h(c, in)
		}, status, kind, bodyType)
		return t
	}
	t.handler = func(c Context) error {
		dropType(c, kind)
		in, err := read(c)
		if err != nil {
			return err
		}
		out, err := h(c, in)
		if err != nil {
			return err
		}
		return writeOut(c, status, kind, bodyType, out)
	}
	return t
}

func readIn[In any](bind bool) func(Context) (In, error) {
	if !bind {
		return func(Context) (In, error) {
			var in In
			return in, nil
		}
	}
	bindNew := func(c Context) (In, error) {
		var in In
		err := c.Bind(&in)
		return in, err
	}
	if _, hook := any((*In)(nil)).(interface{ SetDefaults() }); hook || decodesItself(reflect.TypeFor[In]()) {
		return bindNew
	}
	pool := &sync.Pool{New: func() any { return new(In) }}
	return func(c Context) (In, error) {
		if c.Validator != nil || c.Codec != nil && c.Codec.Unmarshal != nil {
			return bindNew(c)
		}
		var zero In
		p := pool.Get().(*In)
		if err := c.Bind(p); err != nil {
			return zero, err
		}
		in := *p
		*p = zero
		pool.Put(p)
		return in, nil
	}
}

func decodesItself(t reflect.Type) bool {
	if t == timeType {
		return false
	}
	for _, d := range decoderTypes {
		if reflect.PointerTo(t).Implements(d) {
			return true
		}
	}
	switch t.Kind() {
	case reflect.Array:
		return decodesItself(t.Elem())
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			if decodesItself(t.Field(i).Type) {
				return true
			}
		}
	}
	return false
}

func unbindable(t reflect.Type, open map[reflect.Type]bool) (string, string, reflect.Type) {
	if open[t] {
		return "", "", nil
	}
	open[t] = true
	defer delete(open, t)
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if et := f.Type; f.Anonymous && (et.Kind() == reflect.Struct || et.Kind() == reflect.Pointer && et.Elem().Kind() == reflect.Struct) {
			if et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if name, tag, ft := unbindable(et, open); name != "" {
				return f.Name + "." + name, tag, ft
			}
			continue
		}
		if !f.IsExported() {
			continue
		}
		for _, key := range [...]string{"form", "query", "param", "header"} {
			v := f.Tag.Get(key)
			if v == "" || key == "form" && (f.Type == fileHeaderType || f.Type == fileHeadersType) {
				continue
			}
			ft := f.Type
			if ft.Kind() == reflect.Slice && ft.Elem().Kind() != reflect.Uint8 {
				if key == "param" {
					return f.Name, key + ":" + strconv.Quote(v), f.Type
				}
				ft = ft.Elem()
			}
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			switch ft.Kind() {
			case reflect.String, reflect.Bool,
				reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
				reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
				reflect.Float32, reflect.Float64:
			default:
				return f.Name, key + ":" + strconv.Quote(v), f.Type
			}
		}
	}
	return "", "", nil
}

func isReplyType(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && t.PkgPath() == replyPkg &&
		strings.HasPrefix(t.Name(), "Reply[") && t.Implements(replierType)
}

func defaultStatus(method string, kind outKind) int {
	switch {
	case kind == outEmpty:
		return core.StatusNoContent
	case method == "POST":
		return core.StatusCreated
	}
	return core.StatusOK
}

func outKindOf(t reflect.Type) outKind {
	switch {
	case t == stringType:
		return outText
	case t == bytesType:
		return outBytes
	case t.Kind() == reflect.Struct && t.NumField() == 0:
		return outEmpty
	}
	return outJSON
}

func writeOut[T any](c Context, status int, kind outKind, bodyType *string, v T) error {
	if res := &c.RequestCtx.Response; res.StatusCode() >= 400 && (res.IsBodyStream() || len(res.Body()) > 0) {
		return nil
	}
	switch kind {
	case outText:
		c.RequestCtx.SetStatusCode(status)
		if *bodyType != "" {
			return c.Bytes(*bodyType, []byte(any(v).(string)))
		}
		return c.Text(any(v).(string))
	case outBytes:
		c.RequestCtx.SetStatusCode(status)
		return c.Bytes(chosenType(c, *bodyType), any(v).([]byte))
	case outEmpty:
		c.RequestCtx.SetStatusCode(status)
		return nil
	}
	return c.Status(status).JSON(v)
}

// dropType takes away a Content-Type that middleware has set ahead of a handler that
// returns bytes, so that chosenType finds only one of the handler's own.
func dropType(c Context, kind outKind) {
	if kind == outBytes {
		c.RequestCtx.Response.Header.SetContentType("")
	}
}

// chosenType is the Content-Type the handler has set, or else that of the route. The
// header is asked without fasthttp's default, which looks like a choice otherwise.
func chosenType(c Context, route string) string {
	h := &c.RequestCtx.Response.Header
	h.SetNoDefaultContentType(true)
	own := string(h.ContentType())
	h.SetNoDefaultContentType(false)
	if own != "" {
		return own
	}
	return route
}
