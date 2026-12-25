package goichi

import (
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/soheilhy/cmux"
)

const (
	phaseRead int64 = iota
	phaseIdle
	phaseWrite
	phaseOff
)

const (
	busyRead int32 = 1 << iota
	busyWrite
)

const (
	minSweepInterval = 10 * time.Millisecond
	maxSweepInterval = 500 * time.Millisecond

	// After the answer to a request that is too large, its connection is read for
	// readOnTime at most, and readOnConns of them at once: fewer when
	// ServerConfig.Concurrency is low, since each takes the place of a client that
	// could be served.
	readOnTime  = 30 * time.Second
	readOnConns = 256
)

var (
	errConnTimeout = &timeoutError{}

	// tooLargeMark tells a timeoutConn that a request was refused for its size,
	// so that the rest of it may still come. It is given as a read deadline, which
	// reaches the timeoutConn through every wrapper fasthttp and crypto/tls put
	// around it.
	tooLargeMark = time.Unix(0, 413)
)

type timeoutListener struct {
	net.Listener

	read, write, idle int64

	now      atomic.Int64
	interval time.Duration

	mu     sync.Mutex
	conns  map[*timeoutConn]struct{}
	closed bool

	readingOn    atomic.Int32
	readingOnMax int32
}

func newTimeoutListener(ln net.Listener, read, write, idle time.Duration, concurrency int) net.Listener {
	if idle <= 0 {
		idle = read
	}
	l := &timeoutListener{
		Listener: ln,
		read:     int64(read),
		write:    int64(write),
		idle:     int64(idle),
		conns:    make(map[*timeoutConn]struct{}),
		interval: maxSweepInterval,

		readingOnMax: readOnConns,
	}
	if concurrency > 0 {
		l.readingOnMax = int32(min(concurrency/4, readOnConns))
	}
	for _, d := range [...]time.Duration{read, write, idle} {
		if d > 0 && d/10 < l.interval {
			l.interval = max(d/10, minSweepInterval)
		}
	}
	l.now.Store(time.Now().UnixNano())
	if read > 0 || write > 0 || idle > 0 {
		go l.sweep()
	}
	return l
}

func (l *timeoutListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	tc := &timeoutConn{Conn: c, ln: l}
	tc.state.Store(pack(l.now.Load(), phaseRead))
	l.mu.Lock()
	l.conns[tc] = struct{}{}
	l.mu.Unlock()
	return tc, nil
}

func (l *timeoutListener) Close() error {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	return l.Listener.Close()
}

func (l *timeoutListener) limit(phase int64) int64 {
	switch phase {
	case phaseRead:
		return l.read
	case phaseIdle:
		return l.idle
	case phaseWrite:
		return l.write
	}
	return 0
}

func (l *timeoutListener) sweep() {
	t := time.NewTicker(l.interval)
	defer t.Stop()
	var expired []*timeoutConn
	for range t.C {
		now := time.Now().UnixNano()
		l.now.Store(now)

		l.mu.Lock()
		for c := range l.conns {
			if c.expired(now) {
				delete(l.conns, c)
				expired = append(expired, c)
			}
		}
		done := l.closed && len(l.conns) == 0
		l.mu.Unlock()

		for i, c := range expired {
			c.dropped.Store(true)
			_ = c.Conn.Close()
			expired[i] = nil
		}
		expired = expired[:0]
		if done {
			return
		}
	}
}

func (l *timeoutListener) forget(c *timeoutConn) {
	l.mu.Lock()
	delete(l.conns, c)
	l.mu.Unlock()
}

type timeoutConn struct {
	net.Conn
	ln *timeoutListener

	state    atomic.Int64
	busy     atomic.Int32
	dropped  atomic.Bool
	tooLarge atomic.Bool
	closed   atomic.Bool
}

func pack(start, phase int64) int64 { return start&^3 | phase }

