// Package redisstore keeps goichi sessions in Redis, so every instance of an
// app sees the same sessions and they survive a restart.
//
//	rdb := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
//	app.Use(session.New(session.Config{Store: redisstore.New(rdb)}))
//
// Each session is one string key, "session:<id>" by default, that Redis
// expires by itself.
package redisstore

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

const defaultPrefix = "session:"

// Store implements goichi's session.Store on a Redis client.
type Store struct {
	client redis.UniversalClient
	prefix string
}

// Option configures New.
type Option func(*Store)

// WithPrefix sets the key prefix, "session:" by default. Give each app sharing
// a Redis database its own prefix.
func WithPrefix(prefix string) Option {
	return func(s *Store) { s.prefix = prefix }
}

// New returns a Store on client: a *redis.Client, also one of
// redis.NewFailoverClient for Redis Sentinel, *redis.ClusterClient or
// *redis.Ring. It panics if client is nil. Needs Redis 7.0 or later.
func New(client redis.UniversalClient, opts ...Option) *Store {
	if client == nil {
		panic("redisstore: client is nil")
	}
	s := &Store{client: client, prefix: defaultPrefix}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Get returns the session stored under id, or nil when there is none.
func (s *Store) Get(ctx context.Context, id string) ([]byte, error) {
	b, err := s.client.Get(ctx, s.prefix+id).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	return b, err
}

// Set stores data under id for ttl.
func (s *Store) Set(ctx context.Context, id string, data []byte, ttl time.Duration) error {
	if ttl <= 0 {
		return s.Delete(ctx, id)
	}
	return s.client.Set(ctx, s.prefix+id, data, ttl).Err()
}

// Update replaces the data stored under id for ttl, with SET XX. It reports
// false when there is no such session.
func (s *Store) Update(ctx context.Context, id string, data []byte, ttl time.Duration) (bool, error) {
	if ttl <= 0 {
		return false, s.Delete(ctx, id)
	}
	err := s.client.SetArgs(ctx, s.prefix+id, data, redis.SetArgs{Mode: "XX", TTL: ttl}).Err()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	return err == nil, err
}

// Delete removes the session stored under id.
func (s *Store) Delete(ctx context.Context, id string) error {
	return s.client.Del(ctx, s.prefix+id).Err()
}
