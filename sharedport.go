package goichi

import (
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net"
	"time"

	"github.com/goichi-dev/goichi/internal/netutil"
	"github.com/soheilhy/cmux"
)

const maxSniff = 64 << 10

// serveOn serves the app on the port open until it is stopped, after splitting
// it between the protocols when multiplexing is on.
func (a *App) serveOn(open func() (net.Listener, error), addr string, timeout time.Duration) error {
	conf, err := netutil.LoadTLS(a.Config.Server.TLSCertFile, a.Config.Server.TLSKeyFile)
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

// sharePort splits root between gRPC, MQTT and HTTP. With TLS the handshake
// comes first, so every protocol on the port is encrypted.
func (a *App) sharePort(root net.Listener, conf *tls.Config) (httpLn net.Listener, m cmux.CMux) {
	if conf != nil {
		conf.NextProtos = []string{"http/1.1", "h2", "mqtt"}
		root = tls.NewListener(root, conf)
	}
	m = cmux.New(root)
	wait := netutil.FirstBytes
	if t := a.Config.Server.ReadTimeout; t > 0 && t < wait {
		wait = t
	}
	m.SetReadTimeout(wait)

	isGRPC := cmux.HTTP2MatchHeaderFieldSendSettings("content-type", "application/grpc")
	grpcLn := m.MatchWithWriters(func(w io.Writer, r io.Reader) bool {
		return isGRPC(w, io.LimitReader(r, maxSniff))
	})
	mqttLn := m.Match(func(r io.Reader) bool {
		buf := make([]byte, 1)
		if _, err := io.ReadFull(r, buf); err != nil {
			return false
		}
		return buf[0] == 0x10
	})
	httpLn = m.Match(cmux.Any())

	for _, h := range a.GetProtocols().GetAll() {
		switch h.GetName() {
		case "grpc":
			h.SetListener(grpcLn)
		case "mqtt":
			h.SetListener(mqttLn)
		}
	}
	return httpLn, m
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
	if a.Config.Docs.Enable {
		log.Printf("📖 Docs: %s%s", host, a.Config.Docs.Path)
	}
	for _, doc := range a.docsConfigs {
		log.Printf("📖 Docs: %s%s", host, doc.Path)
	}
}
