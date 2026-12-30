package core

import (
	"context"
	"errors"
	"fmt"
	"github.com/goichi-dev/goichi/internal/json"
	"github.com/goichi-dev/goichi/internal/private"
	"github.com/goichi-dev/goichi/internal/reqctx"
	"github.com/goichi-dev/goichi/utils"
	"github.com/valyala/fasthttp"
	"mime/multipart"
	"strconv"
)

const (
	// 2xx Success
	StatusOK                   = 200
	StatusCreated              = 201
	StatusAccepted             = 202
	StatusNonAuthoritativeInfo = 203
	StatusNoContent            = 204
	StatusResetContent         = 205
	StatusPartialContent       = 206

	// 3xx Redirection
	StatusMultipleChoices   = 300
	StatusMovedPermanently  = 301
	StatusFound             = 302
	StatusSeeOther          = 303
	StatusNotModified       = 304
	StatusTemporaryRedirect = 307
	StatusPermanentRedirect = 308

	// 4xx Client errors
	StatusBadRequest                   = 400
	StatusUnauthorized                 = 401
	StatusPaymentRequired              = 402
	StatusForbidden                    = 403
	StatusNotFound                     = 404
	StatusMethodNotAllowed             = 405
	StatusNotAcceptable                = 406
	StatusProxyAuthRequired            = 407
	StatusRequestTimeout               = 408
	StatusConflict                     = 409
	StatusGone                         = 410
	StatusLengthRequired               = 411
	StatusPreconditionFailed           = 412
	StatusRequestEntityTooLarge        = 413
	StatusRequestURITooLong            = 414
	StatusUnsupportedMediaType         = 415
	StatusRequestedRangeNotSatisfiable = 416
	StatusExpectationFailed            = 417
	StatusTeapot                       = 418
	StatusUnprocessableEntity          = 422
	StatusLocked                       = 423
	StatusFailedDependency             = 424
	StatusUpgradeRequired              = 426
	StatusPreconditionRequired         = 428
	StatusTooManyRequests              = 429
	StatusHeaderFieldsTooLarge         = 431
	StatusUnavailableForLegalReasons   = 451

	// 5xx Server errors
	StatusInternalServerError           = 500
	StatusNotImplemented                = 501
	StatusBadGateway                    = 502
	StatusServiceUnavailable            = 503
	StatusGatewayTimeout                = 504
	StatusHTTPVersionNotSupported       = 505
	StatusVariantAlsoNegotiates         = 506
	StatusInsufficientStorage           = 507
	StatusLoopDetected                  = 508
	StatusNotExtended                   = 510
	StatusNetworkAuthenticationRequired = 511

	answeredErrorKey = "goichi.answeredError"
)

// Handler responds to a request. Returning a non-nil error hands control to the
// router's error handler.
type Handler func(c *Context) error

// ErrorHandler turns an error returned by a Handler into a response.
type ErrorHandler func(c *Context, err error) error

// HTTPError is an error answered with a status of its own. Returned from a
// handler, alone or wrapped, the router answers Status with a JSON body
// {"error": Message}, or the status text in lower case when Message is empty,
// and logs a Status of 500 or more. A Status outside 400-599 is answered as any
// other error: 500 without the message.
type HTTPError struct {
	Status  int
	Message string
}

func (e *HTTPError) Error() string {
	if e == nil {
		return "http error"
	}
	if e.Message == "" {
		return "http " + strconv.Itoa(e.Status)
	}
	return "http " + strconv.Itoa(e.Status) + ": " + e.Message
}

// Middleware wraps a Handler to run code before and after it.
type Middleware func(Handler) Handler

// JSONCodec replaces the JSON functions Context.JSON and Context.Bind use. A
// nil function falls back to github.com/goccy/go-json. The data Unmarshal gets
// is the body of the request, whose memory a later request reuses: a decoder
// that points strings at its input instead of copying them must be told to copy.
type JSONCodec struct {
	Marshal   func(v any) ([]byte, error)
	Unmarshal func(data []byte, v any) error

	// RequireContentType makes Bind refuse a body that does not say it is JSON
	// (application/json or a type that ends in +json) or a form, with a BindError, and
	// an empty body that says it is JSON. Otherwise any body that is no form is
	// read as JSON. A page of another site can send text/plain without a preflight,
	// so this also closes one way to forge requests of an app with cookies.
	RequireContentType bool
}

// Param is one path parameter of the matched route: its name as registered
// (without the ':' or '*') and its value from the request path.
type Param struct {
	Key   string
	Value string
}

