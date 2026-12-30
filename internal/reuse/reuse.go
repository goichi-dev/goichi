// Package reuse gives a fasthttp client connections that notice when the server
// closed them while they were idle. fasthttp finds out only after sending the
// request, when a POST can no longer be sent again without carrying it out twice.
//
// They also notice bytes that came after the end of an answer. The next request
// on the connection, often of another client, would get those as its answer.
package reuse

import (
	"crypto/tls"
	"errors"
	"net"
	"os"
	"time"

	"github.com/valyala/fasthttp"
)

const (
	// idleCheck is how long a connection must have been idle to be looked at
	// before its next request.
	idleCheck = time.Second
	// peekTime is how long that look may take.
	peekTime = time.Millisecond
)

// Dial opens a connection to addr within timeout.
type Dial func(addr string, timeout time.Duration) (net.Conn, error)

// Configure returns the ConfigureClient hook of a fasthttp.Client that connects
// with dial.
func Configure(dial Dial) func(*fasthttp.HostClient) error {
	return configure(dial, false)
}

func configure(dial Dial, streams bool) func(*fasthttp.HostClient) error {
	return func(hc *fasthttp.HostClient) error {
		var h *host
		if streams {
			h = &host{client: hc, limit: hc.MaxConns}
			if h.limit <= 0 {
				h.limit = fasthttp.DefaultMaxConnsPerHost
			}
		}
		var conf *tls.Config
		if hc.IsTLS {
			conf = &tls.Config{MinVersion: tls.VersionTLS12}
			if hc.TLSConfig != nil {
				conf = hc.TLSConfig.Clone()
			}
		}
		hc.DialTimeout = func(addr string, timeout time.Duration) (net.Conn, error) {
			c := &conn{host: h, dial: dial, addr: addr, timeout: timeout, tls: conf}
			if err := c.open(timeout); err != nil {
				return nil, err
			}
			return c, nil
		}
		return nil
	}
}

type conn struct {
	net.Conn
	raw     net.Conn
	look    *look
	host    *host
	from    *addr
	dial    Dial
	addr    string
	timeout time.Duration
	tls     *tls.Config

	answered      bool
	used          time.Time
	readDeadline  time.Time
	writeDeadline time.Time
	silence       time.Duration
}

func (c *conn) open(timeout time.Duration) error {
	if timeout <= 0 {
		timeout = fasthttp.DefaultDialTimeout
	}
	deadline := time.Now().Add(timeout)
	raw, err := c.dial(c.addr, timeout)
	if err != nil {
		return err
	}
	c.raw, c.Conn, c.look = raw, raw, newLook(raw)
	if c.host != nil {
		c.from = &addr{Addr: raw.RemoteAddr(), conn: c, plain: addrs{local: raw.LocalAddr(), remote: raw.RemoteAddr()}}
	}
	if c.tls == nil {
		return nil
	}
	conf := c.tls
	if conf.ServerName == "" {
		host, _, err := net.SplitHostPort(c.addr)
		if err != nil {
			host = c.addr
		}
		conf = conf.Clone()
		conf.ServerName = host
	}
	secure := tls.Client(raw, conf)
	_ = raw.SetDeadline(deadline)
	if err := secure.Handshake(); err != nil {
		_ = raw.Close()
		return err
	}
	_ = raw.SetDeadline(time.Time{})
	c.Conn = secure
	return nil
}

// Handshake tells fasthttp that the connection is encrypted already.
func (c *conn) Handshake() error { return nil }

func (c *conn) Read(b []byte) (int, error) {
	if c.silence > 0 {
		_ = c.Conn.SetReadDeadline(time.Now().Add(c.silence))
	}
	n, err := c.Conn.Read(b)
	c.answered, c.used = true, time.Now()
	return n, err
}

// Write sends a request, on a new connection when the server has closed this one
// since the last answer.
func (c *conn) Write(b []byte) (int, error) {
	if c.answered && c.useless() {
		_ = c.raw.Close()
		timeout := c.timeout
		if left := time.Until(c.writeDeadline); !c.writeDeadline.IsZero() && (timeout <= 0 || left < timeout) {
			timeout = max(left, time.Millisecond)
		}
		if err := c.open(timeout); err != nil {
			return 0, err
		}
		_ = c.Conn.SetReadDeadline(c.readDeadline)
		_ = c.Conn.SetWriteDeadline(c.writeDeadline)
	}
	c.answered = false
	return c.Conn.Write(b)
}

// useless looks for the end of the connection, or for bytes nobody asked for.
func (c *conn) useless() bool {
	if c.tls != nil && c.has(c.Conn, time.Unix(1, 0)) { // decrypted already
		return true
	}
	if c.look != nil {
		if arrived := c.look.now(); arrived || seesEnd {
			return arrived
		}
	}
	return time.Since(c.used) >= idleCheck && c.has(c.raw, time.Now().Add(peekTime))
}

// has reports whether from has anything to read until then, its end included.
func (c *conn) has(from net.Conn, until time.Time) bool {
	_ = c.raw.SetReadDeadline(until)
	var b [1]byte
	n, err := from.Read(b[:])
	_ = c.raw.SetReadDeadline(c.readDeadline)
	return n > 0 || !errors.Is(err, os.ErrDeadlineExceeded)
}

func (c *conn) SetDeadline(t time.Time) error {
	c.readDeadline, c.writeDeadline, c.silence = t, t, 0
	return c.Conn.SetDeadline(t)
}

func (c *conn) SetReadDeadline(t time.Time) error {
	c.readDeadline, c.silence = t, 0
	return c.Conn.SetReadDeadline(t)
}

func (c *conn) SetWriteDeadline(t time.Time) error {
	c.writeDeadline = t
	return c.Conn.SetWriteDeadline(t)
}
