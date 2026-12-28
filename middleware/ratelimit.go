package middleware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/maphash"
	"log"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/logtext"
)

const (
	limitShards     = 64
	limitEvictProbe = 16
	limitMaxKeys    = 262_144
	limitMaxTime    = math.MaxInt64 / 4
	storeRetry      = time.Second
)

// RateLimitStore counts requests for RateLimiter in a place several instances
// share. Implementations must be safe for concurrent use.
type RateLimitStore interface {
	// Add counts one request for key and returns how many the current window
	// holds, this one included, and how long the window still lasts. The first
	// request of a key starts a window of the given length, and later ones do
	// not extend it.
	Add(ctx context.Context, key string, window time.Duration) (count int64, left time.Duration, err error)
}

// RateLimitConfig configures RateLimiter.
type RateLimitConfig struct {
	// Limit is how many requests one client may send per Window. Zero or less
	// rejects every request.
	Limit int
	// Window defaults to one minute.
	Window time.Duration
	// Burst refills the budget evenly instead of all at once when a window
	// ends: Limit requests per Window on average, one more every Window/Limit,
	// and at most Burst of them at once. It cannot be used with a Store, which
	// counts windows. Zero or less counts windows here too.
	Burst int
	// MaxKeys is about how many clients are remembered at a time, 262,144 by
	// default. Past it, a client with few requests is forgotten for a new one
	// and starts again with a full budget.
	MaxKeys int
	// Key says who sent the request, such as the user a token names. Requests
	// with the same key share a budget. An empty key falls back to the client's
	// address, so a request nobody can be named for is limited all the same.
	//
	// With a key the client chooses freely, such as the user name of a login
	// form, anyone can use up the budget of someone else: combine it with the
	// address, and limit the address on its own as well.
	//
	// Keys are hashed, so a token used as a key is not written to the Store.
	Key func(c *core.Context) string
	// Name tells this limit from the others in the Store. It is required with a
	// Store; limits with the same name share their counters.
	Name string
	// Store counts for all instances of the app together, as
	// middleware/redislimit does in Redis. Without one each instance counts for
	// itself. While the Store fails or takes longer than StoreTimeout, each
	// instance counts for itself too, and the failure is logged: the limit then
	// holds per instance instead of for the app.
	Store RateLimitStore
	// StoreTimeout defaults to 250 milliseconds.
	StoreTimeout time.Duration
	// Headers sends RateLimit-Limit, RateLimit-Remaining and RateLimit-Reset
	// with every answer. Retry-After is always sent with a 429.
	Headers bool
	// LimitReached answers a request over the limit. The status is already 429.
	// Defaults to a JSON error.
	LimitReached core.Handler
}

// RateLimit allows each client at most limit requests per window and answers
// the rest with 429 and a Retry-After header. Clients are told apart by
// Context.ClientIP; IPv6 clients are counted per /64, since one host usually
// holds a whole /64. Every call keeps its own counters, so a stricter
// limit on one route does not share a budget with a looser one elsewhere.
//
// Behind a reverse proxy, list it in ServerConfig.TrustedProxies; otherwise
// every request comes from the proxy's address and all clients share one
// budget. A window of zero or less means one minute; a limit
// of zero or less rejects every request.
func RateLimit(limit int, window time.Duration) core.Middleware {
	return RateLimiter(RateLimitConfig{Limit: limit, Window: window})
}