func (c *timeoutConn) expired(now int64) bool {
	s := c.state.Load()
	phase := s & 3
	limit := c.ln.limit(phase)
	if phase == phaseOff || limit <= 0 || now-(s&^3) <= limit {
		return false
	}
	b := c.busy.Load()
	if phase == phaseWrite {
		return b&busyWrite != 0
	}
	return b&busyRead != 0
}

func (c *timeoutConn) Read(p []byte) (int, error) {
	s := c.state.Load()
	if s&3 == phaseWrite {
		c.state.Store(pack(c.ln.now.Load(), phaseIdle))
	}
	c.busy.Or(busyRead)
	n, err := c.Conn.Read(p)
	c.busy.And(^busyRead)
	if n > 0 {
		if s = c.state.Load(); s&3 == phaseIdle {
			c.state.Store(pack(c.ln.now.Load(), phaseRead))
		}
	}
	if err != nil && c.dropped.Load() {
		err = errConnTimeout
	}
	return n, err
}

func (c *timeoutConn) beginWrite() {
	if s := c.state.Load(); s&3 != phaseOff {
		c.state.Store(pack(c.ln.now.Load(), phaseWrite))
	}
}

func (c *timeoutConn) Write(p []byte) (int, error) {
	c.beginWrite()
	c.busy.Or(busyWrite)
	n, err := c.Conn.Write(p)
	c.busy.And(^busyWrite)
	if err != nil && c.dropped.Load() {
		err = errConnTimeout
	}
	return n, err
}

func (c *timeoutConn) ReadFrom(r io.Reader) (int64, error) {
	c.beginWrite()
	c.busy.Or(busyWrite)
	n, err := io.Copy(c.Conn, r)
	c.busy.And(^busyWrite)
	if err != nil && c.dropped.Load() {
		err = errConnTimeout
	}
	return n, err
}

func (c *timeoutConn) release() {
	c.state.Store(phaseOff)
	c.ln.forget(c)
}

func (c *timeoutConn) SetDeadline(t time.Time) error {
	c.release()
	return c.Conn.SetDeadline(t)
}

func (c *timeoutConn) SetReadDeadline(t time.Time) error {
	if t.Equal(tooLargeMark) {
		c.tooLarge.Store(true)
		return nil
	}
	c.release()
	return c.Conn.SetReadDeadline(t)
}

func (c *timeoutConn) SetWriteDeadline(t time.Time) error {
	c.release()
	return c.Conn.SetWriteDeadline(t)
}

func (c *timeoutConn) Close() error {
	if c.closed.CompareAndSwap(false, true) {
		c.ln.forget(c)
		if c.tooLarge.Load() {
			c.readOn()
		}
	}
	return c.Conn.Close()
}

// readOn ends the sending side of a connection and throws away what still comes
// in, until the client closes its side or the time is up. Closed at once, the
// connection would answer the rest of a request that is too large with a reset,
// and most clients lose the answer they have not read yet to that.
func (c *timeoutConn) readOn() {
	defer c.ln.readingOn.Add(-1)
	if c.ln.readingOn.Add(1) > c.ln.readingOnMax {
		return
	}
	limit := readOnTime
	if read := time.Duration(c.ln.read); read > 0 {
		limit = min(limit, read)
	}
	conn := c.Conn
	if m, ok := conn.(*cmux.MuxConn); ok {
		conn = m.Conn
	}
	w, ok := conn.(interface{ CloseWrite() error })
	if ok && w.CloseWrite() == nil && conn.SetReadDeadline(time.Now().Add(limit)) == nil {
		_, _ = io.Copy(io.Discard, conn)
	}
}

func (c *timeoutConn) NetConn() net.Conn { return c.Conn }

type timeoutError struct{}

func (*timeoutError) Error() string   { return "i/o timeout" }
func (*timeoutError) Timeout() bool   { return true }
func (*timeoutError) Temporary() bool { return true }
