// Package proxy provides reverse proxying for goichi: an HTTP reverse proxy
// mounted as middleware, and a raw TCP proxy that fronts any byte-stream
// service (Postgres, MySQL, Redis, an SMTP relay) as a protocol server.
package proxy

import (
	"bytes"
	"crypto/tls"
	"errors"
	"log"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/formbody"
	"github.com/goichi-dev/goichi/internal/logtext"
	"github.com/goichi-dev/goichi/internal/reuse"
	"github.com/valyala/fasthttp"
)

var (
	// ErrNoTarget is returned when every target is unhealthy.
	ErrNoTarget = errors.New("proxy: no healthy target available")
	// ErrUnknownUpstream is returned when Config.Select names no upstream.
	ErrUnknownUpstream = errors.New("proxy: no upstream of that name")

	errHookPanic = errors.New("proxy: a data hook panicked")

	// hopByHopHeaders are connection-scoped and must not be forwarded upstream or
	// back to the client (RFC 9110 7.6.1). Connection itself is handled separately
	// because it also names further headers to drop.
	hopByHopHeaders = []string{
		"Keep-Alive",
		"Proxy-Authenticate",
		"Proxy-Authorization",
		"TE",
		"Trailer",
		"Transfer-Encoding",
		"Upgrade",
	}

	forwardedPrefix = []byte("x-forwarded-")
	clientHeaders   = [][]byte{
		[]byte("forwarded"),
		[]byte("x-real-ip"),
		[]byte("cf-connecting-ip"),
		[]byte("true-client-ip"),
	}
)

// Config configures an HTTP reverse proxy.
type Config struct {
	// Target is the base URL of a single upstream ("http://localhost:8080").
	// Use Targets instead to balance across several.
	Target string
	// Targets is the upstream pool. When set, Target is ignored.
	Targets []*Target
	// Select picks the upstream for each request by its name in Upstreams: by
	// tenant, by header, by version. Target and Targets are not used with it. A
	// name that is not there is answered 404, so a client's value can be returned
	// as it is and still reach no address the app did not list. Check that the
	// caller may use the upstream it names, as for any other input.
	Select func(c *core.Context) string
	// Upstreams are the pools Select chooses from. Each is balanced and health
	// checked on its own. SetUpstream and RemoveUpstream change them later.
	Upstreams map[string][]*Target
	// Balancer selects a target per request. Default RoundRobin.
	Balancer Algorithm
	// StripPrefix is removed from the path before forwarding ("/api/v1"). It
	// matches whole segments: "/api" leaves "/apis" alone.
	StripPrefix string
	// AddPrefix is prepended to the path after StripPrefix is applied.
	AddPrefix string
	// Host is the Host header sent upstream. Empty sends the target's own host;
	// a WebSocket upgrade then keeps the inbound Host, which upstreams compare
	// with Origin.
	Host string
	// PreserveHost sends the inbound Host upstream when Host is empty. The client
	// chooses that value, so the upstream must not trust it.
	PreserveHost bool
	// Timeout is the deadline for one upstream request. Default 30s. An answer
	// that is streamed has to begin within it and may then take longer.
	Timeout time.Duration
	// Stream sends answers on while they arrive, and does not read them whole
	// first: a large download then takes no memory, and slow output reaches the
	// client at once. Event streams (text/event-stream) are always sent that way,
	// and answers of up to 64 KiB whose length is known never. Cache, ETag and
	// Compress leave a streamed answer alone, ModifyResponse sees its headers
	// only, and one that breaks off midway breaks off for the client too, since
	// it is too late for a 502 then.
	Stream bool
	// StreamTimeout is how long the upstream may be silent in the middle of a
	// streamed answer before it is ended. Default 60s. An event stream that is
	// quiet for longer should send a comment line now and then, as Context.SSE
	// does every 15 seconds.
	StreamTimeout time.Duration
	// IdleTimeout is how long an unused upstream connection is kept. It should be
	// shorter than the upstream's own: a POST sent on a connection the upstream
	// is closing at that moment fails, and is not sent twice. Default 10s.
	IdleTimeout time.Duration
	// MaxRetries is how many other targets are tried after a transport
	// failure. Default 0. A request that may have reached a target is tried again
	// only when its method is idempotent, so a POST is not carried out twice.
	MaxRetries int
	// MaxResponseBodySize caps the upstream response body in bytes. Zero uses
	// the fasthttp default. It does not apply to event streams.
	MaxResponseBodySize int
	// HealthCheck configures background probing of the target pool.
	HealthCheck HealthCheck
	// TLSConfig is used for https upstreams.
	TLSConfig *tls.Config
	// WebSocket passes WebSocket upgrades on: once the upstream has accepted one,
	// bytes are piped both ways. An upgrade to any other protocol, such as h2c, is
	// forwarded as a plain request, since it would let the client send requests
	// past the routes and middleware in front of the proxy.
	WebSocket bool
	// ModifyRequest can adjust the outgoing request before it is sent.
	ModifyRequest func(c *core.Context, req *fasthttp.Request)
	// ModifyResponse can adjust the upstream response before it is returned. The
	// body of a streamed one is not there yet: res.IsBodyStream is true, and
	// res.Body would wait for all of it.
	ModifyResponse func(c *core.Context, res *fasthttp.Response)
	// ErrorHandler replaces the default answer when no upstream answered: 504
	// after a timeout, 404 for ErrUnknownUpstream, otherwise 502.
	ErrorHandler func(c *core.Context, err error)
}

