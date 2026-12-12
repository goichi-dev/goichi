package mqtt

import (
	"log"
	"log/slog"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/goichi-dev/goichi/internal/netutil"
	"github.com/mochi-mqtt/server/v2/listeners"
)

// brokerListener hands connections to the broker, which does not bound those
// that have not sent CONNECT yet: they get netutil.FirstBytes for it, and at
// most limit connections are open at once. Stopping closes them too, since the
// broker waits for them without knowing them.
type brokerListener struct {
	id    string
	ln    net.Listener
	limit int64

	open   atomic.Int64
	conns  netutil.Conns
	closed sync.Once
	done   chan struct{}
}

func newBrokerListener(ln net.Listener, limit int64) *brokerListener {
	return &brokerListener{id: "t1", ln: ln, limit: limit, done: make(chan struct{})}
}

func (l *brokerListener) ID() string { return l.id }

func (l *brokerListener) Address() string { return l.ln.Addr().String() }

func (l *brokerListener) Protocol() string { return "tcp" }

func (l *brokerListener) Init(*slog.Logger) error { return nil }

func (l *brokerListener) Serve(establish listeners.EstablishFn) {
	netutil.AcceptLoop(l.ln, l.done,
		func(err error) { log.Printf("[MQTT] Accept error: %v", err) },
		func(conn net.Conn) {
			defer conn.Close()
			if !l.conns.Add(conn) {
				return
			}
			defer l.conns.Remove(conn)
			defer l.open.Add(-1)
			if l.open.Add(1) > l.limit {
				return
			}
			_ = conn.SetDeadline(time.Now().Add(netutil.FirstBytes))
			_ = establish(l.id, conn)
		})
}

func (l *brokerListener) Close(closeClients listeners.CloseFn) {
	l.closed.Do(func() {
		close(l.done)
		_ = l.ln.Close()
		closeClients(l.id)
		l.conns.Close()
		l.conns.Wait()
	})
}
