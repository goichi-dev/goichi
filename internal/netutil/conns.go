package netutil

import (
	"net"
	"sync"
)

// Conns holds the open connections of a server, so that stopping it does not
// wait for a client that connected and says nothing. The zero value is ready to
// use.
type Conns struct {
	mu     sync.Mutex
	open   map[net.Conn]struct{}
	closed bool
	wg     sync.WaitGroup
}

// Add reports whether c may be served. It may not once Close was called. Remove
// must follow when c is done.
func (s *Conns) Add(c net.Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	if s.open == nil {
		s.open = make(map[net.Conn]struct{})
	}
	s.open[c] = struct{}{}
	s.wg.Add(1)
	return true
}

// Remove forgets c. Only the first call for a connection counts.
func (s *Conns) Remove(c net.Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.open[c]; ok {
		delete(s.open, c)
		s.wg.Done()
	}
}

// Close closes every open connection and refuses new ones.
func (s *Conns) Close() {
	s.mu.Lock()
	s.closed = true
	open := make([]net.Conn, 0, len(s.open))
	for c := range s.open {
		open = append(open, c)
	}
	s.mu.Unlock()
	for _, c := range open {
		_ = c.Close()
	}
}

// Wait blocks until Remove was called for every connection. Call Close first.
func (s *Conns) Wait() { s.wg.Wait() }

// Tracked is a listener whose connections can be closed all at once.
type Tracked struct {
	net.Listener
	conns Conns
}

// Track returns ln with its connections tracked.
func Track(ln net.Listener) *Tracked { return &Tracked{Listener: ln} }

// Accept waits for the next connection.
func (t *Tracked) Accept() (net.Conn, error) {
	c, err := t.Listener.Accept()
	if err != nil {
		return nil, err
	}
	tc := &trackedConn{Conn: c, conns: &t.conns}
	if !t.conns.Add(tc) {
		_ = c.Close()
		return nil, net.ErrClosed
	}
	return tc, nil
}

// CloseConns closes every open connection and refuses new ones.
func (t *Tracked) CloseConns() { t.conns.Close() }

type trackedConn struct {
	net.Conn
	conns *Conns
}

func (c *trackedConn) Close() error {
	c.conns.Remove(c)
	return c.Conn.Close()
}