// SetDefaults fills in the timeouts and normalizes the configured targets.
func (c *Config) SetDefaults() {
	if c.Timeout <= 0 {
		c.Timeout = 30 * time.Second
	}
	if c.StreamTimeout <= 0 {
		c.StreamTimeout = 60 * time.Second
	}
	if c.IdleTimeout <= 0 {
		c.IdleTimeout = 10 * time.Second
	}
	if c.Target != "" {
		c.Target = normalizeURL(c.Target)
	}
	for _, t := range c.Targets {
		t.URL = normalizeURL(t.URL)
	}
	c.StripPrefix = strings.TrimSuffix(c.StripPrefix, "/")
	c.AddPrefix = strings.TrimSuffix(c.AddPrefix, "/")
}

func normalizeURL(u string) string {
	if u != "" && !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		u = "http://" + u
	}
	return strings.TrimSuffix(u, "/")
}

// Proxy is a configured HTTP reverse proxy. Use New to mount one as
// middleware, or NewProxy to own its lifecycle and call Do from a handler.
type Proxy struct {
	cfg    Config
	client *fasthttp.Client
	stream func(h *fasthttp.ResponseHeader) bool
	single *upstream
	once   sync.Once

	mu      sync.RWMutex
	named   map[string]*upstream
	running bool
}

// NewProxy returns a Proxy for cfg. Call Start to begin health checking. It
// panics when cfg mixes Select with Target or Targets, has Upstreams without
// Select, or lists an upstream that cannot work.
func NewProxy(cfg Config) *Proxy {
	if cfg.Select != nil && (cfg.Target != "" || len(cfg.Targets) > 0) {
		panic("proxy: Select chooses from Upstreams, not from Target or Targets")
	}
	if cfg.Select == nil && len(cfg.Upstreams) > 0 {
		panic("proxy: Upstreams needs Select")
	}
	cfg.SetDefaults()

	targets := cfg.Targets
	if len(targets) == 0 && cfg.Target != "" {
		targets = []*Target{{URL: cfg.Target}}
	}

	client := &fasthttp.Client{
		ReadTimeout:         cfg.Timeout,
		WriteTimeout:        cfg.Timeout,
		MaxResponseBodySize: cfg.MaxResponseBodySize,
		MaxConnWaitTimeout:  cfg.Timeout,
		MaxIdleConnDuration: cfg.IdleTimeout,
		ReadBufferSize:      maxHeader,
		TLSConfig:           cfg.TLSConfig,
		// The proxy rewrites the request URI itself, so fasthttp must not
		// normalize the path again and change what the client sent.
		DisablePathNormalizing:   true,
		NoDefaultUserAgentHeader: true,
		ConfigureClient:          reuse.ConfigureStreams(fasthttp.DialDualStackTimeout),
	}

	p := &Proxy{cfg: cfg, client: client}
	p.stream = p.streams
	if cfg.Select == nil {
		p.single = p.newUpstream(targets)
		return p
	}
	p.named = make(map[string]*upstream, len(cfg.Upstreams))
	for name, targets := range cfg.Upstreams {
		mustTargets(name, targets)
		p.named[name] = p.newUpstream(targets)
	}
	return p
}

// Start begins background health checking. It is safe to call more than once.
func (p *Proxy) Start() {
	p.once.Do(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.running = true
		if p.single != nil {
			p.single.checker.start()
		}
		for _, up := range p.named {
			up.checker.start()
		}
	})
}

