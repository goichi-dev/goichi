//go:build js && wasm

package workers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"syscall/js"
	"time"

	"github.com/goichi-dev/goichi/internal/json"
	"github.com/goichi-dev/goichi/internal/outgoing"
)

var (
	// ErrForbidden is the error for a destination the ClientConfig does not allow.
	ErrForbidden = outgoing.ErrForbidden
	// ErrTooLarge is the error for an answer over MaxResponseSize.
	ErrTooLarge = outgoing.ErrTooLarge
	// ErrRedirect is the error for a redirect that is not followed: one too
	// many, from https to http, or with a body to another origin.
	ErrRedirect = outgoing.ErrRedirect
)

// ClientConfig tunes NewClient. The zero value is ready to use.
type ClientConfig struct {
	// AllowHosts, when not empty, lists the only hosts the client may call, such as
	// "api.example.com" or "*.example.com" for every name below it. Set it when a
	// client of yours has a say in the URL.
	AllowHosts []string
	// AllowNetworks lists the networks that may stand as an address in a URL besides
	// the public Internet, such as "127.0.0.1/32" for a server next to wrangler dev.
	// A Worker does not see the address a name leads to.
	AllowNetworks []string
	// Timeout covers a whole request, redirects and reading the answer included.
	// A context that ends earlier wins. Defaults to 30 seconds.
	Timeout time.Duration
	// MaxResponseSize is the largest body accepted, in bytes and unpacked. Defaults
	// to 10 MiB. A Worker has 128 MB of memory for all requests.
	MaxResponseSize int
	// MaxRedirects is how many redirects to follow. Zero, the default, returns
	// the redirect itself. On the way to another origin only the Accept,
	// Accept-Language and User-Agent headers are kept, so tokens stay with the
	// server they are for.
	MaxRedirects int
	// UserAgent is sent unless the request sets its own. Defaults to "goichi".
	UserAgent string
}

// Request is one request for Client.Do.
type Request struct {
	// Method defaults to GET.
	Method string
	// URL is absolute, http or https, and holds no user name or password.
	URL string
	// Header holds the request headers. Host, Content-Length and the headers
	// that steer the connection are refused.
	Header map[string]string
	Body   []byte
	// JSON, when not nil, is encoded as the body instead of Body.
	JSON any
}

// Response is an answer, read completely and unpacked.
type Response struct {
	Status int
	Body   []byte

	header [][2]string
}

// OK reports whether the status is 2xx.
func (r *Response) OK() bool { return r.Status >= 200 && r.Status < 300 }

// Header returns the first value of a response header, or "".
func (r *Response) Header(name string) string {
	for _, h := range r.header {
		if strings.EqualFold(h[0], name) {
			return h[1]
		}
	}
	return ""
}

// HeaderValues returns every value of a response header. The runtime joins those of
// one name with a comma, except for Set-Cookie.
func (r *Response) HeaderValues(name string) []string {
	var out []string
	for _, h := range r.header {
		if strings.EqualFold(h[0], name) {
			out = append(out, h[1])
		}
	}
	return out
}

// JSON decodes the body into v.
func (r *Response) JSON(v any) error { return json.Unmarshal(r.Body, v) }

// Client calls other HTTP servers through the fetch of the runtime, with the rules of
// package httpclient, which does not work in a Worker. Make one and share it:
//
//	var client = workers.NewClient(workers.ClientConfig{})
//
//	res, err := client.Get(c.Context(), "https://api.example.com/users/1")
//
// Answers never come from the cache of Cloudflare.
type Client struct {
	cfg   ClientConfig
	rules *outgoing.Rules
}

// NewClient builds a Client. A malformed entry of AllowHosts or AllowNetworks panics.
func NewClient(cfg ClientConfig) *Client {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	if cfg.MaxResponseSize <= 0 {
		cfg.MaxResponseSize = 10 << 20
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = "goichi"
	}
	if !outgoing.ValidValue(cfg.UserAgent) {
		panic("workers: UserAgent holds a control character")
	}
	return &Client{cfg: cfg, rules: outgoing.NewRules("workers", cfg.AllowHosts, cfg.AllowNetworks)}
}

// Get requests url.
func (c *Client) Get(ctx context.Context, url string) (*Response, error) {
	return c.Do(ctx, &Request{URL: url})
}

// PostJSON sends v as JSON to url.
func (c *Client) PostJSON(ctx context.Context, url string, v any) (*Response, error) {
	return c.Do(ctx, &Request{Method: "POST", URL: url, JSON: v})
}

// Do sends req once. An answer of any status is no error, so check Response.Status
// or OK. The error names the method and the host and leaves the path and the
// query out, which may hold secrets. It wraps ErrForbidden, ErrTooLarge,
// ErrRedirect or, for a request out of time, context.DeadlineExceeded.
func (c *Client) Do(ctx context.Context, req *Request) (*Response, error) {
	body := req.Body
	if req.JSON != nil {
		var err error
		if body, err = json.Marshal(req.JSON); err != nil {
			return nil, fmt.Errorf("workers: %w", err)
		}
	}
	h, err := outgoing.Prepare("workers", req.Method, req.URL, req.Header, body, req.JSON != nil)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	for redirects := 0; ; redirects++ {
		res, err := c.send(ctx, h)
		if err != nil {
			return nil, h.Fail(err)
		}
		location := res.Header("Location")
		if c.cfg.MaxRedirects <= 0 || location == "" || !outgoing.IsRedirect(res.Status) {
			return res, nil
		}
		if redirects >= c.cfg.MaxRedirects {
			return nil, h.Fail(fmt.Errorf("%w: more than %d", ErrRedirect, c.cfg.MaxRedirects))
		}
		if h, err = h.Follow(res.Status, location); err != nil {
			return nil, err
		}
	}
}

func (c *Client) send(ctx context.Context, h *outgoing.Hop) (*Response, error) {
	if err := c.rules.CheckName(h.URL.Hostname()); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var head strings.Builder
	for k, v := range h.Header {
		head.WriteString(k + ":" + v + "\n")
	}
	if h.Header["User-Agent"] == "" {
		head.WriteString("User-Agent:" + c.cfg.UserAgent + "\n")
	}
	body := js.Undefined()
	if len(h.Body) > 0 || h.Method == "POST" || h.Method == "PUT" || h.Method == "PATCH" {
		body = bytesOf(h.Body) // an empty one makes the runtime send Content-Length: 0
	}
	call := host.Call("fetch", h.URL.String(), h.Method, head.String(), body, c.cfg.MaxResponseSize)
	unwatch := context.AfterFunc(ctx, func() { call.Call("stop") })
	got, err := await(call.Get("answer"))
	unwatch()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if strings.Contains(err.Error(), "://") {
			return nil, errors.New("the request failed")
		}
		return nil, err
	}
	data := got.Get("body")
	if data.IsUndefined() {
		return nil, fmt.Errorf("%w: over %d bytes", ErrTooLarge, c.cfg.MaxResponseSize)
	}
	res := &Response{Status: got.Get("status").Int(), Body: fromJS(data)}
	for line := range strings.Lines(got.Get("head").String()) {
		key, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), ":")
		res.header = append(res.header, [2]string{key, value})
	}
	return res, nil
}
