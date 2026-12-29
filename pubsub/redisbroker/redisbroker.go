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
//
// Run returns an error when the connection drops or Redis stops answering
// its pings, so the Hub reports it to Config.OnError and subscribes again.
//
// With redis.NewFailoverClient, for Redis Sentinel, it also returns when another
// server became the master: the old one can stay up and keep the subscription for a
// while, without the messages. The Redis user of the client needs INFO for that. The
// README of goichi has the timeouts such a client needs.
package redisbroker

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	defaultPrefix = "pubsub:"
	// Header starts every message a Broker publishes.
	Header = "\x00goichi\x01"
	idSize = 16
	// pingEvery is how long Run waits for a message before it pings Redis; a
	// ping without an answer within another pingEvery ends Run.
	pingEvery = 5 * time.Second
	// followEvery is how often Run asks a failover client which server is the master.
	followEvery = 2 * time.Second
	// A Hub waits longer after every error that comes within 30 s, so a Run that lost its
	// server looks for the new master for as long as that by itself.
	findFor   = 31 * time.Second
	findEvery = 250 * time.Millisecond
	// failoverAddr is what redis.NewFailoverClient has for an address.
	failoverAddr = "FailoverClient"
)

var (
	errNoPong = errors.New("redisbroker: Redis did not answer a ping")
	errMoved  = errors.New("redisbroker: another server is the Redis master now")
)

// Broker implements goichi's pubsub.Broker on a Redis client.
type Broker struct {
	client redis.UniversalClient
	prefix string
	id     string
	ran    atomic.Bool
}

// Option configures New.
type Option func(*Broker)

// WithPrefix sets the channel prefix, "pubsub:" by default. Give each app
// sharing a Redis server its own prefix.
func WithPrefix(prefix string) Option {
	return func(b *Broker) { b.prefix = prefix }
}

// New returns a Broker on client: a *redis.Client, also one of
// redis.NewFailoverClient for Redis Sentinel, or *redis.ClusterClient. Needs Redis
// 7.0 or later.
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
// other instances to deliver until ctx ends. It returns an error when the
// connection drops or Redis stops answering.
func (b *Broker) Run(ctx context.Context, deliver func(topic string, data []byte)) error {
	failover := b.failover()
	var master string
	if failover != nil {
		var err error
		if master, err = b.find(ctx, failover); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
	}
	ps := b.client.PSubscribe(ctx, glob(b.prefix)+"*")
	defer ps.Close()
	var moved atomic.Bool
	if failover != nil {
		stopFollowing := make(chan struct{})
		defer close(stopFollowing)
		go follow(ctx, failover, master, stopFollowing, func() {
			moved.Store(true)
			_ = ps.Close()
		})
	}
	stop := context.AfterFunc(ctx, func() { _ = ps.Close() })
	defer stop()
	pinged := false
	for {
		msg, err := ps.ReceiveTimeout(ctx, pingEvery)
		if ctx.Err() != nil {
			return nil
		}
		if moved.Load() {
			return errMoved
		}
		if err != nil {
			var ne net.Error
			if !errors.As(err, &ne) || !ne.Timeout() {
				return err
			}
			if pinged {
				return errNoPong
			}
			if err := ps.Ping(ctx); err != nil {
				return err
			}
			pinged = true
			continue
		}
		pinged = false
		b.ran.Store(true)
		m, ok := msg.(*redis.Message)
		if !ok {
			continue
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

// failover is the client when it finds its server through Sentinel, else nil.
func (b *Broker) failover() *redis.Client {
	if c, ok := b.client.(*redis.Client); ok && c.Options().Addr == failoverAddr {
		return c
	}
	return nil
}

// find is masterOf, but once the broker has run it waits for a server that answers.
func (b *Broker) find(ctx context.Context, c *redis.Client) (string, error) {
	for start := time.Now(); ; {
		master, err := masterOf(ctx, c)
		if err == nil || !b.ran.Load() || time.Since(start) >= findFor {
			return master, err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(findEvery):
		}
	}
}

// masterOf is the run id of the master that c talks to, or "" for a replica, for a
// server that still loads and when the user of c may not run INFO.
func masterOf(ctx context.Context, c *redis.Client) (string, error) {
	info, err := c.InfoMap(ctx, "server", "replication").Result()
	var refused redis.Error
	if errors.As(err, &refused) {
		return "", nil
	}
	if err != nil || info["Replication"]["role"] != "master" {
		return "", err
	}
	return info["Server"]["run_id"], nil
}

func follow(ctx context.Context, c *redis.Client, master string, stop <-chan struct{}, moved func()) {
	t := time.NewTicker(followEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case <-t.C:
		}
		if now, err := masterOf(ctx, c); err == nil && now != "" && now != master {
			moved()
			return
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
