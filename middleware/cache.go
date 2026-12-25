package middleware

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/logtext"
	"github.com/valyala/fasthttp"
)

var (
	defaultCacheMethods = []string{"GET", "HEAD"}
	cacheNoStoreTokens  = [][]byte{[]byte("no-store"), []byte("private"), []byte("no-cache")}
)

const (
	defaultCacheMaxEntries   = 10000
	defaultCacheMaxBytes     = 64 << 20
	defaultCacheStoreTimeout = 100 * time.Millisecond
	cacheStoreRest           = time.Second
	cacheValueVersion        = 1
	cacheValueHeaders        = 2 // as 1, with the kept headers before the body
)

// CacheStore keeps cached responses outside the process, so every instance
// of an app serves the same ones. Keys are hashes and values are opaque;
// the module github.com/goichi-dev/goichi/middleware/rediscache implements it
// on Redis.
type CacheStore interface {
	// Get returns the value of key, or nil without an error when it has none.
	Get(ctx context.Context, key string) ([]byte, error)
	// Set stores value under key for ttl.
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
}

type cacheEntry struct {
	body        []byte
	contentType string
	headers     string
	status      int
	expiresAt   time.Time
}

type cacheStore struct {
	mu        sync.RWMutex
	entries   map[string]*cacheEntry
	size      int
	maxCount  int
	maxBytes  int
	nextSweep atomic.Int64
	sweeping  atomic.Bool
}

func (s *cacheStore) get(key string, now time.Time) (*cacheEntry, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.entries[key]
	if !ok || now.After(e.expiresAt) {
		return nil, false
	}
	return e, true
}

func (s *cacheStore) set(key string, e *cacheEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old, ok := s.entries[key]; ok {
		s.size -= len(old.body)
		delete(s.entries, key)
	}
	if len(s.entries) >= s.maxCount || s.size+len(e.body) > s.maxBytes {
		return
	}
	s.entries[key] = e
	s.size += len(e.body)
}

func (s *cacheStore) maybeSweep(now time.Time) {
	if now.UnixNano() < s.nextSweep.Load() || !s.sweeping.CompareAndSwap(false, true) {
		return
	}
	s.nextSweep.Store(now.Add(time.Minute).UnixNano())
	go func() {
		defer s.sweeping.Store(false)
		s.mu.Lock()
		defer s.mu.Unlock()
		for k, e := range s.entries {
			if now.After(e.expiresAt) {
				s.size -= len(e.body)
				delete(s.entries, k)
			}
		}
	}()
}

// CacheConfig configures Cache.
type CacheConfig struct {
	// TTL is how long a response is served from the cache. Defaults to 30s.
	TTL time.Duration
	// KeyFunc names the cache slot of a request. Two requests with the same name
	// get the same answer, so it must hold everything the answer depends on.
	// Defaults to method, host, path and query string, and for methods other than
	// GET and HEAD the body; with it a multipart request of those methods is not
	// cached, since fasthttp keeps only the form of its body.
	KeyFunc func(c *core.Context) string
	// Methods are the request methods that may be cached. Defaults to GET and HEAD.
	Methods []string
	// MaxEntries caps the number of responses cached in memory. Defaults to
	// 10000; a Store keeps as many as it holds.
	MaxEntries int
	// MaxBytes caps the total size of cached bodies. Defaults to 64 MiB. With
	// Store it caps each body instead.
	MaxBytes int
	// Store, when set, keeps responses there instead of in memory. A Store
	// that fails or does not answer within StoreTimeout is left alone for a
	// second and requests run uncached meanwhile, so a cache that is down
	// slows nothing.
	Store CacheStore
	// StoreTimeout bounds each call to Store. Defaults to 100ms.
	StoreTimeout time.Duration
}

