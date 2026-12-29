// Package redislimit counts requests in Redis for goichi's rate limiter, so all
// instances of an app enforce one limit together.
//
//	rdb := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
//	app.Use(middleware.RateLimiter(middleware.RateLimitConfig{
//		Limit: 100, Window: time.Minute,
//		Name: "api", Store: redislimit.New(rdb),
//	}))
//
// Each client is one counter, "ratelimit:<name>:<client>" by default, that
// Redis expires by itself.
package redislimit

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

const defaultPrefix = "ratelimit:"

// The counter and its expiry are set in one step: a counter left without an
// expiry would lock its client out for good.
var add = redis.NewScript(`
local n = redis.call('INCR', KEYS[1])
local left = redis.call('PTTL', KEYS[1])
if left < 0 then
	redis.call('PEXPIRE', KEYS[1], ARGV[1])
	left = tonumber(ARGV[1])
end
return {n, left}
`)

// Store implements goichi's middleware.RateLimitStore on a Redis client.
type Store struct {
	client redis.UniversalClient
	prefix string
}

// Option configures New.
type Option func(*Store)

// WithPrefix sets the key prefix, "ratelimit:" by default. Give each app sharing
// a Redis database its own prefix.
func WithPrefix(prefix string) Option {
	return func(s *Store) { s.prefix = prefix }
}

// New returns a Store on client: a *redis.Client, also one of
// redis.NewFailoverClient for Redis Sentinel, *redis.ClusterClient or
// *redis.Ring. It panics if client is nil. Needs Redis 7.0 or later.
func New(client redis.UniversalClient, opts ...Option) *Store {
	if client == nil {
		panic("redislimit: client is nil")
	}
	s := &Store{client: client, prefix: defaultPrefix}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Add counts one request for key and returns the count of the current window and
// how long the window still lasts.
func (s *Store) Add(ctx context.Context, key string, window time.Duration) (int64, time.Duration, error) {
	ms := max(int64((window+time.Millisecond-1)/time.Millisecond), 1)
	out, err := add.Run(ctx, s.client, []string{s.prefix + key}, ms).Int64Slice()
	if err != nil {
		return 0, 0, err
	}
	if len(out) != 2 {
		return 0, 0, errors.New("redislimit: unexpected answer from Redis")
	}
	return out[0], time.Duration(out[1]) * time.Millisecond, nil
}
