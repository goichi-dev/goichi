package websocket

import (
	"sync"
	"time"

	"github.com/fasthttp/websocket"
)

// socket guards a connection that fasthttp takes back when its handler returns:
// Close does nothing until then, and afterwards the same object may carry
// another client.
type socket struct {
	*websocket.Conn
	mu    sync.Mutex
	dead  bool
	ended bool
	users sync.WaitGroup
}

// use reports whether the connection may still be touched. Each true needs one
// release.
func (s *socket) use() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended {
		return false
	}
	s.users.Add(1)
	return true
}

func (s *socket) release() { s.users.Done() }

// kill fails the read and the write in progress and every later read.
func (s *socket) kill() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ended {
		s.dead = true
		_ = s.NetConn().SetDeadline(time.Unix(1, 0))
	}
}

func (s *socket) writeWithin(d time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dead {
		return false
	}
	_ = s.SetWriteDeadline(time.Now().Add(d))
	return true
}

func (s *socket) readWithin(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.dead {
		_ = s.SetReadDeadline(time.Now().Add(d))
	}
}

// end kills the connection and waits until nobody uses it.
func (s *socket) end() {
	s.kill()
	s.mu.Lock()
	s.ended = true
	s.mu.Unlock()
	s.users.Wait()
}