// Stop ends background health checking.
func (p *Proxy) Stop() {
	p.mu.Lock()
	p.running = false
	p.mu.Unlock()
	for _, up := range p.upstreams() {
		up.checker.stop()
	}
}

// Targets returns the targets of every upstream, so callers can report health.
func (p *Proxy) Targets() []*Target {
	var all []*Target
	for _, up := range p.upstreams() {
		all = append(all, up.bal.Targets()...)
	}
	return all
}

// New returns middleware that forwards every request it handles upstream. It
// never calls next: mount it on a route or group the proxy owns.
func New(cfg Config) core.Middleware {
	p := NewProxy(cfg)
	p.Start()
	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			return p.Do(c)
		}
	}
}

// Balance is New with an explicit target pool, matching the shape most
// load-balancer configurations want.
func Balance(targets []string, cfg Config) core.Middleware {
	pool := make([]*Target, 0, len(targets))
	for _, t := range targets {
		pool = append(pool, &Target{URL: t})
	}
	cfg.Targets = pool
	return New(cfg)
}

// Do forwards one request to an upstream and writes the response into c.
func (p *Proxy) Do(c *core.Context) error {
	ctx := c.RequestCtx

	up := p.choose(c)
	if up == nil {
		return p.fail(c, ErrUnknownUpstream)
	}
	if p.cfg.WebSocket && isUpgrade(&ctx.Request) {
		return p.doUpgrade(c, up)
	}

	req := fasthttp.AcquireRequest()
	res := fasthttp.AcquireResponse()
	defer fasthttp.ReleaseRequest(req)
	defer func() {
		if res != nil {
			fasthttp.ReleaseResponse(res)
		}
	}()

	// Copy rather than mutate the inbound request: it is still needed for
	// logging and error handling after the proxy returns, and hop-by-hop
	// headers must be stripped from the copy only. Request.CopyTo would also copy
	// that the client came over TLS, and then dial every target with TLS.
	ctx.Request.Header.CopyTo(&req.Header)
	if len(ctx.Request.Header.MultipartFormBoundary()) > 0 {
		if err := copyMultipart(ctx, req); err != nil {
			return p.fail(c, err)
		}
	} else if body := ctx.Request.Body(); len(body) > 0 {
		req.SetBody(body)
	}
	stripRequestHopByHop(&req.Header)
	p.setForwardHeaders(c, req)

	path := p.rewritePath(c.Route, string(ctx.Path()))
	query := ctx.URI().QueryString()

	tried := make(map[*Target]bool)
	attempts := p.cfg.MaxRetries + 1
	var lastErr error

	for i := 0; i < attempts; i++ {
		target := pick(c, up.bal, tried)
		if target == nil {
			break
		}
		tried[target] = true

		uri := target.URL + path
		if len(query) > 0 {
			uri += "?" + string(query)
		}
		req.SetRequestURI(uri)
		if p.cfg.Host != "" || p.cfg.PreserveHost {
			req.Header.SetHost(p.hostHeader(c))
			req.UseHostHeader = true
		}

		if p.cfg.ModifyRequest != nil {
			p.cfg.ModifyRequest(c, req)
		}

		res.StreamBody, res.StreamBodyIf = true, p.stream
		target.active.Add(1)
		err := p.client.DoTimeout(req, res, p.cfg.Timeout)
		if err == nil {
			done := reuse.Received(res, p.cfg.StreamTimeout)
			if !res.IsBodyStream() {
				target.active.Add(-1)
				p.answer(c, res)
				return nil
			}
			answer := res
			res = nil
			p.sendOn(c, answer, func() { done(); target.active.Add(-1) })
			return nil
		}
		target.active.Add(-1)

		lastErr = err
		res.Reset()
		if !canRetry(&req.Header, err) {
			break
		}
	}

	if lastErr == nil {
		lastErr = ErrNoTarget
	}
	return p.fail(c, lastErr)
}

// answer sends the response of an upstream to the client.
func (p *Proxy) answer(c *core.Context, res *fasthttp.Response) {
	out := &c.RequestCtx.Response
	prepareHeaders(res, out)
	res.CopyTo(out)
	p.modify(c, out)
}

func prepareHeaders(res, out *fasthttp.Response) {
	stripResponseHopByHop(&res.Header)
	res.Header.SetNoDefaultContentType(true)
	keepHeaders(&res.Header, &out.Header)
}

