// Package rediscache keeps the responses of goichi's Cache middleware in
// Redis, so every instance of an app serves the same ones.
//
//	rdb := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
//	app.GET("/prices", prices, middleware.Cache(middleware.CacheConfig{
//		TTL:   time.Minute,
//		Store: rediscache.New(rdb),
//	}))
//
// Each response is one Redis string, "cache:<hash>" by default, that Redis
// expires by itself after the TTL. When Redis is down the app runs uncached.
package rediscache

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

const defaultPrefix = "cache:"

// Store implements goichi's middleware.CacheStore on a Redis client.
type Store struct {
	client redis.UniversalClient
	prefix string
}

// Option configures New.
type Option func(*Store)

// WithPrefix sets the key prefix, "cache:" by default. Give each app sharing
// a Redis database its own prefix.
func WithPrefix(prefix string) Option {
	return func(s *Store) { s.prefix = prefix }
}

// New returns a Store on client: a *redis.Client, also one of
// redis.NewFailoverClient for Redis Sentinel, *redis.ClusterClient or
// *redis.Ring. Needs Redis 7.0 or later.
func New(client redis.UniversalClient, opts ...Option) *Store {
	s := &Store{client: client, prefix: defaultPrefix}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Get returns the response stored under key, or nil when there is none.
func (s *Store) Get(ctx context.Context, key string) ([]byte, error) {
	v, err := s.client.Get(ctx, s.prefix+key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	return v, err
}

// Set stores value under key for ttl.
func (s *Store) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return s.client.Set(ctx, s.prefix+key, value, max(ttl, time.Millisecond)).Err()
}