// RateLimiter is RateLimit with more to choose: who shares a budget, where the
// requests are counted and what the answer looks like.
//
// Windows are fixed: a client that uses up the end of one and the start of the
// next can send twice Limit in a short time. Burst does without windows. A Store
// without a Name panics, and so does a Store with a Burst.
func RateLimiter(cfg RateLimitConfig) core.Middleware {
	if cfg.Window <= 0 {
		cfg.Window = time.Minute
	}
	if cfg.StoreTimeout <= 0 {
		cfg.StoreTimeout = 250 * time.Millisecond
	}
	if cfg.Store != nil && cfg.Name == "" {
		panic("middleware: RateLimiter needs a Name with a Store")
	}
	if cfg.Store != nil && cfg.Burst > 0 {
		panic("middleware: RateLimiter counts windows in a Store, so it takes no Burst with one")
	}
	if cfg.LimitReached == nil {
		cfg.LimitReached = func(c *core.Context) error {
			return c.JSON(map[string]string{"error": "too many requests, slow down"})
		}
	}
	local := newLocalCounter(cfg)
	var shared *sharedCounter
	if cfg.Store != nil {
		shared = &sharedCounter{cfg: cfg, local: local}
	}
	limit := strconv.Itoa(max(cfg.Limit, 0))

	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			key := keyOf(c, cfg.Key)
			var over bool
			var remaining int64
			var left time.Duration
			if cfg.Burst > 0 {
				over, remaining, left = local.take(key)
			} else {
				var count int64
				if shared != nil {
					count, left = shared.add(c.Context(), key)
				} else {
					count, left = local.add(key)
				}
				over, remaining = count > int64(cfg.Limit), int64(cfg.Limit)-count
			}
			if over || cfg.Headers {
				secs := strconv.FormatInt(max(int64((left+time.Second-1)/time.Second), 1), 10)
				h := &c.RequestCtx.Response.Header
				if cfg.Headers {
					h.Set("RateLimit-Limit", limit)
					h.Set("RateLimit-Remaining", strconv.FormatInt(max(remaining, 0), 10))
					h.Set("RateLimit-Reset", secs)
				}
				if over {
					h.Set("Retry-After", secs)
					return cfg.LimitReached(c.Status(core.StatusTooManyRequests))
				}
			}
			return next(c)
		}
	}
}

// limitKey is a client address or the hash of a key the app named. The kind
// keeps a key that looks like an address apart from the address.
type limitKey struct {
	kind byte
	id   [16]byte
}

func keyOf(c *core.Context, named func(*core.Context) string) (k limitKey) {
	if named != nil {
		if name := named(c); name != "" {
			sum := sha256.Sum256([]byte(name))
			return limitKey{kind: 'k', id: [16]byte(sum[:16])}
		}
	}
	ip := c.ClientIP()
	k.kind = 'i'
	b := ip.As16()
	if ip.Is6() && !ip.Is4In6() {
		clear(b[8:])
	}
	k.id = b
	return k
}

// limitCount is how much a key has used and when it can be forgotten. With a
// Burst both are the time at which its budget is full again.
type limitCount struct {
	n   int64
	end int64
}

// localCounter counts in memory. It holds a bounded number of keys: past it, a
// key with few requests makes room for a new one.
type localCounter struct {
	window int64
	// every is the time one request takes to come back, and burst the time that
	// all of them take. Zero without a Burst or a Limit.
	every  int64
	burst  int64
	keys   int
	start  time.Time
	seed   maphash.Seed
	shards [limitShards]limitShard
}

type limitShard struct {
	mu    sync.Mutex
	keys  map[limitKey]limitCount
	sweep int64
	_     [40]byte
}

func newLocalCounter(cfg RateLimitConfig) *localCounter {
	if cfg.MaxKeys <= 0 {
		cfg.MaxKeys = limitMaxKeys
	}
	l := &localCounter{
		window: min(int64(cfg.Window), limitMaxTime),
		keys:   (cfg.MaxKeys-1)/limitShards + 1,
		start:  time.Now(),
		seed:   maphash.MakeSeed(),
	}
	if cfg.Burst > 0 && cfg.Limit > 0 {
		l.every = (l.window-1)/int64(cfg.Limit) + 1
		l.burst = l.every * min(int64(cfg.Burst), limitMaxTime/l.every)
	}
	return l
}

func (l *localCounter) shard(key limitKey) *limitShard {
	return &l.shards[maphash.Comparable(l.seed, key)%limitShards]
}