func (p *Proxy) modify(c *core.Context, out *fasthttp.Response) {
	if p.cfg.ModifyResponse != nil {
		p.cfg.ModifyResponse(c, out)
	}
}

// keepHeaders adds to an upstream's answer what the middleware in front of the
// proxy has set, unless the upstream sent the same header.
func keepHeaders(res, set *fasthttp.ResponseHeader) {
	for k, v := range set.All() {
		switch string(k) {
		case "Content-Type", "Content-Length", "Content-Encoding", "Connection", "Server", "Date":
			continue
		case "Set-Cookie", "Vary":
		default:
			if len(res.PeekBytes(k)) > 0 {
				continue
			}
		}
		res.AddBytesKV(k, v)
	}
}

// hostHeader is the Host a configuration with Host or PreserveHost sends.
func (p *Proxy) hostHeader(c *core.Context) string {
	if p.cfg.Host != "" {
		return p.cfg.Host
	}
	return string(c.RequestCtx.Host())
}

// canRetry reports whether another target may get the request after err: always
// when no connection was made, otherwise only if carrying it out twice is the
// same as once.
func canRetry(h *fasthttp.RequestHeader, err error) bool {
	if _, ok := errors.AsType[*fasthttp.ErrDialWithUpstream](err); ok {
		return true
	}
	return h.IsGet() || h.IsHead() || h.IsPut() || h.IsDelete() || h.IsOptions() || h.IsTrace()
}

// pick chooses a healthy target that has not been tried for this request.
func pick(c *core.Context, bal *Balancer, tried map[*Target]bool) *Target {
	return bal.pick(c.ClientIP().String(), tried)
}

// copyMultipart gives req the body of a multipart request. A form fasthttp
// read with the request that cannot be written back with the sender's
// boundary is sent with one of its own (see formbody).
func copyMultipart(ctx *fasthttp.RequestCtx, req *fasthttp.Request) error {
	if err := ctx.Request.BodyWriteTo(req.BodyWriter()); err == nil {
		return nil
	}
	form, err := ctx.Request.MultipartForm()
	if err != nil {
		return err
	}
	body, ct, err := formbody.Write(form)
	if err != nil {
		return err
	}
	req.SetBody(body)
	req.Header.SetContentType(ct)
	return nil
}

func (p *Proxy) fail(c *core.Context, err error) error {
	if p.cfg.ErrorHandler != nil {
		p.cfg.ErrorHandler(c, err)
		return nil
	}
	if errors.Is(err, ErrUnknownUpstream) {
		c.RequestCtx.SetStatusCode(fasthttp.StatusNotFound)
		return core.WriteJSONError(c.RequestCtx, "not found")
	}
	log.Printf("[ERROR] proxy %s %s: %v", c.RequestCtx.Method(), logtext.Safe(c.RequestCtx.Path()), logtext.Value(err))
	if isTimeout(err) {
		c.RequestCtx.SetStatusCode(fasthttp.StatusGatewayTimeout)
		return core.WriteJSONError(c.RequestCtx, "gateway timeout")
	}
	c.RequestCtx.SetStatusCode(fasthttp.StatusBadGateway)
	return core.WriteJSONError(c.RequestCtx, "bad gateway")
}

func isTimeout(err error) bool {
	if errors.Is(err, fasthttp.ErrDialTimeout) || errors.Is(err, fasthttp.ErrTLSHandshakeTimeout) {
		return true
	}
	t, ok := errors.AsType[interface {
		error
		Timeout() bool
	}](err)
	return ok && t.Timeout()
}

// rewritePath applies StripPrefix and AddPrefix to the decoded inbound path and
// encodes the result, so the upstream decodes the same path the middleware in
// front of the proxy saw. When the matched route starts with StripPrefix, the
// router has already matched that part of the path, ignoring ASCII case unless
// RoutingConfig.CaseSensitive is set, so the prefix is cut the same way.
func (p *Proxy) rewritePath(route, path string) string {
	prefix := strings.TrimSuffix(p.cfg.StripPrefix, "/")
	if rest, ok := cutPrefix(path, prefix, underPrefix(route, prefix)); ok && (rest == "" || rest[0] == '/') {
		path = rest
	}
	if p.cfg.AddPrefix != "" {
		path = p.cfg.AddPrefix + path
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Path: path}).EscapedPath()
}

