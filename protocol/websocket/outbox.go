package websocket

import (
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/fasthttp/websocket"
	"github.com/goichi-dev/goichi/internal/guard"
)

const (
	outboxBytes     = 8 << 20
	messageOverhead = 64
)

var (
	errSlowClient = errors.New("websocket: the client does not read fast enough")
	errGone       = errors.New("websocket: the connection is closed")
)

type outMessage struct {
	kind int
	data []byte
}

func (m outMessage) cost() int { return len(m.data) + messageOverhead }

// outbox queues the messages to one client and lets one goroutine at a time
// write them: run, or a put that finds nothing ahead of it.
type outbox struct {
	sock    *socket
	timeout time.Duration
	wake    chan struct{}
	room    chan struct{}

	mu      sync.Mutex
	queue   []outMessage
	size    int
	writing bool
	closed  bool
}

func newOutbox(sock *socket, timeout time.Duration) *outbox {
	return &outbox{sock: sock, timeout: timeout, wake: make(chan struct{}, 1), room: make(chan struct{}, 1)}
}

func signal(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// offer queues m, or reports errSlowClient when the client is too far behind.
// A single message is always accepted by an empty queue.
func (o *outbox) offer(m outMessage) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.push(m)
}

func (o *outbox) push(m outMessage) error {
	if o.closed {
		return errGone
	}
	if o.size > 0 && o.size+m.cost() > outboxBytes {
		return errSlowClient
	}
	o.queue = append(o.queue, m)
	o.size += m.cost()
	signal(o.wake)
	return nil
}

// put sends data now when nothing is ahead of it, and otherwise queues a copy,
// waiting for room up to the write timeout.
func (o *outbox) put(kind int, data []byte) error {
	if !o.sock.use() {
		return errGone
	}
	defer o.sock.release()

	o.mu.Lock()
	if !o.closed && !o.writing && len(o.queue) == 0 {
		o.writing = true
		o.mu.Unlock()
		err := o.write(outMessage{kind, data})
		o.mu.Lock()
		o.writing = false
		queued := len(o.queue) > 0
		o.mu.Unlock()
		if err != nil {
			o.close()
			o.sock.kill()
		} else if queued {
			signal(o.wake)
		}
		return err
	}
	m := outMessage{kind, slices.Clone(data)}
	err := o.push(m)
	o.mu.Unlock()
	if !errors.Is(err, errSlowClient) {
		return err
	}

	timer := time.NewTimer(o.timeout)
	defer timer.Stop()
	for {
		select {
		case <-o.room:
			if err = o.offer(m); !errors.Is(err, errSlowClient) {
				signal(o.room)
				return err
			}
		case <-timer.C:
			return err
		}
	}
}

func (o *outbox) write(m outMessage) error {
	if !o.sock.writeWithin(o.timeout) {
		return errGone
	}
	return o.sock.WriteMessage(m.kind, m.data)
}

func (o *outbox) close() {
	o.mu.Lock()
	o.closed = true
	o.queue = nil
	o.mu.Unlock()
	signal(o.wake)
	signal(o.room)
}

func (o *outbox) run(ping time.Duration) {
	defer guard.Log("WebSocket writer")
	defer o.sock.kill()
	defer o.close()

	ticker := time.NewTicker(ping)
	defer ticker.Stop()
	var batch []outMessage
	for {
		select {
		case <-ticker.C:
			if o.sock.WriteControl(websocket.PingMessage, nil, time.Now().Add(o.timeout)) != nil {
				return
			}
			continue
		case <-o.wake:
		}

		o.mu.Lock()
		if o.closed {
			o.mu.Unlock()
			return
		}
		if o.writing {
			o.mu.Unlock()
			continue
		}
		batch, o.queue = o.queue, batch[:0]
		o.writing = true
		o.mu.Unlock()

		for i, m := range batch {
			if o.write(m) != nil {
				return
			}
			batch[i] = outMessage{}
			o.mu.Lock()
			o.size -= m.cost()
			o.mu.Unlock()
			signal(o.room)
		}

		o.mu.Lock()
		o.writing = false
		if len(o.queue) > 0 {
			signal(o.wake)
		}
		o.mu.Unlock()
	}
}