// Context carries one request and its response. It is created per request and
// must not be retained after the handler returns.
type Context struct {
	RequestCtx *fasthttp.RequestCtx
	// Params are the parameters of the matched route, one per ':name' or
	// '*name' of its pattern, in the order they appear: "/users/:id/posts/:pid"
	// gives id, then pid. A '*' without a name has the key "*". It is empty for a
	// route without parameters and for a request no route matched. It belongs to
	// the request: copy it before keeping it after the handler returns.
	Params    []Param
	JWTClaims map[string]any
	Locals    map[string]any
	// Codec, when set, is used by JSON and Bind instead of go-json.
	Codec *JSONCodec
	// Validator, when set, is used by Bind instead of Validate.
	Validator func(v any) error
	// Proxies, when set, are the reverse proxies ClientIP believes.
	Proxies *ProxyTrust

	// TokenLookup is where unified JWT auth reads the token, as "source:key",
	// when that is not the Authorization header. Middleware that runs before the
	// token is checked tells clients apart with it.
	TokenLookup string
	// Route is the pattern of the matched route as it was registered, such as
	// "/users/:id", for logs and metrics without one series per user. It is
	// empty for a request no route matched.
	Route string
	// ErrorHandler turns an error into the response; the router sets it for
	// every request. AnswerError calls it.
	ErrorHandler ErrorHandler
	// Requests, when set, ends what Context returns at shutdown; the router
	// sets it.
	Requests *reqctx.Server

	ctx       context.Context
	base      *reqctx.Ctx
	private   bool
	refused   bool
	badStatus int
}

// SetPrivate marks the answer as meant for this client alone, so the Cache
// middleware neither keeps it nor answers from what it kept. JWT, KeyAuth and
// BasicAuth do it; call it in authentication of your own.
func (c *Context) SetPrivate() { c.private = true }

// Private reports whether SetPrivate was called.
func (c *Context) Private() bool {
	if c.private {
		return true
	}
	late, ok := c.Locals[private.Key].(func() bool)
	return ok && late()
}

// AnswerError writes the response for err now, through the app's error
// handler, instead of after every middleware has returned. Middleware that
// reports the status of a request, such as a logger or metrics, calls it when
// the next handler returns an error, so it reports the status the client gets.
// It answers each error once: when err is, or wraps, the error answered last,
// it does nothing, and the router does not answer it again. Keep returning err
// afterwards so the middleware around it still sees it.
func (c *Context) AnswerError(err error) {
	if err == nil || c.ErrorHandler == nil {
		return
	}
	if answered, ok := c.Get(answeredErrorKey).(error); ok && errors.Is(err, answered) {
		return
	}
	c.refused = false
	_ = c.ErrorHandler(c, err)
	c.Set(answeredErrorKey, err)
}

// Set stores a value for the lifetime of the request.
func (c *Context) Set(key string, val any) {
	if c.Locals == nil {
		c.Locals = make(map[string]any)
	}
	c.Locals[key] = val
}

// Get returns a value stored by Set, or nil.
func (c *Context) Get(key string) any {
	if c.Locals == nil {
		return nil
	}
	return c.Locals[key]
}

// SetJWT records the verified claims of the request's token.
func (c *Context) SetJWT(claims map[string]any) {
	c.JWTClaims = claims
	c.private = true
}

// JWT returns the verified claims of the request's token, or nil when the route
// is unauthenticated.
func (c *Context) JWT() map[string]any {
	return c.JWTClaims
}

// Status sets the response status code and returns c for chaining. A code
// outside 200-599 sets 500 instead, and JSON, Text, HTML and Bytes then return
// an error for the error handler: a 1xx status written as the answer would
// leave the client waiting for another one on the same connection.
func (c *Context) Status(code int) *Context {
	c.refused = code < 200 || code > 599
	if c.refused {
		c.badStatus = code
		code = StatusInternalServerError
	}
	c.RequestCtx.SetStatusCode(code)
	return c
}

func (c *Context) statusError() error {
	return fmt.Errorf("goichi: status %d is outside 200-599", c.badStatus)
}

// JSON writes v as an application/json response body.
func (c *Context) JSON(v any) error {
	if c.refused {
		return c.statusError()
	}
	c.RequestCtx.Response.ResetBody()
	c.RequestCtx.SetContentType("application/json")
	if c.Codec != nil && c.Codec.Marshal != nil {
		b, err := c.Codec.Marshal(v)
		if err != nil {
			return err
		}
		_, err = c.RequestCtx.Write(b)
		return err
	}
	growStack(-1)
	return json.NewEncoder(c.RequestCtx).Encode(v)
}

//go:noinline
func growStack(i int) byte {
	if i < 0 {
		return 0
	}
	var room [8 << 10]byte
	return room[i]
}

// WriteJSONError writes a properly-escaped {"error": msg} body to the response.
// Using json.Marshal (rather than string concatenation) prevents response
// corruption / injection when the message contains quotes or newlines.
func WriteJSONError(ctx *fasthttp.RequestCtx, msg string) error {
	ctx.SetContentType("application/json")
	b, err := json.Marshal(map[string]string{"error": msg})
	if err != nil {
		ctx.SetBodyString(`{"error":"internal server error"}`)
		return err
	}
	ctx.SetBody(b)
	return nil
}

// Param returns the value of a ":name" path parameter.
func (c *Context) Param(key string) string {
	for i := len(c.Params) - 1; i >= 0; i-- {
		if c.Params[i].Key == key {
			return c.Params[i].Value
		}
	}
	return ""
}