// underPrefix reports whether route lies under prefix: route is prefix or
// continues it with a slash.
func underPrefix(route, prefix string) bool {
	return prefix != "" && strings.HasPrefix(route, prefix) && (len(route) == len(prefix) || route[len(prefix)] == '/')
}

// cutPrefix removes prefix from the start of path, ignoring ASCII case when
// fold is set, as the router does.
func cutPrefix(path, prefix string, fold bool) (string, bool) {
	if !fold {
		return strings.CutPrefix(path, prefix)
	}
	if len(path) < len(prefix) {
		return path, false
	}
	for i := 0; i < len(prefix); i++ {
		a, b := path[i], prefix[i]
		if 'A' <= a && a <= 'Z' {
			a += 'a' - 'A'
		}
		if 'A' <= b && b <= 'Z' {
			b += 'a' - 'A'
		}
		if a != b {
			return path, false
		}
	}
	return path[len(prefix):], true
}

// setForwardHeaders adds the standard forwarding headers. The upstream believes
// this proxy, so what a client claims must not reach it as if the proxy had
// said it: the forwarding headers a request carries are kept only when it comes
// from one of ServerConfig.TrustedProxies, which also has X-Forwarded-For
// appended to rather than replaced. X-Forwarded-Proto reflects the scheme the
// client actually used, X-Forwarded-Host is the Host this proxy received and
// X-Real-IP is Context.ClientIP. A Unix socket has no address to add.
func (p *Proxy) setForwardHeaders(c *core.Context, req *fasthttp.Request) {
	ctx := c.RequestCtx
	ip := ""
	if _, unix := ctx.RemoteAddr().(*net.UnixAddr); !unix {
		ip = ctx.RemoteIP().String()
	}
	trusted := c.FromTrustedProxy()

	chain := ip
	if prior := ctx.Request.Header.PeekAll("X-Forwarded-For"); trusted && len(prior) > 0 {
		chain = string(bytes.Join(prior, []byte(", ")))
		if ip != "" {
			chain += ", " + ip
		}
	}
	dropClientHeaders(&req.Header, trusted)
	req.Header.Del("X-Forwarded-For")
	if chain != "" {
		req.Header.Set("X-Forwarded-For", chain)
	}
	req.Header.Set("X-Forwarded-Host", string(ctx.Host()))

	realIP := ip
	if addr := c.ClientIP(); addr.IsValid() {
		realIP = addr.String()
	}
	req.Header.Del("X-Real-IP")
	if realIP != "" {
		req.Header.Set("X-Real-IP", realIP)
	}

	if len(req.Header.Peek("X-Forwarded-Proto")) == 0 {
		scheme := "http"
		if ctx.IsTLS() {
			scheme = "https"
		}
		req.Header.Set("X-Forwarded-Proto", scheme)
	}
}

func dropClientHeaders(h *fasthttp.RequestHeader, trusted bool) {
	var names []string
	for name := range h.All() {
		if isClientHeader(name) && (!trusted || bytes.IndexByte(name, '_') >= 0) {
			names = append(names, string(name))
		}
	}
	for _, name := range names {
		h.Del(name)
	}
}

func isClientHeader(name []byte) bool {
	var buf [16]byte
	key := buf[:copy(buf[:], name)]
	for i, b := range key {
		switch {
		case b >= 'A' && b <= 'Z':
			key[i] = b + 'a' - 'A'
		case b == '_':
			key[i] = '-'
		}
	}
	if len(name) > len(forwardedPrefix) && bytes.HasPrefix(key, forwardedPrefix) {
		return true
	}
	if len(name) > len(buf) {
		return false
	}
	for _, h := range clientHeaders {
		if bytes.Equal(key, h) {
			return true
		}
	}
	return false
}

// connectionTokens returns the header names listed by a Connection header.
func connectionTokens(value string) []string {
	if value == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	names := make([]string, 0, len(parts))
	for _, name := range parts {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func stripRequestHopByHop(h *fasthttp.RequestHeader) {
	for _, name := range connectionTokens(string(h.Peek("Connection"))) {
		h.Del(name)
	}
	h.Del("Connection")
	h.Del("Proxy-Connection")
	for _, name := range hopByHopHeaders {
		h.Del(name)
	}
}

func stripResponseHopByHop(h *fasthttp.ResponseHeader) {
	for _, name := range connectionTokens(string(h.Peek("Connection"))) {
		h.Del(name)
	}
	h.Del("Connection")
	h.Del("Proxy-Connection")
	for _, name := range hopByHopHeaders {
		h.Del(name)
	}
}
