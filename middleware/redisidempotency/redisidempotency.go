// Package redisidempotency keeps the keys and answers of goichi's Idempotency
// middleware in Redis, so a retry that reaches another instance of the app
// gets the first answer too.
//
//	rdb := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
//	app.POST("/payments", pay, middleware.Idempotency(middleware.IdempotencyConfig{
//		Store: redisidempotency.New(rdb),
//	}))
//
// Each key is one Redis string, "idempotency:<hash>" by default, that Redis
// expires by itself: after LockTimeout while the request runs, after TTL once
// it has an answer.
//
// Redis copies a write to its replicas after it has answered. When a replica becomes
// the master in between, the key is lost and a retry runs again; min-replicas-to-write
// in redis.conf makes that rarer.
package redisidempotency

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

const defaultPrefix = "idempotency:"

var (
	// A client sends a command again when the answer was lost, so the key can be this
	// token's already.
	reserve = redis.NewScript(`
local v = redis.call('GET', KEYS[1])
if v and v ~= 'L' .. ARGV[1] then return v end
redis.call('SET', KEYS[1], 'L' .. ARGV[1], 'PX', ARGV[2])
return false
`)
	save = redis.NewScript(`
if redis.call('GET', KEYS[1]) == 'L' .. ARGV[1] then
	redis.call('SET', KEYS[1], 'A' .. ARGV[2], 'PX', ARGV[3])
end
return 0
`)
	release = redis.NewScript(`
if redis.call('GET', KEYS[1]) == 'L' .. ARGV[1] then
	redis.call('DEL', KEYS[1])
end
return 0
`)
	errValue = errors.New("redisidempotency: unexpected value in Redis")
)

// Store implements goichi's middleware.IdempotencyStore on a Redis client.
type Store struct {
	client redis.UniversalClient
	prefix string
}

// Option configures New.
type Option func(*Store)

// WithPrefix sets the key prefix, "idempotency:" by default. Give each app
// sharing a Redis database its own prefix.
func WithPrefix(prefix string) Option {
	return func(s *Store) { s.prefix = prefix }
}

// New returns a Store on client: a *redis.Client, also one of
// redis.NewFailoverClient for Redis Sentinel, *redis.ClusterClient or
// *redis.Ring. It panics if client is nil. Needs Redis 7.0 or later.
func New(client redis.UniversalClient, opts ...Option) *Store {
	if client == nil {
		panic("redisidempotency: client is nil")
	}
	s := &Store{client: client, prefix: defaultPrefix}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Reserve holds key for token, or returns its answer or that it is busy.
func (s *Store) Reserve(ctx context.Context, key, token string, lock time.Duration) ([]byte, bool, error) {
	v, err := reserve.Run(ctx, s.client, []string{s.prefix + key}, token, max(lock.Milliseconds(), 1)).Text()
	switch {
	case errors.Is(err, redis.Nil):
		return nil, false, nil
	case err != nil:
		return nil, false, err
	case len(v) > 0 && v[0] == 'L':
		return nil, true, nil
	case len(v) > 0 && v[0] == 'A':
		return []byte(v[1:]), false, nil
	}
	return nil, false, errValue
}

// Save keeps answer for key until ttl passes, if token still holds key.
func (s *Store) Save(ctx context.Context, key, token string, answer []byte, ttl time.Duration) error {
	return save.Run(ctx, s.client, []string{s.prefix + key}, token, answer, max(ttl.Milliseconds(), 1)).Err()
}

// Release frees key, if token still holds it.
func (s *Store) Release(ctx context.Context, key, token string) error {
	return release.Run(ctx, s.client, []string{s.prefix + key}, token).Err()
}