func (l *localCounter) add(key limitKey) (int64, time.Duration) {
	now := int64(time.Since(l.start))
	s := l.shard(key)

	s.mu.Lock()
	defer s.mu.Unlock()
	v, known := s.keys[key]
	if !known {
		s.makeRoom(now, l.window, l.keys)
	}
	if now >= v.end {
		v = limitCount{end: now + l.window}
	}
	v.n++
	s.keys[key] = v
	return v.n, time.Duration(v.end - now)
}

// take asks for one request of a budget that refills evenly. left is how long
// until the next request is allowed when this one is not, and else until the
// budget is full again.
func (l *localCounter) take(key limitKey) (over bool, remaining int64, left time.Duration) {
	if l.every == 0 {
		return true, 0, time.Duration(l.window)
	}
	now := int64(time.Since(l.start))
	s := l.shard(key)

	s.mu.Lock()
	defer s.mu.Unlock()
	v, known := s.keys[key]
	full := max(v.end, now) + l.every
	if wait := full - l.burst - now; wait > 0 {
		return true, 0, time.Duration(wait)
	}
	if !known {
		s.makeRoom(now, l.window, l.keys)
	}
	s.keys[key] = limitCount{n: full, end: full}
	return false, (l.burst - (full - now)) / l.every, time.Duration(full - now)
}

func (s *limitShard) makeRoom(now, window int64, most int) {
	if s.keys == nil {
		s.keys = make(map[limitKey]limitCount)
		s.sweep = now + window
		return
	}
	if now >= s.sweep {
		s.sweep = now + window
		for k, v := range s.keys {
			if now >= v.end {
				delete(s.keys, k)
			}
		}
	}
	if len(s.keys) < most {
		return
	}
	var least limitKey
	fewest, seen := int64(-1), 0
	for k, v := range s.keys {
		if fewest < 0 || v.n < fewest {
			least, fewest = k, v.n
		}
		if seen++; seen == limitEvictProbe {
			break
		}
	}
	delete(s.keys, least)
}

// sharedCounter counts in a Store and falls back to the memory of this instance
// while the Store is down, asking it again once per storeRetry.
type sharedCounter struct {
	cfg   RateLimitConfig
	local *localCounter
	retry atomic.Int64
}

type storeAnswer struct {
	count int64
	left  time.Duration
	err   error
}

var errStoreTimeout = errors.New("no answer in time")

func (s *sharedCounter) add(ctx context.Context, key limitKey) (int64, time.Duration) {
	if at := s.retry.Load(); at != 0 {
		now := time.Now().UnixNano()
		if now < at || !s.retry.CompareAndSwap(at, now+int64(storeRetry)) {
			return s.local.add(key)
		}
	}

	a := s.ask(ctx, s.cfg.Name+":"+string(key.kind)+hex.EncodeToString(key.id[:]))
	if a.err == nil && a.count > 0 {
		s.retry.Store(0)
		return a.count, min(max(a.left, 0), s.cfg.Window)
	}
	if a.err == nil {
		a.err = fmt.Errorf("the store counted %d", a.count)
	}
	if s.retry.Swap(time.Now().Add(storeRetry).UnixNano()) == 0 {
		log.Printf("[ERROR] rate limit %q: the store failed, this instance counts alone: %v", s.cfg.Name, logtext.Value(a.err))
	}
	return s.local.add(key)
}

// ask does not trust the store to keep to the context.
func (s *sharedCounter) ask(ctx context.Context, key string) storeAnswer {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.cfg.StoreTimeout)
	done := make(chan storeAnswer, 1)
	go func() {
		defer cancel()
		defer func() {
			if r := recover(); r != nil {
				done <- storeAnswer{err: fmt.Errorf("panic: %v", r)}
			}
		}()
		n, left, err := s.cfg.Store.Add(ctx, key, s.cfg.Window)
		done <- storeAnswer{n, left, err}
	}()
	select {
	case a := <-done:
		return a
	case <-ctx.Done():
		select {
		case a := <-done:
			return a
		default:
			return storeAnswer{err: errStoreTimeout}
		}
	}
}
