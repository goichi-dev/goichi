// Package pubsub delivers messages to subscribers by topic: within one process,
// or, with a Broker such as pubsub/redisbroker, across every instance of an app.
//
//	hub := pubsub.New(pubsub.Config{Broker: redisbroker.New(rdb)})
//	defer hub.Close()
//
//	app.GET("/rooms/:room", websocket.Handle(func(c *websocket.Conn) error {
//		sub, err := hub.Subscribe("room:" + c.Param("room"))
//		if err != nil {
//			return err
//		}
//		defer sub.Close()
//		c.DiscardReads()
//		for {
//			select {
//			case m, ok := <-sub.C():
//				if !ok {
//					return sub.Err()
//				}
//				if err := c.Write(websocket.Text, m.Data); err != nil {
//					return err
//				}
//			case <-c.Context().Done():
//				return nil
//			}
//		}
//	}))
//
//	hub.Publish(ctx, "room:kitchen", []byte("dinner is ready"))
//
// Delivery is at most once. Publish never waits for a subscriber: one that
// falls Config.Buffer messages behind is ended with ErrSlow, so it cannot hold
// up the others and never misses a message without knowing. Messages from
// other instances are lost while the broker is disconnected.
package pubsub

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/goichi-dev/goichi/internal/guard"
	"github.com/goichi-dev/goichi/internal/logtext"
)

const (
	defaultBuffer         = 64
	defaultMaxMessageSize = 1 << 20
	defaultMaxTopicLength = 256
	minRetry              = time.Second
	maxRetry              = 30 * time.Second
)

var (
	// ErrClosed is returned once the Hub is closed, and by Err of every
	// subscription the close ended.
	ErrClosed = errors.New("pubsub: hub is closed")
	// ErrSlow is returned by Err of a subscription that fell too far behind.
	ErrSlow = errors.New("pubsub: subscriber fell too far behind")
	// ErrTopic is returned for a topic that is empty, too long or not UTF-8.
	ErrTopic = errors.New("pubsub: topic is empty, too long or not UTF-8")
	// ErrTooLarge is returned for a message over Config.MaxMessageSize.
	ErrTooLarge = errors.New("pubsub: message is too large")
)

// Message is one published message. Data is shared by every subscriber of
// the topic: read it, do not change it.
type Message struct {
	Topic string
	Data  []byte
}

// Broker carries messages between the instances of an app.
type Broker interface {
	// Publish sends a message to the other instances.
	Publish(ctx context.Context, topic string, data []byte) error
	// Run passes every message from another instance to deliver until ctx
	// ends, and returns an error when it loses its connection. The Hub calls
	// it again after a pause. deliver copies data, so a broker may reuse it.
	Run(ctx context.Context, deliver func(topic string, data []byte)) error
}

// Config configures a Hub.
type Config struct {
	// Broker carries messages to and from the other instances. Nil keeps them
	// within this process.
	Broker Broker
	// Buffer is how many messages a subscriber may fall behind before it is
	// ended with ErrSlow. Default 64.
	Buffer int
	// MaxMessageSize is the largest message in bytes, 1 MiB by default.
	// Publish refuses a larger one and a larger one from the broker is
	// dropped.
	MaxMessageSize int
	// MaxTopicLength is the longest topic in bytes, 256 by default.
	MaxTopicLength int
	// OnError receives the broker's errors, on a goroutine of its own. By
	// default they are logged.
	OnError func(err error)
}

// Hub delivers published messages to the subscriptions of their topic. Its
// zero value works within one process; New is needed for a Broker. It is safe
// for concurrent use.
type Hub struct {
	cfg    Config
	mu     sync.RWMutex
	topics map[string]map[*Subscription]struct{}
	closed bool
	cancel context.CancelFunc
	done   chan struct{}
}

// Subscription receives the messages of its topics on C until it ends.
type Subscription struct {
	hub    *Hub
	topics []string
	ch     chan Message
	behind atomic.Bool
	ended  bool
	err    error
}

// New returns a Hub. With a Broker it starts receiving from the other
// instances at once; call Close to stop.
func New(cfg Config) *Hub {
	h := &Hub{cfg: cfg, topics: map[string]map[*Subscription]struct{}{}}
	if cfg.Broker != nil {
		ctx, cancel := context.WithCancel(context.Background())
		h.cancel = cancel
		h.done = make(chan struct{})
		go h.run(ctx)
	}
	return h
}

func (h *Hub) buffer() int {
	if h.cfg.Buffer > 0 {
		return h.cfg.Buffer
	}
	return defaultBuffer
}

func (h *Hub) check(topic string, size int) error {
	limit := h.cfg.MaxTopicLength
	if limit <= 0 {
		limit = defaultMaxTopicLength
	}
	if topic == "" || len(topic) > limit || !utf8.ValidString(topic) {
		return ErrTopic
	}
	limit = h.cfg.MaxMessageSize
	if limit <= 0 {
		limit = defaultMaxMessageSize
	}
	if size > limit {
		return ErrTooLarge
	}
	return nil
}