// Query returns a URL query parameter, or the empty string.
func (c *Context) Query(key string) string {
	return string(c.RequestCtx.QueryArgs().Peek(key))
}

// LookupQuery returns a URL query parameter and whether the request has it, to
// tell "?active=" and "?active" from a request without the parameter.
func (c *Context) LookupQuery(key string) (string, bool) {
	args := c.RequestCtx.QueryArgs()
	if !args.Has(key) {
		return "", false
	}
	return string(args.Peek(key)), true
}

// QueryDefault returns a URL query parameter, or fallback when it is absent.
func (c *Context) QueryDefault(key, fallback string) string {
	if v := c.Query(key); v != "" {
		return v
	}
	return fallback
}

// QueryInt returns a URL query parameter as an int, or def when it is absent or
// not a number.
func (c *Context) QueryInt(key string, def int) int {
	return utils.ToInt(c.Query(key), def)
}

// ParamInt returns a path parameter as an int, or def when it is absent or not
// a number.
func (c *Context) ParamInt(key string, def int) int {
	return utils.ToInt(c.Param(key), def)
}

// Header returns a request header value.
func (c *Context) Header(key string) string {
	return string(c.RequestCtx.Request.Header.Peek(key))
}

// FormFile returns an uploaded file from a multipart form.
func (c *Context) FormFile(key string) (*multipart.FileHeader, error) {
	return c.RequestCtx.FormFile(key)
}

// SaveFile writes an uploaded file to path. The path must not come from the
// request, file.Filename included; for files from users prefer SaveUpload.
func (c *Context) SaveFile(file *multipart.FileHeader, path string) error {
	return fasthttp.SaveMultipartFile(file, path)
}

// Context returns the request's context, for cancellation and deadlines. It is
// the one set by SetContext, or else one made for the request, which ends when
// the request has been answered. At shutdown a request that is running keeps it
// until the time to finish is over; an answer that streams or a connection the
// handler took over keep it until the stream is written or the connection's
// handler returns, and no longer than until shutdown starts.
// Its values are the fasthttp request's user values, and they stay those of
// this request in a goroutine that keeps the context after the request: use
// context.WithoutCancel to keep work going past it. Under the Timeout middleware
// it is cancelled when the timeout fires, so a handler can pass it to database
// calls and stop work nobody will receive.
func (c *Context) Context() context.Context {
	if c.ctx != nil {
		return c.ctx
	}
	if c.base == nil {
		c.base = reqctx.New(c.RequestCtx, c.Requests)
	}
	return c.base
}

func init() {
	reqctx.End = func(v any) {
		c := v.(*Context)
		if c.base == nil {
			return
		}
		rc := c.RequestCtx
		c.base.End(rc == nil || !rc.Hijacked() && !rc.Response.IsBodyStream())
	}
}

// SetContext replaces the context Context returns for the rest of the request,
// for example to add a deadline or values for later handlers.
func (c *Context) SetContext(ctx context.Context) {
	c.ctx = ctx
}

// Ok writes data as JSON with status 200.
func (c *Context) Ok(data any) error {
	return c.Status(StatusOK).JSON(data)
}

// Created writes data as JSON with status 201.
func (c *Context) Created(data any) error {
	return c.Status(StatusCreated).JSON(data)
}

// NoContent responds with status 204 and an empty body.
func (c *Context) NoContent() error {
	c.refused = false
	c.RequestCtx.SetStatusCode(StatusNoContent)
	return nil
}

func (c *Context) BadRequest(msg string) error {
	return c.Status(StatusBadRequest).JSON(map[string]string{"error": msg})
}

func (c *Context) Unauthorized(msg string) error {
	return c.Status(StatusUnauthorized).JSON(map[string]string{"error": msg})
}

func (c *Context) Forbidden(msg string) error {
	return c.Status(StatusForbidden).JSON(map[string]string{"error": msg})
}

func (c *Context) NotFound(msg string) error {
	return c.Status(StatusNotFound).JSON(map[string]string{"error": msg})
}

func (c *Context) UnprocessableEntity(msg string) error {
	return c.Status(StatusUnprocessableEntity).JSON(map[string]string{"error": msg})
}

func (c *Context) TooManyRequests(msg string) error {
	return c.Status(StatusTooManyRequests).JSON(map[string]string{"error": msg})
}

func (c *Context) InternalError(msg string) error {
	return c.Status(StatusInternalServerError).JSON(map[string]string{"error": msg})
}

// Pagination is an embeddable page/per_page query binding with sane defaults.
type Pagination struct {
	Page    int `query:"page" json:"page" validate:"min=1"`
	PerPage int `query:"per_page" json:"per_page" validate:"min=1"`
}

// SetDefaults applies page 1 and 10 items per page when unset.
func (p *Pagination) SetDefaults() {
	if p.Page <= 0 {
		p.Page = 1
	}
	if p.PerPage <= 0 {
		p.PerPage = 10
	}
}
