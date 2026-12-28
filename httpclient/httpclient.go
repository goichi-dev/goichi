// Package httpclient calls other HTTP servers. It is built on fasthttp and safe
// to point at a URL a user supplied: unless told otherwise it connects to public
// addresses only, which is what stops server-side request forgery, and it
// limits the time, the size of the answer and the redirects of every request.
//
//	client := httpclient.New(httpclient.Config{})
//	res, err := client.Get(ctx, "https://api.example.com/users/1")
//	if err != nil {
//		return err
//	}
//	var user User
//	err = res.JSON(&user)
package httpclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/goichi-dev/goichi/internal/outgoing"
	"github.com/goichi-dev/goichi/internal/reuse"
	"github.com/valyala/fasthttp"
)

var (
	// ErrTooLarge is the error for an answer over MaxResponseSize.
	ErrTooLarge = outgoing.ErrTooLarge
	// ErrRedirect is the error for a redirect that is not followed: one too
	// many, from https to http, or with a body to another origin.
	ErrRedirect = outgoing.ErrRedirect
)

// Config tunes New. The zero value is ready to use.
type Config struct {
	// AllowNetworks lists the networks the client may connect to besides the
	// public Internet, such as "10.1.0.0/16" or "127.0.0.1/32" for services of
	// your own. Every other private, loopback, link-local or reserved address is
	// refused, whatever name led to it: that covers cloud metadata services too.
	// A malformed entry panics.
	AllowNetworks []string
	// AllowHosts, when not empty, lists the only hosts the client may connect
	// to, such as "api.example.com" or "*.example.com" for every name below it.
	// The address still has to be public or in AllowNetworks.
	AllowHosts []string
	// Timeout covers a whole request, redirects and reading the answer included.
	// A context that ends earlier wins. Defaults to 30 seconds.
	Timeout time.Duration
	// MaxResponseSize is the largest body accepted, in bytes. Defaults to 10 MiB.
	MaxResponseSize int
	// MaxRedirects is how many redirects to follow. Zero, the default, returns
	// the redirect itself. On the way to another origin only the Accept,
	// Accept-Language and User-Agent headers are kept, so tokens stay with the
	// server they are for.
	MaxRedirects int
	// MaxConnsPerHost caps the connections to one host. A request over it waits.
	// Defaults to 512.
	MaxConnsPerHost int
	// IdleTimeout is how long an unused connection is kept. It should be shorter
	// than the server's: a POST sent on a connection the server has just closed
	// fails, and is not sent twice. Defaults to 10 seconds.
	IdleTimeout time.Duration
	// UserAgent is sent unless the request sets its own. Defaults to "goichi".
	UserAgent string
	// TLS replaces the TLS configuration, for client certificates or a private
	// certificate authority.
	TLS *tls.Config
	// HTTP2 uses HTTP/2 where the server offers it, through net/http. It is for
	// a server that requires it or many requests at once to a distant one;
	// HTTP/1.1 is faster otherwise.
	HTTP2 bool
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

// Response is an answer, read completely.
type Response struct {
	Status int
	Body   []byte

	fast fasthttp.Response
	std  http.Header
}

// OK reports whether the status is 2xx.
func (r *Response) OK() bool { return r.Status >= 200 && r.Status < 300 }

// Header returns the first value of a response header, or "".
func (r *Response) Header(name string) string {
	if r.std != nil {
		return r.std.Get(name)
	}
	if strings.EqualFold(name, "Set-Cookie") { // Peek joins them
		for _, v := range r.fast.Header.PeekAll(name) {
			return string(v)
		}
		return ""
	}
	return string(r.fast.Header.Peek(name))
}

// HeaderValues returns every value of a response header, such as Set-Cookie.
func (r *Response) HeaderValues(name string) []string {
	if r.std != nil {
		return r.std.Values(name)
	}
	var out []string
	for _, v := range r.fast.Header.PeekAll(name) {
		out = append(out, string(v))
	}
	return out
}

// JSON decodes the body into v.
func (r *Response) JSON(v any) error { return json.Unmarshal(r.Body, v) }

// Client sends requests and keeps connections open between them. It is safe for
// concurrent use: make one and share it.
type Client struct {
	cfg  Config
	dial *dialer
	fast *fasthttp.Client
	std  *http.Transport
}

// New builds a Client.
func New(cfg Config) *Client {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	if cfg.MaxResponseSize <= 0 {
		cfg.MaxResponseSize = 10 << 20
	}
	if cfg.MaxConnsPerHost <= 0 {
		cfg.MaxConnsPerHost = 512
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = 10 * time.Second
	}
	if cfg.UserAgent == "" {
		cfg.UserAgent = "goichi"
	}
	if !outgoing.ValidValue(cfg.UserAgent) {
		panic("httpclient: UserAgent holds a control character")
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.TLS != nil {
		tlsConfig = cfg.TLS.Clone()
	}

	c := &Client{cfg: cfg, dial: newDialer(cfg.AllowHosts, cfg.AllowNetworks)}
	if cfg.HTTP2 {
		c.std = &http.Transport{
			DialContext:            c.dial.dial,
			TLSClientConfig:        tlsConfig,
			ForceAttemptHTTP2:      true,
			DisableCompression:     true,
			MaxConnsPerHost:        cfg.MaxConnsPerHost,
			MaxIdleConnsPerHost:    cfg.MaxConnsPerHost,
			IdleConnTimeout:        cfg.IdleTimeout,
			MaxResponseHeaderBytes: headerLimit,
		}
		return c
	}
	c.fast = &fasthttp.Client{
		NoDefaultUserAgentHeader:  true,
		DisablePathNormalizing:    true,
		TLSConfig:                 tlsConfig,
		MaxConnsPerHost:           cfg.MaxConnsPerHost,
		MaxConnWaitTimeout:        cfg.Timeout,
		MaxIdleConnDuration:       cfg.IdleTimeout,
		MaxIdemponentCallAttempts: 2,
		MaxResponseBodySize:       cfg.MaxResponseSize,
		ReadBufferSize:            headerLimit,
		ConfigureClient: reuse.Configure(func(addr string, timeout time.Duration) (net.Conn, error) {
			if timeout <= 0 || timeout > cfg.Timeout {
				timeout = cfg.Timeout
			}
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			return c.dial.dial(ctx, "tcp", addr)
		}),
	}
	return c
}

const headerLimit = 16 << 10

// Get requests url.
func (c *Client) Get(ctx context.Context, url string) (*Response, error) {
	return c.Do(ctx, &Request{URL: url})
}

// PostJSON sends v as JSON to url.
func (c *Client) PostJSON(ctx context.Context, url string, v any) (*Response, error) {
	return c.Do(ctx, &Request{Method: http.MethodPost, URL: url, JSON: v})
}

// CloseIdle closes the connections that are not in use.
func (c *Client) CloseIdle() {
	if c.std != nil {
		c.std.CloseIdleConnections()
		return
	}
	c.fast.CloseIdleConnections()
}

// Do sends req. An answer of any status is no error, so check Response.Status
// or OK. The error names the method and the host and leaves the path and the
// query out, which may hold secrets. It wraps ErrForbidden, ErrTooLarge,
// ErrRedirect or, for a request out of time, context.DeadlineExceeded.
//
// A GET, HEAD or PUT is sent again once when the connection breaks before the
// answer starts; any other method never is. With HTTP2, net/http decides: a GET,
// HEAD, OPTIONS or TRACE without a body, or a request without one that carries an
// Idempotency-Key header.
func (c *Client) Do(ctx context.Context, req *Request) (*Response, error) {
	body := req.Body
	if req.JSON != nil {
		var err error
		if body, err = json.Marshal(req.JSON); err != nil {
			return nil, fmt.Errorf("httpclient: %w", err)
		}
	}
	h, err := outgoing.Prepare("httpclient", req.Method, req.URL, req.Header, body, req.JSON != nil)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, h.Fail(err)
	}
	deadline := time.Now().Add(c.cfg.Timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}

	for redirects := 0; ; redirects++ {
		res, err := c.send(ctx, h, deadline)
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

func (c *Client) send(ctx context.Context, h *outgoing.Hop, deadline time.Time) (*Response, error) {
	if c.std != nil {
		return c.sendStd(ctx, h, deadline)
	}

	req := fasthttp.AcquireRequest()
	req.SetRequestURI(h.URL.String())
	req.Header.SetMethod(h.Method)
	for k, v := range h.Header {
		req.Header.Set(k, v)
	}
	if h.Header["User-Agent"] == "" {
		req.Header.Set("User-Agent", c.cfg.UserAgent)
	}

	res := new(Response)
	var err error
	if ctx.Done() == nil {
		req.SetBodyRaw(h.Body)
		err = c.fast.DoDeadline(req, &res.fast, deadline)
		fasthttp.ReleaseRequest(req)
	} else {
		// fasthttp cannot be interrupted: on cancellation the request runs on
		// until the deadline, with a body of its own.
		req.SetBody(h.Body)
		done := make(chan error, 1)
		go func() {
			defer func() {
				if r := recover(); r != nil {
					done <- fmt.Errorf("panic: %v\n%s", r, debug.Stack())
				}
			}()
			err := c.fast.DoDeadline(req, &res.fast, deadline)
			fasthttp.ReleaseRequest(req)
			done <- err
		}()
		select {
		case err = <-done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	switch {
	case err == nil:
	case errors.Is(err, fasthttp.ErrBodyTooLarge):
		return nil, fmt.Errorf("%w: over %d bytes", ErrTooLarge, c.cfg.MaxResponseSize)
	default:
		return nil, timedOut(err)
	}
	res.Status = res.fast.StatusCode()
	res.Body = res.fast.Body()
	return res, nil
}

func (c *Client) sendStd(ctx context.Context, h *outgoing.Hop, deadline time.Time) (*Response, error) {
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, h.Method, h.URL.String(), bytes.NewReader(h.Body))
	if err != nil {
		return nil, errors.New("malformed request")
	}
	for k, v := range h.Header {
		req.Header.Set(k, v)
	}
	if h.Header["User-Agent"] == "" {
		req.Header.Set("User-Agent", c.cfg.UserAgent)
	}
	if len(h.Body) == 0 {
		req.Body, req.GetBody = nil, nil
	}
	res, err := c.std.RoundTrip(req)
	if err != nil {
		return nil, timedOut(err)
	}
	defer res.Body.Close()
	limit := int64(c.cfg.MaxResponseSize)
	if res.ContentLength > limit && h.Method != http.MethodHead {
		return nil, fmt.Errorf("%w: over %d bytes", ErrTooLarge, limit)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, timedOut(err)
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("%w: over %d bytes", ErrTooLarge, limit)
	}
	return &Response{Status: res.StatusCode, Body: body, std: res.Header}, nil
}

func timedOut(err error) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	var t interface{ Timeout() bool }
	if errors.As(err, &t) && t.Timeout() {
		return context.DeadlineExceeded
	}
	return err
}
