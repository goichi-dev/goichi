package goichi

import (
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/goichi-dev/goichi/internal/netutil"
	"github.com/goichi-dev/goichi/protocol"
	"github.com/soheilhy/cmux"
)

const (
	maxSniff = 64 << 10
	acmeALPN = "acme-tls/1"
)

// serveOn serves the app on the port open until it is stopped, after splitting
// it between the protocols when multiplexing is on.
func (a *App) serveOn(open func() (net.Listener, error), addr string, timeout time.Duration) error {
	conf, err := a.mainTLS()
	if err != nil {
		return fmt.Errorf("tls: %w", err)
	}
	ln, err := open()
	if err != nil {
		return fmt.Errorf("failed to listen: %w", err)
	}
	a.printStartup(addr)
	if !a.Config.Server.EnablePortMultiplexing {
		return a.serveUntilStopped(ln, ln, nil, a.shutdownTimeout(timeout))
	}
	httpLn, m := a.sharePort(ln, conf)
	return a.serveUntilStopped(ln, httpLn, m, a.shutdownTimeout(timeout))
}

// mainTLS returns the TLS configuration of the main port, or nil when it serves
// clear text. A TLSConfig is copied, raised to TLS 1.2 at the lowest and offers
// HTTP/1.1, plus the ACME challenge protocol when it listed it.
func (a *App) mainTLS() (*tls.Config, error) {
	cfg := &a.Config.Server
	if cfg.TLSConfig == nil {
		return netutil.LoadTLS(cfg.TLSCertFile, cfg.TLSKeyFile)
	}
	conf := floorTLS(cfg.TLSConfig)
	if get := conf.GetConfigForClient; get != nil {
		conf.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			c, err := get(hello)
			if c == nil || err != nil {
				return c, err
			}
			c = floorTLS(c)
			c.NextProtos = conf.NextProtos
			c.GetConfigForClient = nil
			return c, nil
		}
	}
	return conf, nil
}

// floorTLS returns a copy of c that accepts TLS 1.2 at the lowest and offers
// HTTP/1.1, plus the ACME challenge protocol when c listed it.
func floorTLS(c *tls.Config) *tls.Config {
	conf := c.Clone()
	conf.MinVersion = max(conf.MinVersion, tls.VersionTLS12)
	conf.NextProtos = append([]string{"http/1.1"}, acmeProtos(conf.NextProtos)...)
	return conf
}

// acmeProtos keeps the ACME TLS-ALPN-01 protocol from protos, which a
// certificate manager lists so the CA can prove the name on this port.
func acmeProtos(protos []string) []string {
	if slices.Contains(protos, acmeALPN) {
		return []string{acmeALPN}
	}
	return nil
}

// sharePort splits root between gRPC, MQTT and HTTP. With TLS the handshake
// comes first, so every protocol on the port is encrypted.
func (a *App) sharePort(root net.Listener, conf *tls.Config) (httpLn net.Listener, m cmux.CMux) {
	if conf != nil {
		conf.NextProtos = append([]string{"http/1.1", "h2", "mqtt"}, acmeProtos(conf.NextProtos)...)
		root = tls.NewListener(root, conf)
	}
	m = cmux.New(root)
	wait := netutil.FirstBytes
	if t := a.Config.Server.ReadTimeout; t > 0 && t < wait {
		wait = t
	}
	m.SetReadTimeout(wait)

	isGRPC := cmux.HTTP2MatchHeaderFieldSendSettings("content-type", "application/grpc")
	a.shared = map[protocol.ProtocolHandler]net.Listener{}
	for _, h := range a.GetProtocols().GetAll() {
		var ln net.Listener
		switch h.GetName() {
		case "grpc":
			ln = m.MatchWithWriters(func(w io.Writer, r io.Reader) bool {
				return isGRPC(w, io.LimitReader(r, maxSniff))
			})
		case "mqtt":
			ln = m.Match(func(r io.Reader) bool {
				buf := make([]byte, 1)
				if _, err := io.ReadFull(r, buf); err != nil {
					return false
				}
				return buf[0] == 0x10
			})
		default:
			continue
		}
		ln = newPortPart(ln)
		a.shared[h] = ln
		h.SetListener(&netutil.Shared{Listener: ln, TLS: conf != nil})
	}
	httpLn = m.Match(cmux.Any())
	return httpLn, m
}

// refuseUnserved closes the part of every protocol on the shared port that did
// not start, since nobody else answers its clients.
func (a *App) refuseUnserved() {
	for h, ln := range a.shared {
		if !h.IsRunning() {
			_ = ln.Close()
		}
	}
}

// portPart is the part of a shared port one protocol accepts from. Closing it
// refuses the clients of that protocol and leaves the port open for the others,
// where cmux would close the port.
type portPart struct {
	net.Listener
	once   sync.Once
	closed chan struct{}
	conns  chan net.Conn
}

func newPortPart(ln net.Listener) *portPart {
	p := &portPart{Listener: ln, closed: make(chan struct{}), conns: make(chan net.Conn)}
	go p.forward()
	return p
}

func (p *portPart) forward() {
	defer p.Close()
	for {
		c, err := p.Listener.Accept()
		if err != nil {
			return
		}
		select {
		case p.conns <- c:
		case <-p.closed:
			_ = c.Close()
		}
	}
}

func (p *portPart) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.closed:
		return nil, net.ErrClosed
	}
}

func (p *portPart) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}

// tlsView shows fasthttp the TLS connection underneath a shared port, so
// RequestCtx.IsTLS and TLSConnectionState keep working.
type tlsView struct{ net.Listener }

func (l tlsView) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	for inner := c; ; {
		switch v := inner.(type) {
		case *tls.Conn:
			return &tlsViewConn{Conn: c, tls: v}, nil
		case *cmux.MuxConn:
			inner = v.Conn
		case *timeoutConn:
			inner = v.Conn
		default:
			return c, nil
		}
	}
}

type tlsViewConn struct {
	net.Conn
	tls *tls.Conn
}

func (c *tlsViewConn) Handshake() error                     { return c.tls.Handshake() }
func (c *tlsViewConn) ConnectionState() tls.ConnectionState { return c.tls.ConnectionState() }
func (c *tlsViewConn) CloseWrite() error                    { return c.tls.CloseWrite() }
func (c *tlsViewConn) NetConn() net.Conn                    { return c.Conn }

func (a *App) printStartup(addr string) {
	if !*a.Config.Server.ShowStartup {
		return
	}
	host := displayHost(addr, a.Config.Server.TLSEnabled())
	banner := a.Config.Server.StartupBanner
	if banner == "" {
		banner = fmt.Sprintf("🚀 %s listening on %s", a.Config.Server.AppName, host)
	}
	log.Println(banner)
	if a.jwtConfig != nil {
		log.Print("🔒 JWT auth: on for every route not marked NoAuth")
	} else {
		log.Print("🔓 JWT auth: off (Config.JWT has no key)")
	}
	if a.Config.Docs.Enable {
		logDocs(host, a.Config.Docs)
	}
	for _, doc := range a.docsConfigs {
		logDocs(host, doc)
	}
}

func logDocs(host string, d DocsConfig) {
	if !d.DisableScalar {
		log.Printf("📖 Docs: %s%s", host, d.Path)
	}
	if d.SwaggerPath != "" {
		log.Printf("📖 Swagger UI: %s%s", host, d.swaggerPath())
	}
}
