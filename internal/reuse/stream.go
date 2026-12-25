package reuse

import (
	"net"
	"sync"
	"time"

	"github.com/valyala/fasthttp"
)

// ConfigureStreams is Configure for a client whose answers may be streamed.
// Give every answer it gets to Received.
func ConfigureStreams(dial Dial) func(*fasthttp.HostClient) error {
	return configure(dial, true)
}

// host counts the streams of a HostClient. Each may hold its connection for
// hours, so it does not use up one of those other requests share.
type host struct {
	client  *fasthttp.HostClient
	limit   int
	mu      sync.Mutex
	streams int
}

func (h *host) add(n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.streams += n
	h.client.SetMaxConns(h.limit + h.streams)
}

// addr is how a response tells which connection it came over: fasthttp keeps
// nothing of that but the addresses.
type addr struct {
	net.Addr
	conn  *conn
	plain addrs
}

type addrs struct {
	net.Conn
	local, remote net.Addr
}

func (a *addrs) LocalAddr() net.Addr  { return a.local }
func (a *addrs) RemoteAddr() net.Addr { return a.remote }

func (c *conn) RemoteAddr() net.Addr {
	if c.from == nil {
		return c.Conn.RemoteAddr()
	}
	return c.from
}

// Received readies an answer for use. When its body is a stream, the time for
// the request does not apply to it any more: it may take as long as it likes,
// but not stay silent for longer than silence. Call done once the stream is
// closed.
func Received(res *fasthttp.Response, silence time.Duration) (done func()) {
	a, ok := res.RemoteAddr().(*addr)
	if !ok {
		return func() {}
	}
	res.ParseNetConn(&a.plain)
	if !res.IsBodyStream() {
		return func() {}
	}
	a.conn.silence = silence
	a.conn.host.add(1)
	return sync.OnceFunc(func() { a.conn.host.add(-1) })
}
