package proxy

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/detached"
	"github.com/valyala/fasthttp"
)

const (
	maxInterim = 5
	maxHeader  = 16 << 10
)

// isUpgrade reports whether the request asks to switch to WebSocket.
func isUpgrade(req *fasthttp.Request) bool {
	if !req.Header.IsGet() || !strings.EqualFold(string(req.Header.Peek("Upgrade")), "websocket") {
		return false
	}
	for _, tok := range connectionTokens(string(req.Header.Peek("Connection"))) {
		if strings.EqualFold(tok, "Upgrade") {
			return true
		}
	}
	return false
}

// doUpgrade forwards a WebSocket upgrade by dialing the upstream and replaying
// the handshake. Only when the upstream answers 101 does it pipe raw bytes in
// both directions: after any other answer the upstream still speaks HTTP, and a
// pipe would carry further requests past the middleware in front of the proxy.
func (p *Proxy) doUpgrade(c *core.Context, up *upstream) error {
	ctx := c.RequestCtx
	if detached.Is(c.Context()) {
		return errors.New("proxy: the Timeout middleware cannot wrap a route that proxies WebSocket")
	}

	target, server, err := p.dialUpgrade(c, up)
	if err != nil {
		return p.fail(c, err)
	}
	handedOver := false
	release := func() {
		target.active.Add(-1)
		_ = server.Close()
	}
	defer func() {
		if !handedOver {
			release()
		}
	}()

	// Build the handshake to replay upstream. Hop-by-hop headers are dropped
	// except Connection/Upgrade, which are exactly what this request is for.
	req := fasthttp.AcquireRequest()
	ctx.Request.CopyTo(req)
	p.setForwardHeaders(c, req)
	_, _, base := dialTarget(target.URL)
	req.SetRequestURI(base + p.rewritePath(c.Route, string(ctx.Path())))
	if q := ctx.URI().QueryString(); len(q) > 0 {
		req.SetRequestURI(string(req.RequestURI()) + "?" + string(q))
	}
	if p.cfg.Host != "" {
		req.Header.SetHost(p.cfg.Host)
	} else {
		req.Header.SetHost(string(ctx.Host()))
	}
	if p.cfg.ModifyRequest != nil {
		p.cfg.ModifyRequest(c, req)
	}

	handshake := bytes.Clone(req.Header.Header())
	fasthttp.ReleaseRequest(req)

	br := bufio.NewReaderSize(server, maxHeader)
	res := fasthttp.AcquireResponse()
	defer fasthttp.ReleaseResponse(res)
	_ = server.SetDeadline(time.Now().Add(p.cfg.Timeout))
	if err := p.shakeHands(server, br, handshake, res); err != nil {
		return p.fail(c, err)
	}
	if res.StatusCode() != fasthttp.StatusSwitchingProtocols {
		p.answer(c, res)
		return nil
	}
	keepHeaders(&res.Header, &ctx.Response.Header)
	// The reader may hold bytes that came right after the header.
	early, _ := br.Peek(br.Buffered())
	accepted := append(bytes.Clone(res.Header.Header()), early...)

	// Hijack runs after the handler returns, once fasthttp hands over the raw
	// connection. Everything below happens on that connection, not on ctx.
	handedOver = true
	ctx.HijackSetNoResponse(true)
	ctx.Hijack(func(client net.Conn) {
		defer release()

		_ = client.SetDeadline(time.Now().Add(p.cfg.Timeout))
		if _, err := client.Write(accepted); err != nil {
			return
		}

		_ = server.SetDeadline(time.Time{})
		_ = client.SetDeadline(time.Time{})
		pipe(client, server)
	})
	return nil
}

// dialUpgrade connects to a target, or to the next one when MaxRetries allows it,
// and counts the connection as active.
func (p *Proxy) dialUpgrade(c *core.Context, up *upstream) (*Target, net.Conn, error) {
	tried := make(map[*Target]bool)
	lastErr := ErrNoTarget
	for range p.cfg.MaxRetries + 1 {
		target := pick(c, up.bal, tried)
		if target == nil {
			break
		}
		tried[target] = true
		addr, secure, _ := dialTarget(target.URL)
		server, err := dialUpstream(addr, secure, p.cfg.TLSConfig, p.cfg.Timeout)
		if err == nil {
			target.active.Add(1)
			return target, server, nil
		}
		lastErr = err
	}
	return nil, nil, lastErr
}

// shakeHands sends the handshake and reads the answer: only its header for a 101,
// whose connection carries on, and the body as well for a refusal.
func (p *Proxy) shakeHands(server net.Conn, br *bufio.Reader, handshake []byte, res *fasthttp.Response) error {
	if _, err := server.Write(handshake); err != nil {
		return err
	}
	for range maxInterim {
		if err := res.Header.Read(br); err != nil {
			return err
		}
		switch status := res.StatusCode(); {
		case status == fasthttp.StatusSwitchingProtocols:
			return nil
		case status == fasthttp.StatusNoContent, status == fasthttp.StatusNotModified:
			return nil
		case status >= 200:
			return res.ReadBody(br, p.cfg.MaxResponseBodySize)
		}
		res.Reset()
	}
	return errors.New("proxy: too many interim responses")
}

const tunnelGrace = 5 * time.Second

// dialTarget splits a target URL into the address to dial, whether to use TLS,
// and the path in front of every request.
func dialTarget(target string) (addr string, secure bool, base string) {
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		return hostPort(target), false, ""
	}
	secure = u.Scheme == "https"
	addr = u.Host
	if u.Port() == "" {
		port := "80"
		if secure {
			port = "443"
		}
		addr = net.JoinHostPort(u.Hostname(), port)
	}
	return addr, secure, u.EscapedPath()
}

// dialUpstream opens a plain or TLS connection to addr.
func dialUpstream(addr string, secure bool, tlsCfg *tls.Config, timeout time.Duration) (net.Conn, error) {
	d := &net.Dialer{Timeout: timeout}
	if !secure {
		return d.Dial("tcp", addr)
	}
	cfg := tlsCfg
	if cfg == nil {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			host = addr
		}
		cfg = &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	}
	return tls.DialWithDialer(d, "tcp", addr, cfg)
}

// pipe copies bytes in both directions until either side closes. The other then
// has tunnelGrace to finish.
func pipe(a, b net.Conn) {
	var wg sync.WaitGroup
	ended := func(dst net.Conn) {
		closeWrite(dst)
		deadline := time.Now().Add(tunnelGrace)
		_ = a.SetDeadline(deadline)
		_ = b.SetDeadline(deadline)
	}
	wg.Go(func() {
		_, _ = io.Copy(b, a)
		ended(b)
	})
	wg.Go(func() {
		_, _ = io.Copy(a, b)
		ended(a)
	})
	wg.Wait()
}

// closeWrite half-closes a connection when the transport supports it, so the
// peer sees EOF while still being able to flush its own remaining bytes.
func closeWrite(c net.Conn) {
	type closeWriter interface{ CloseWrite() error }
	if hijacked, ok := c.(interface{ UnsafeConn() net.Conn }); ok {
		c = hijacked.UnsafeConn()
	}
	if cw, ok := c.(closeWriter); ok {
		_ = cw.CloseWrite()
		return
	}
	_ = c.Close()
}