// Publish delivers data to the subscribers of topic in this process and, with
// a Broker, sends it to the other instances. It does not wait for any
// subscriber and keeps a copy of data. A broker error is returned after the
// local subscribers already have the message.
func (h *Hub) Publish(ctx context.Context, topic string, data []byte) error {
	if err := h.check(topic, len(data)); err != nil {
		return err
	}
	data = bytes.Clone(data)
	if !h.deliver(topic, data) {
		return ErrClosed
	}
	if h.cfg.Broker == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return h.cfg.Broker.Publish(ctx, topic, data)
}

func (h *Hub) deliver(topic string, data []byte) bool {
	var slow []*Subscription
	h.mu.RLock()
	if h.closed {
		h.mu.RUnlock()
		return false
	}
	m := Message{Topic: topic, Data: data}
	for s := range h.topics[topic] {
		if s.behind.Load() {
			continue
		}
		select {
		case s.ch <- m:
		default:
			s.behind.Store(true)
			slow = append(slow, s)
		}
	}
	h.mu.RUnlock()
	for _, s := range slow {
		h.end(s, ErrSlow)
	}
	return true
}

func (h *Hub) receive(topic string, data []byte) {
	if h.check(topic, len(data)) != nil {
		return
	}
	h.deliver(topic, bytes.Clone(data))
}

// Subscribe returns a subscription to one or more topics.
func (h *Hub) Subscribe(topics ...string) (*Subscription, error) {
	if len(topics) == 0 {
		return nil, ErrTopic
	}
	seen := make(map[string]struct{}, len(topics))
	list := make([]string, 0, len(topics))
	for _, t := range topics {
		if err := h.check(t, 0); err != nil {
			return nil, err
		}
		if _, dup := seen[t]; !dup {
			seen[t] = struct{}{}
			list = append(list, t)
		}
	}
	s := &Subscription{hub: h, topics: list, ch: make(chan Message, h.buffer())}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, ErrClosed
	}
	if h.topics == nil {
		h.topics = map[string]map[*Subscription]struct{}{}
	}
	for _, t := range list {
		subs := h.topics[t]
		if subs == nil {
			subs = map[*Subscription]struct{}{}
			h.topics[t] = subs
		}
		subs[s] = struct{}{}
	}
	return s, nil
}

// Subscribers returns how many subscriptions in this process have topic.
func (h *Hub) Subscribers(topic string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.topics[topic])
}

func (h *Hub) end(s *Subscription, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.endLocked(s, err)
}

func (h *Hub) endLocked(s *Subscription, err error) {
	if s.ended {
		return
	}
	s.ended = true
	s.err = err
	for _, t := range s.topics {
		delete(h.topics[t], s)
		if len(h.topics[t]) == 0 {
			delete(h.topics, t)
		}
	}
	close(s.ch)
}

// Close ends every subscription with ErrClosed and stops the broker. Publish
// and Subscribe return ErrClosed afterwards.
func (h *Hub) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	for _, subs := range h.topics {
		for s := range subs {
			h.endLocked(s, ErrClosed)
		}
	}
	h.mu.Unlock()
	if h.cancel != nil {
		h.cancel()
		<-h.done
	}
	return nil
}

func (h *Hub) run(ctx context.Context) {
	defer close(h.done)
	wait := minRetry
	for {
		start := time.Now()
		err := h.runBroker(ctx)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			err = errors.New("pubsub: broker stopped")
		}
		h.report(err)
		if time.Since(start) > maxRetry {
			wait = minRetry
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		wait = min(wait*2, maxRetry)
	}
}

func (h *Hub) runBroker(ctx context.Context) (err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[PANIC] pubsub broker: %v\n%s", logtext.Value(r), debug.Stack())
			err = fmt.Errorf("pubsub: broker panicked: %v", r)
		}
	}()
	return h.cfg.Broker.Run(ctx, h.receive)
}

func (h *Hub) report(err error) {
	if h.cfg.OnError == nil {
		log.Printf("[ERROR] pubsub: %v", logtext.Value(err))
		return
	}
	go func() {
		defer guard.Log("pubsub OnError")
		h.cfg.OnError(err)
	}()
}

// C returns the channel the messages arrive on. It is closed when the
// subscription ends; Err then says why.
func (s *Subscription) C() <-chan Message { return s.ch }

// Topics returns the topics of the subscription.
func (s *Subscription) Topics() []string { return append([]string(nil), s.topics...) }

// Close ends the subscription. Messages already on C stay readable.
func (s *Subscription) Close() { s.hub.end(s, nil) }

// Err returns ErrSlow or ErrClosed once the subscription was ended for that
// reason, and nil while it is open or after Close.
func (s *Subscription) Err() error {
	s.hub.mu.RLock()
	defer s.hub.mu.RUnlock()
	return s.err
}