// Cache keeps successful responses in memory and serves them again until their
// TTL ends. Only the status, the body and its Content-Type,
// Content-Disposition, Content-Security-Policy, Content-Language and Location are
// kept.
//
// A request carrying Authorization, X-API-Key or a Cookie, or let in by JWT, KeyAuth or
// BasicAuth, is never served from or stored in the cache, since its response may
// belong to one user; authentication of your own says so with
// Context.SetPrivate. A response is not
// stored when it is part of a file, as a request with Range asks for, sets a cookie, carries Cache-Control no-store, private or
// no-cache, has a Content-Encoding, is streamed, or adds a Vary header; place
// Compress and CORS outside Cache so they run on every response. Once
// MaxEntries or MaxBytes is reached, new responses are not stored until
// expired ones are removed.
//
// With Store, everything that can write to it can choose what the app
// answers from cache: give it a database of its own and keep it out of reach
// of clients.
func Cache(cfg CacheConfig) core.Middleware {
	if cfg.TTL <= 0 {
		cfg.TTL = 30 * time.Second
	}
	if len(cfg.Methods) == 0 {
		cfg.Methods = defaultCacheMethods
	}
	if cfg.MaxEntries <= 0 {
		cfg.MaxEntries = defaultCacheMaxEntries
	}
	if cfg.MaxBytes <= 0 {
		cfg.MaxBytes = defaultCacheMaxBytes
	}
	if cfg.StoreTimeout <= 0 {
		cfg.StoreTimeout = defaultCacheStoreTimeout
	}
	defaultKey := cfg.KeyFunc == nil
	if defaultKey {
		cfg.KeyFunc = func(c *core.Context) string {
			ctx := c.RequestCtx
			key := string(ctx.Method()) + "\n" + string(ctx.Host()) + "\n" +
				string(ctx.URI().PathOriginal()) + "?" + string(ctx.QueryArgs().QueryString())
			if !ctx.IsGet() && !ctx.IsHead() {
				sum := sha256.Sum256(ctx.PostBody())
				key += "\n" + string(sum[:])
			}
			return key
		}
	}

	store := &cacheStore{
		entries:  make(map[string]*cacheEntry),
		maxCount: cfg.MaxEntries,
		maxBytes: cfg.MaxBytes,
	}
	store.nextSweep.Store(time.Now().Add(time.Minute).UnixNano())
	var remote *remoteCache
	if cfg.Store != nil {
		remote = &remoteCache{store: cfg.Store, timeout: cfg.StoreTimeout, maxBody: cfg.MaxBytes}
	}
	allowed := make(map[string]bool, len(cfg.Methods))
	for _, m := range cfg.Methods {
		allowed[m] = true
	}

	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			req := &c.RequestCtx.Request.Header
			if !allowed[string(c.RequestCtx.Method())] || c.Private() ||
				len(req.Peek("Authorization")) > 0 || len(req.Peek("X-API-Key")) > 0 || len(req.Peek("Cookie")) > 0 || len(req.Peek("Range")) > 0 ||
				defaultKey && !c.RequestCtx.IsGet() && !c.RequestCtx.IsHead() && len(req.MultipartFormBoundary()) > 0 {
				return next(c)
			}

			now := time.Now()
			key := cfg.KeyFunc(c)
			res := &c.RequestCtx.Response

			var entry *cacheEntry
			ok := false
			if remote != nil {
				key = remote.hash(key)
				entry, ok = remote.get(key, now)
			} else {
				store.maybeSweep(now)
				entry, ok = store.get(key, now)
			}
			if ok {
				res.SetStatusCode(entry.status)
				res.Header.Set("Content-Type", entry.contentType)
				putHeaders(&res.Header, entry.headers)
				res.Header.Set("X-Cache", "HIT")
				res.SetBody(entry.body)
				return nil
			}

			res.Header.Set("X-Cache", "MISS")
			varyBefore, before := varySize(&res.Header), headerValues(&res.Header, cacheHeaders)
			if err := next(c); err != nil {
				return err
			}

			status := res.StatusCode()
			if status < 200 || status >= 300 || res.IsBodyStream() || c.Private() ||
				status == core.StatusPartialContent || varySize(&res.Header) != varyBefore ||
				len(res.Header.Peek("Content-Encoding")) > 0 ||
				len(res.Header.Peek("Set-Cookie")) > 0 ||
				noStore(res.Header.Peek("Cache-Control")) {
				return nil
			}
			headers := keepHeaders(&res.Header, cacheHeaders, before)
			if remote != nil {
				remote.set(key, status, res.Header.ContentType(), headers, res.Body(), cfg.TTL, now)
				return nil
			}
			store.set(key, &cacheEntry{
				body:        bytes.Clone(res.Body()),
				contentType: string(res.Header.ContentType()),
				headers:     headers,
				status:      status,
				expiresAt:   now.Add(cfg.TTL),
			})
			return nil
		}
	}
}

