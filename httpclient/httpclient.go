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
	"net/url"
	"runtime/debug"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/goichi-dev/goichi/internal/reuse"
	"github.com/valyala/fasthttp"
)

var (
	// ErrTooLarge is the error for an answer over MaxResponseSize.
	ErrTooLarge = errors.New("the response is too large")
	// ErrRedirect is the error for a redirect that is not followed: one too
	// many, from https to http, or with a body to another origin.
	ErrRedirect = errors.New("redirect refused")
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
	if !validValue(cfg.UserAgent) {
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
	h, err := prepare(req)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, h.fail(err)
	}
	deadline := time.Now().Add(c.cfg.Timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}

	for redirects := 0; ; redirects++ {
		res, err := c.send(ctx, h, deadline)
		if err != nil {
			return nil, h.fail(err)
		}
		location := res.Header("Location")
		if c.cfg.MaxRedirects <= 0 || location == "" || !isRedirect(res.Status) {
			return res, nil
		}
		if redirects >= c.cfg.MaxRedirects {
			return nil, h.fail(fmt.Errorf("%w: more than %d", ErrRedirect, c.cfg.MaxRedirects))
		}
		if h, err = h.follow(res.Status, location); err != nil {
			return nil, err
		}
	}
}

func (c *Client) send(ctx context.Context, h *hop, deadline time.Time) (*Response, error) {
	if c.std != nil {
		return c.sendStd(ctx, h, deadline)
	}

	req := fasthttp.AcquireRequest()
	req.SetRequestURI(h.url.String())
	req.Header.SetMethod(h.method)
	for k, v := range h.header {
		req.Header.Set(k, v)
	}
	if h.header["User-Agent"] == "" {
		req.Header.Set("User-Agent", c.cfg.UserAgent)
	}

	res := new(Response)
	var err error
	if ctx.Done() == nil {
		req.SetBodyRaw(h.body)
		err = c.fast.DoDeadline(req, &res.fast, deadline)
		fasthttp.ReleaseRequest(req)
	} else {
		// fasthttp cannot be interrupted: on cancellation the request runs on
		// until the deadline, with a body of its own.
		req.SetBody(h.body)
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

func (c *Client) sendStd(ctx context.Context, h *hop, deadline time.Time) (*Response, error) {
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, h.method, h.url.String(), bytes.NewReader(h.body))
	if err != nil {
		return nil, errors.New("malformed request")
	}
	for k, v := range h.header {
		req.Header.Set(k, v)
	}
	if h.header["User-Agent"] == "" {
		req.Header.Set("User-Agent", c.cfg.UserAgent)
	}
	if len(h.body) == 0 {
		req.Body, req.GetBody = nil, nil
	}
	res, err := c.std.RoundTrip(req)
	if err != nil {
		return nil, timedOut(err)
	}
	defer res.Body.Close()
	limit := int64(c.cfg.MaxResponseSize)
	if res.ContentLength > limit && h.method != http.MethodHead {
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

// hop is one request on the wire; a redirect leads to the next.
type hop struct {
	method string
	url    *url.URL
	header map[string]string
	body   []byte
}

func prepare(req *Request) (*hop, error) {
	h := &hop{method: req.Method, body: req.Body}
	if h.method == "" {
		h.method = http.MethodGet
	}
	if !validToken(h.method) || h.method == http.MethodConnect {
		return nil, errors.New("httpclient: invalid method")
	}

	var err error
	if h.url, err = parseURL(nil, req.URL); err != nil {
		return nil, fmt.Errorf("httpclient: %w", err)
	}

	if len(req.Header) > 0 || req.JSON != nil {
		h.header = make(map[string]string, len(req.Header)+1)
	}
	for k, v := range req.Header {
		name := http.CanonicalHeaderKey(k)
		switch name {
		case "Host", "Content-Length", "Transfer-Encoding", "Connection", "Upgrade", "Te", "Trailer", "Keep-Alive", "Proxy-Connection", "Expect":
			return nil, fmt.Errorf("httpclient: the %s header cannot be set", name)
		}
		if !validToken(k) || !validValue(v) {
			return nil, fmt.Errorf("httpclient: the header %q is malformed", k)
		}
		h.header[name] = v
	}
	if req.JSON != nil {
		if h.body, err = json.Marshal(req.JSON); err != nil {
			return nil, fmt.Errorf("httpclient: %w", err)
		}
		if h.header["Content-Type"] == "" {
			h.header["Content-Type"] = "application/json"
		}
	}
	if len(h.body) > 0 && (h.method == http.MethodGet || h.method == http.MethodHead) {
		return nil, fmt.Errorf("httpclient: a %s request has no body", h.method)
	}
	return h, nil
}

func (h *hop) fail(err error) error {
	return fmt.Errorf("httpclient: %s %s: %w", h.method, h.url.Host, err)
}

func isRedirect(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

func (h *hop) follow(status int, location string) (*hop, error) {
	u, err := parseURL(h.url, location)
	if err != nil {
		return nil, h.fail(fmt.Errorf("%w: %w", ErrRedirect, err))
	}
	if h.url.Scheme == "https" && u.Scheme != "https" {
		return nil, h.fail(fmt.Errorf("%w: from https to http", ErrRedirect))
	}

	next := &hop{method: h.method, url: u, header: h.header, body: h.body}
	keepsMethod := status == http.StatusTemporaryRedirect || status == http.StatusPermanentRedirect
	if !keepsMethod && h.method != http.MethodGet && h.method != http.MethodHead {
		next.method, next.body = http.MethodGet, nil
		next.header = make(map[string]string, len(h.header))
		for k, v := range h.header {
			if !strings.HasPrefix(k, "Content-") {
				next.header[k] = v
			}
		}
	}
	if u.Scheme != h.url.Scheme || origin(u) != origin(h.url) {
		if len(next.body) > 0 {
			return nil, h.fail(fmt.Errorf("%w: it would send the body to %s", ErrRedirect, u.Host))
		}
		kept := make(map[string]string, 3)
		for _, k := range []string{"Accept", "Accept-Language", "User-Agent"} {
			if v, ok := next.header[k]; ok {
				kept[k] = v
			}
		}
		next.header = kept
	}
	return next, nil
}

func origin(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return canonicalHost(u.Hostname()) + ":" + port
}

func parseURL(base *url.URL, raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("malformed URL")
	}
	if base != nil {
		u = base.ResolveReference(u)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("the URL is not an absolute http or https URL")
	}
	if u.User != nil {
		return nil, errors.New("the URL holds a user name or password")
	}
	host := u.Hostname()
	if host == "" || u.Opaque != "" {
		return nil, errors.New("the URL has no host")
	}
	for i := range len(host) {
		if b := host[i]; !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.IndexByte("-._:", b) >= 0) {
			return nil, errors.New("the host of the URL holds a character that is not allowed; write an international name in its xn-- form")
		}
	}
	u.Fragment, u.RawFragment = "", ""
	u.RawQuery = escapeQuery(u.RawQuery)
	return u, nil
}

// escapeQuery encodes what may not stand in a request line and leaves the rest
// of the query as it was written.
func escapeQuery(q string) string {
	bad := func(c byte) bool { return c <= ' ' || c >= 0x7f }
	clean := true
	for i := range len(q) {
		if bad(q[i]) {
			clean = false
			break
		}
	}
	if clean {
		return q
	}
	var b strings.Builder
	start := 0
	for i := range len(q) {
		if bad(q[i]) {
			b.WriteString(q[start:i])
			fmt.Fprintf(&b, "%%%02X", q[i])
			start = i + 1
		}
	}
	b.WriteString(q[start:])
	return b.String()
}

func validToken(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if b := s[i]; !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.IndexByte("!#$%&'*+-.^_`|~", b) >= 0) {
			return false
		}
	}
	return true
}

func validValue(s string) bool {
	for i := range len(s) {
		if b := s[i]; b < ' ' && b != '\t' || b == 0x7f {
			return false
		}
	}
	return true
}
