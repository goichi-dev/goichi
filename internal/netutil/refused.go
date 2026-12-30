package netutil

import (
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"sync/atomic"
	"time"

	"github.com/goichi-dev/goichi/core"
	"github.com/valyala/fasthttp"
)

const (
	// ReadOnConns is how many connections of one port are read on at once.
	ReadOnConns = 256

	readOnTime = 30 * time.Second
)

// TooLarge tells a connection that a request was refused for its size, so that
// the rest of it may still come. It is given as a read deadline, which reaches
// the connection through every wrapper fasthttp and crypto/tls put around it.
var TooLarge = time.Unix(0, 413)

// RequestError answers a request that could not be read. It is the ErrorHandler of
// every fasthttp.Server in goichi.
func RequestError(ctx *fasthttp.RequestCtx, err error) { requestError(ctx, err, nil) }

type refusal struct {
	contentType string
	body        []byte
}

// RequestErrorWith is RequestError with the answers of an app. They are asked for once,
// before there is a request: what is sent depends on nothing a client wrote.
func RequestErrorWith(answer func(status int) (contentType string, body []byte)) func(*fasthttp.RequestCtx, error) {
	if answer == nil {
		return RequestError
	}
	answers := make(map[int]refusal, 4)
	for _, status := range [...]int{core.StatusBadRequest, fasthttp.StatusRequestTimeout, fasthttp.StatusRequestEntityTooLarge, fasthttp.StatusRequestHeaderFieldsTooLarge} {
		if ct, body := answer(status); len(body) > 0 {
			answers[status] = refusal{contentType: ct, body: bytes.Clone(body)}
		}
	}
	return func(ctx *fasthttp.RequestCtx, err error) { requestError(ctx, err, answers) }
}

func requestError(ctx *fasthttp.RequestCtx, err error, answers map[int]refusal) {
	status, msg := core.StatusBadRequest, "malformed request"
	if _, ok := errors.AsType[*fasthttp.ErrSmallBuffer](err); ok {
		status, msg = fasthttp.StatusRequestHeaderFieldsTooLarge, "request header too large"
	} else if errors.Is(err, fasthttp.ErrBodyTooLarge) {
		status, msg = fasthttp.StatusRequestEntityTooLarge, "request body too large"
	} else if t, ok := errors.AsType[net.Error](err); ok && t.Timeout() {
		status, msg = fasthttp.StatusRequestTimeout, "request timeout"
	}
	ctx.SetStatusCode(status)
	if own, ok := answers[status]; ok {
		ctx.SetContentType(own.contentType)
		ctx.SetBody(own.body)
	} else {
		_ = core.WriteJSONError(ctx, msg)
	}
	tooLarge := status == fasthttp.StatusRequestEntityTooLarge || status == fasthttp.StatusRequestHeaderFieldsTooLarge
	if conn := ctx.Conn(); tooLarge && conn != nil {
		_ = conn.SetReadDeadline(TooLarge)
	}
}

// ReadOn ends the sending side of a connection and throws away what still comes
// in, until the client closes its side or the time is up: read, but no more than
// 30 seconds. Closed at once, the connection would answer the rest of a request
// that is too large with a reset, and most clients lose the answer they have not
// read yet to that.
func ReadOn(conn net.Conn, read time.Duration) {
	limit := readOnTime
	if read > 0 {
		limit = min(limit, read)
	}
	w, ok := conn.(interface{ CloseWrite() error })
	if ok && w.CloseWrite() == nil && conn.SetReadDeadline(time.Now().Add(limit)) == nil {
		_, _ = io.Copy(io.Discard, conn)
	}
}

// OpenHTTP is Open for a fasthttp.Server whose ErrorHandler is RequestError and
// whose ReadTimeout is read. A port it opens itself reads on after a request that
// is too large, until the listener is closed.
func OpenHTTP(given net.Listener, addr, certFile, keyFile string, read time.Duration) (net.Listener, error) {
	if given != nil {
		return Open(given, addr, certFile, keyFile)
	}
	conf, err := LoadTLS(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("tls: %w", err)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	ln = &httpListener{Listener: ln, read: read}
	if conf != nil {
		ln = tls.NewListener(ln, conf)
	}
	return ln, nil
}

type httpListener struct {
	net.Listener
	read time.Duration

	readingOn atomic.Int32
	conns     Conns
}

func (l *httpListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &httpConn{Conn: c, ln: l}, nil
}

func (l *httpListener) Close() error {
	err := l.Listener.Close()
	l.conns.Close()
	return err
}

func (l *httpListener) readOn(c net.Conn) {
	defer l.readingOn.Add(-1)
	if l.readingOn.Add(1) > ReadOnConns || !l.conns.Add(c) {
		return
	}
	defer l.conns.Remove(c)
	ReadOn(c, l.read)
}

type httpConn struct {
	net.Conn
	ln       *httpListener
	tooLarge atomic.Bool
}

func (c *httpConn) SetReadDeadline(t time.Time) error {
	if t.Equal(TooLarge) {
		c.tooLarge.Store(true)
		return nil
	}
	return c.Conn.SetReadDeadline(t)
}

func (c *httpConn) Close() error {
	if c.tooLarge.Swap(false) {
		c.ln.readOn(c.Conn)
	}
	return c.Conn.Close()
}

func (c *httpConn) NetConn() net.Conn { return c.Conn }