func varySize(h *fasthttp.ResponseHeader) (n int) {
	for _, v := range h.PeekAll("Vary") {
		n += len(v) + 1
	}
	return n
}

func noStore(cc []byte) bool {
	if len(cc) == 0 {
		return false
	}
	cc = bytes.ToLower(cc)
	for _, t := range cacheNoStoreTokens {
		if bytes.Contains(cc, t) {
			return true
		}
	}
	return false
}

type remoteCache struct {
	store     CacheStore
	timeout   time.Duration
	maxBody   int
	restUntil atomic.Int64
}

func (r *remoteCache) hash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func (r *remoteCache) resting(now time.Time) bool {
	return now.UnixNano() < r.restUntil.Load()
}

func (r *remoteCache) failed(err error) {
	now := time.Now()
	if r.restUntil.Swap(now.Add(cacheStoreRest).UnixNano()) < now.UnixNano() {
		log.Printf("[ERROR] cache: store: %v", logtext.Value(err))
	}
}

func (r *remoteCache) get(key string, now time.Time) (*cacheEntry, bool) {
	if r.resting(now) {
		return nil, false
	}
	raw, err := askStore(context.Background(), r.timeout, func(ctx context.Context) ([]byte, error) {
		return r.store.Get(ctx, key)
	}, nil)
	if err != nil {
		r.failed(err)
		return nil, false
	}
	if raw == nil {
		return nil, false
	}
	return decodeCacheEntry(raw)
}

func (r *remoteCache) set(key string, status int, contentType []byte, headers string, body []byte, ttl time.Duration, now time.Time) {
	if len(body) > r.maxBody || r.resting(now) {
		return
	}
	value := make([]byte, 0, 1+binary.MaxVarintLen64*4+len(contentType)+len(headers)+len(body))
	version := byte(cacheValueVersion)
	if headers != "" {
		version = cacheValueHeaders
	}
	value = append(value, version)
	value = binary.AppendUvarint(value, uint64(status))
	value = binary.AppendUvarint(value, uint64(len(contentType)))
	value = append(value, contentType...)
	if headers != "" {
		value = binary.AppendUvarint(value, uint64(len(headers)))
		value = append(value, headers...)
	}
	value = append(value, body...)
	_, err := askStore(context.Background(), r.timeout, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, r.store.Set(ctx, key, value, ttl)
	}, nil)
	if err != nil {
		r.failed(err)
	}
}

func decodeCacheEntry(raw []byte) (*cacheEntry, bool) {
	if len(raw) == 0 || raw[0] != cacheValueVersion && raw[0] != cacheValueHeaders {
		return nil, false
	}
	withHeaders := raw[0] == cacheValueHeaders
	raw = raw[1:]
	status, n := binary.Uvarint(raw)
	if n <= 0 || status < 200 || status > 299 || status == core.StatusPartialContent {
		return nil, false
	}
	raw = raw[n:]
	size, n := binary.Uvarint(raw)
	if n <= 0 || size > uint64(len(raw)-n) {
		return nil, false
	}
	raw = raw[n:]
	contentType := raw[:size]
	for _, b := range contentType {
		if b < 0x20 || b == 0x7f {
			return nil, false
		}
	}
	e := &cacheEntry{status: int(status), contentType: string(contentType), body: raw[size:]}
	if withHeaders {
		size, n := binary.Uvarint(e.body)
		if n <= 0 || size > uint64(len(e.body)-n) {
			return nil, false
		}
		e.headers = string(e.body[n : n+int(size)])
		e.body = e.body[n+int(size):]
	}
	return e, true
}
