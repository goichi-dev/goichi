package middleware

import (
	"bytes"
	"crypto/sha256"
	"sync"
	"sync/atomic"
	"time"

	"github.com/goichi-dev/goichi/core"
	"github.com/valyala/fasthttp"
)

var (
	defaultCacheMethods = []string{"GET", "HEAD"}
	cacheNoStoreTokens  = [][]byte{[]byte("no-store"), []byte("private"), []byte("no-cache")}
)

const (
	defaultCacheMaxEntries = 10000
	defaultCacheMaxBytes   = 64 << 20
)

type cacheEntry struct {
	body        []byte
	contentType string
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
	// MaxEntries caps the number of cached responses. Defaults to 10000.
	MaxEntries int
	// MaxBytes caps the total size of cached bodies. Defaults to 64 MiB.
	MaxBytes int
}

// Cache keeps successful responses in memory and serves them again until their
// TTL ends. Only the status, Content-Type and body are kept.
//
// A request carrying Authorization or a Cookie, or let in by JWT, KeyAuth or
// BasicAuth, is never served from or stored in the cache, since its response may
// belong to one user; authentication of your own says so with
// Context.SetPrivate. A response is not
// stored when it is part of a file, as a request with Range asks for, sets a cookie, carries Cache-Control no-store, private or
// no-cache, has a Content-Encoding, is streamed, or adds a Vary header; place
// Compress and CORS outside Cache so they run on every response. Once
// MaxEntries or MaxBytes is reached, new responses are not stored until
// expired ones are removed.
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
	allowed := make(map[string]bool, len(cfg.Methods))
	for _, m := range cfg.Methods {
		allowed[m] = true
	}

	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			req := &c.RequestCtx.Request.Header
			if !allowed[string(c.RequestCtx.Method())] || c.Private() ||
				len(req.Peek("Authorization")) > 0 || len(req.Peek("Cookie")) > 0 || len(req.Peek("Range")) > 0 ||
				defaultKey && !c.RequestCtx.IsGet() && !c.RequestCtx.IsHead() && len(req.MultipartFormBoundary()) > 0 {
				return next(c)
			}

			now := time.Now()
			store.maybeSweep(now)
			key := cfg.KeyFunc(c)
			res := &c.RequestCtx.Response

			if entry, ok := store.get(key, now); ok {
				res.SetStatusCode(entry.status)
				res.Header.Set("Content-Type", entry.contentType)
				res.Header.Set("X-Cache", "HIT")
				res.SetBody(entry.body)
				return nil
			}

			res.Header.Set("X-Cache", "MISS")
			varyBefore := varySize(&res.Header)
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
			store.set(key, &cacheEntry{
				body:        bytes.Clone(res.Body()),
				contentType: string(res.Header.ContentType()),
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
