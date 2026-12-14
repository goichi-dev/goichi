// Package redisbroker carries goichi's pubsub messages between the instances
// of an app through Redis pub/sub.
//
//	rdb := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
//	hub := pubsub.New(pubsub.Config{Broker: redisbroker.New(rdb)})
//	defer hub.Close()
//
// A topic is the Redis channel "pubsub:<topic>" by default. Each message goes
// out as Header, a 16-byte id of the sending Broker, then the data, so an
// instance can skip its own messages: its subscribers already have them. A
// message without Header, sent by another program, is delivered as it is.
package redisbroker

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"

	"github.com/redis/go-redis/v9"
)

const (
	defaultPrefix = "pubsub:"
	// Header starts every message a Broker publishes.
	Header = "\x00goichi\x01"
	idSize = 16
)

// Broker implements goichi's pubsub.Broker on a Redis client.
type Broker struct {
	client redis.UniversalClient
	prefix string
	id     string
}

// Option configures New.
type Option func(*Broker)

// WithPrefix sets the channel prefix, "pubsub:" by default. Give each app
// sharing a Redis server its own prefix.
func WithPrefix(prefix string) Option {
	return func(b *Broker) { b.prefix = prefix }
}

// New returns a Broker on client: a *redis.Client or *redis.ClusterClient.
// It panics if client is nil or a *redis.Ring, which sends each PUBLISH to a
// random shard while a subscription listens on one, so most messages would
// never arrive.
func New(client redis.UniversalClient, opts ...Option) *Broker {
	if client == nil {
		panic("redisbroker: client is nil")
	}
	if _, ring := client.(*redis.Ring); ring {
		panic("redisbroker: a *redis.Ring cannot carry pub/sub; use a *redis.Client or *redis.ClusterClient")
	}
	id := make([]byte, idSize)
	_, _ = rand.Read(id)
	b := &Broker{client: client, prefix: defaultPrefix, id: string(id)}
	for _, o := range opts {
		o(b)
	}
	return b
}

// Publish sends data on the channel of topic.
func (b *Broker) Publish(ctx context.Context, topic string, data []byte) error {
	msg := make([]byte, 0, len(Header)+idSize+len(data))
	msg = append(msg, Header...)
	msg = append(msg, b.id...)
	msg = append(msg, data...)
	return b.client.Publish(ctx, b.prefix+topic, msg).Err()
}

// Run subscribes to every channel under the prefix and passes the messages of
// other instances to deliver until ctx ends.
func (b *Broker) Run(ctx context.Context, deliver func(topic string, data []byte)) error {
	ps := b.client.PSubscribe(ctx, glob(b.prefix)+"*")
	defer ps.Close()
	if _, err := ps.Receive(ctx); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	ch := ps.Channel()
	for {
		select {
		case <-ctx.Done():
			return nil
		case m, ok := <-ch:
			if !ok {
				return errors.New("redisbroker: subscription closed")
			}
			topic, ok := strings.CutPrefix(m.Channel, b.prefix)
			if !ok {
				continue
			}
			data, own := b.open(m.Payload)
			if own {
				continue
			}
			deliver(topic, data)
		}
	}
}

func (b *Broker) open(payload string) (data []byte, own bool) {
	rest, ok := strings.CutPrefix(payload, Header)
	if !ok || len(rest) < idSize {
		return []byte(payload), false
	}
	if rest[:idSize] == b.id {
		return nil, true
	}
	return []byte(rest[idSize:]), false
}

func glob(s string) string {
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '*', '?', '[', ']', '\\':
			sb.WriteByte('\\')
		}
		sb.WriteByte(s[i])
	}
	return sb.String()
}
