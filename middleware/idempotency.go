package middleware

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"mime/multipart"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/logtext"
)

var (
	defaultIdempotencyMethods = []string{"POST", "PATCH"}
	errIdempotencyFull        = errors.New("idempotency: memory store full")
	errIdempotencyAnswer      = errors.New("idempotency: stored answer is malformed")
)

const (
	idempotencyHeader          = "Idempotency-Key"
	maxIdempotencyKey          = 255
	defaultIdempotencyTTL      = 24 * time.Hour
	defaultIdempotencyLock     = time.Minute
	defaultIdempotencyTimeout  = time.Second
	defaultIdempotencyBody     = 1 << 20
	defaultIdempotencyEntries  = 10000
	defaultIdempotencyMaxBytes = 64 << 20
)

// IdempotencyStore keeps the keys and answers of Idempotency. A key is a
// SHA-256 hash in hex, a token a random value of the request holding the key,
// and an answer an opaque value the store keeps as it is.
type IdempotencyStore interface {
	// Reserve holds key for token until lock passes and returns nothing. When
	// key already has an answer it returns that answer, and when another
	// request holds it, busy.
	Reserve(ctx context.Context, key, token string, lock time.Duration) (answer []byte, busy bool, err error)
	// Save keeps answer for key until ttl passes, if token still holds key.
	Save(ctx context.Context, key, token string, answer []byte, ttl time.Duration) error
	// Release frees key, if token still holds it.
	Release(ctx context.Context, key, token string) error
}

type idempotentAnswer struct {
	fingerprint [32]byte
	status      int
	contentType string
	location    string
	headers     string
	body        []byte
}

func (a *idempotentAnswer) encode() []byte {
	b := make([]byte, 0, 1+32+4*binary.MaxVarintLen64+len(a.contentType)+len(a.location)+len(a.headers)+len(a.body))
	version := byte(1)
	if a.headers != "" {
		version = 2 // as 1, with the kept headers before the body
	}
	b = append(b, version)
	b = append(b, a.fingerprint[:]...)
	b = binary.AppendUvarint(b, uint64(a.status))
	b = binary.AppendUvarint(b, uint64(len(a.contentType)))
	b = append(b, a.contentType...)
	b = binary.AppendUvarint(b, uint64(len(a.location)))
	b = append(b, a.location...)
	if a.headers != "" {
		b = binary.AppendUvarint(b, uint64(len(a.headers)))
		b = append(b, a.headers...)
	}
	return append(b, a.body...)
}

func decodeIdempotentAnswer(b []byte) (*idempotentAnswer, error) {
	if len(b) < 33 || b[0] != 1 && b[0] != 2 {
		return nil, errIdempotencyAnswer
	}
	a := &idempotentAnswer{fingerprint: [32]byte(b[1:33])}
	fields := []*string{&a.contentType, &a.location}
	if b[0] == 2 {
		fields = append(fields, &a.headers)
	}
	b = b[33:]
	status, n := binary.Uvarint(b)
	if n <= 0 || status < 200 || status > 499 {
		return nil, errIdempotencyAnswer
	}
	a.status = int(status)
	b = b[n:]
	for _, s := range fields {
		size, n := binary.Uvarint(b)
		if n <= 0 || size > uint64(len(b)-n) {
			return nil, errIdempotencyAnswer
		}
		*s = string(b[n : n+int(size)])
		b = b[n+int(size):]
	}
	a.body = b
	return a, nil
}

// IdempotencyConfig configures Idempotency.
type IdempotencyConfig struct {
	// Methods the middleware applies to. Defaults to POST and PATCH.
	Methods []string
	// Required answers 400 to a request without an Idempotency-Key.
	Required bool
	// Scope says whose key it is; the same key from two scopes names two
	// requests. Defaults to the subject and issuer of a token JWT checked, else
	// what the request sent of the token where the app's JWT auth reads it, the
	// Authorization header and the X-API-Key header, else the client's address.
	// With sessions, or KeyAuth on another Header, return the user.
	Scope func(c *core.Context) string
	// TTL is how long an answer is kept. Defaults to 24 hours.
	TTL time.Duration
	// LockTimeout is how long a request holds its key before a retry may run
	// again. Make it longer than the slowest handler. Defaults to one minute.
	LockTimeout time.Duration
	// MaxBodySize is the largest answer kept, 1 MiB by default. A larger one,
	// like a streamed one, is not kept and a retry runs again.
	MaxBodySize int
	// Store keeps keys for all instances, as middleware/redisidempotency does
	// in Redis. Defaults to memory, bounded by MaxEntries and MaxBytes.
	Store IdempotencyStore
	// StoreTimeout bounds each call to the Store. Defaults to one second.
	StoreTimeout time.Duration
	// MaxEntries and MaxBytes bound the memory store: 10000 keys and 64 MiB
	// of answers by default. When it is full the oldest answers make room;
	// while every key belongs to a request in flight, new keys get 503.
	MaxEntries int
	MaxBytes   int
}

// Idempotency runs a request carrying an Idempotency-Key header once and
// answers a retry with the same key with the first answer, marked by an
// Idempotent-Replayed header. Only the status, the body, Location and
// what says how to read the body are kept: Content-Type, Content-Disposition,
// Content-Security-Policy, Content-Language and Content-Encoding.
//
// A retry while the first request runs gets 409, and the key reused for a
// different request (method, host, path, query, content type or body) gets
// 422. A missing key passes through unless Required, a malformed one gets 400.
// An answer of 1xx, 408, 429 or 5xx, an error from the handler and a panic are not
// kept, so the client may try again. While the Store fails, or the memory store
// holds only requests in flight, the request is answered 503 rather than run
// without protection.
//
// Place it after authentication, so Scope sees who sent the request, and
// behind a rate limit: every key is kept for TTL.
func Idempotency(cfg IdempotencyConfig) core.Middleware {
	if len(cfg.Methods) == 0 {
		cfg.Methods = defaultIdempotencyMethods
	}
	if cfg.TTL <= 0 {
		cfg.TTL = defaultIdempotencyTTL
	}
	if cfg.LockTimeout <= 0 {
		cfg.LockTimeout = defaultIdempotencyLock
	}
	if cfg.MaxBodySize <= 0 {
		cfg.MaxBodySize = defaultIdempotencyBody
	}
	if cfg.StoreTimeout <= 0 {
		cfg.StoreTimeout = defaultIdempotencyTimeout
	}
	if cfg.Scope == nil {
		cfg.Scope = defaultIdempotencyScope
	}
	if cfg.Store == nil {
		cfg.Store = newMemoryIdempotency(cfg.MaxEntries, cfg.MaxBytes)
	} else {
		cfg.Store = boundedIdempotency{cfg.Store, cfg.StoreTimeout}
	}
	methods := make(map[string]bool, len(cfg.Methods))
	for _, m := range cfg.Methods {
		methods[strings.ToUpper(m)] = true
	}

	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			ctx := c.RequestCtx
			if !methods[string(ctx.Method())] {
				return next(c)
			}
			raw := ctx.Request.Header.PeekAll(idempotencyHeader)
			if len(raw) == 0 {
				if cfg.Required {
					return idempotencyAnswer(c, core.StatusBadRequest, "Idempotency-Key header is required")
				}
				return next(c)
			}
			idem, ok := parseIdempotencyKey(raw)
			if !ok {
				return idempotencyAnswer(c, core.StatusBadRequest, "malformed Idempotency-Key header")
			}

			key := idempotencyKey(cfg.Scope(c), idem)
			fp, err := requestFingerprint(c)
			if err != nil {
				return idempotencyAnswer(c, core.StatusBadRequest, "unreadable request body")
			}
			token := rand.Text()

			stored, busy, err := cfg.Store.Reserve(c.Context(), key, token, cfg.LockTimeout)
			var answer *idempotentAnswer
			if err == nil && stored != nil {
				answer, err = decodeIdempotentAnswer(stored)
			}
			switch {
			case err != nil:
				if !errors.Is(err, errIdempotencyFull) {
					log.Printf("[ERROR] idempotency store: %v", logtext.Value(err))
				}
				c.RequestCtx.Response.Header.Set("Retry-After", "1")
				return idempotencyAnswer(c, core.StatusServiceUnavailable, "try again later")
			case busy:
				return idempotencyAnswer(c, core.StatusConflict, "a request with this Idempotency-Key is in progress")
			case answer != nil:
				if answer.fingerprint != fp {
					return idempotencyAnswer(c, core.StatusUnprocessableEntity, "Idempotency-Key was used for a different request")
				}
				res := &ctx.Response
				res.SetStatusCode(answer.status)
				res.Header.SetContentType(answer.contentType)
				if answer.location != "" {
					res.Header.Set("Location", answer.location)
				}
				putHeaders(&res.Header, answer.headers)
				res.Header.Set("Idempotent-Replayed", "true")
				res.SetBody(answer.body)
				return nil
			}

			saved := false
			defer func() {
				if saved {
					return
				}
				if err := cfg.Store.Release(context.WithoutCancel(c.Context()), key, token); err != nil {
					log.Printf("[ERROR] idempotency store: %v", logtext.Value(err))
				}
			}()
			before := headerValues(&ctx.Response.Header, bodyHeaders)
			if err := next(c); err != nil {
				return err
			}

			res := &ctx.Response
			status := res.StatusCode()
			if status < 200 || status >= 500 || status == core.StatusRequestTimeout || status == core.StatusTooManyRequests ||
				res.IsBodyStream() || len(res.Body()) > cfg.MaxBodySize {
				return nil
			}
			saved = true
			kept := (&idempotentAnswer{
				fingerprint: fp,
				status:      status,
				contentType: string(res.Header.ContentType()),
				location:    string(res.Header.Peek("Location")),
				headers:     keepHeaders(&res.Header, bodyHeaders, before),
				body:        res.Body(),
			}).encode()
			if err := cfg.Store.Save(context.WithoutCancel(c.Context()), key, token, kept, cfg.TTL); err != nil {
				log.Printf("[ERROR] idempotency store: %v", logtext.Value(err))
			}
			return nil
		}
	}
}

// boundedIdempotency gives each call to a Store no longer than timeout. The
// memory store never waits, so it needs none.
type boundedIdempotency struct {
	store   IdempotencyStore
	timeout time.Duration
}

type reservation struct {
	answer []byte
	busy   bool
}

// Reserve frees the key again when it fails: the store may hold it all the same,
// for a request that did not run, and the client was told to come back. Nobody
// waits for that, so a slow store gets more time for it.
func (b boundedIdempotency) Reserve(ctx context.Context, key, token string, lock time.Duration) ([]byte, bool, error) {
	after := context.WithoutCancel(ctx)
	r, err := askStore(ctx, b.timeout, func(ctx context.Context) (reservation, error) {
		answer, busy, err := b.store.Reserve(ctx, key, token, lock)
		return reservation{answer, busy}, err
	}, func() { _ = boundedIdempotency{b.store, 10 * b.timeout}.Release(after, key, token) })
	return r.answer, r.busy, err
}

func (b boundedIdempotency) Save(ctx context.Context, key, token string, answer []byte, ttl time.Duration) error {
	_, err := askStore(ctx, b.timeout, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, b.store.Save(ctx, key, token, answer, ttl)
	}, nil)
	return err
}

func (b boundedIdempotency) Release(ctx context.Context, key, token string) error {
	_, err := askStore(ctx, b.timeout, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, b.store.Release(ctx, key, token)
	}, nil)
	return err
}

func idempotencyKey(scope, idem string) string {
	var b [sha256.Size + maxIdempotencyKey]byte
	whose := sha256.Sum256([]byte(scope))
	n := copy(b[:], whose[:])
	n += copy(b[n:], idem)
	sum := sha256.Sum256(b[:n])
	var text [2 * sha256.Size]byte
	hex.Encode(text[:], sum[:])
	return string(text[:])
}

func idempotencyAnswer(c *core.Context, status int, msg string) error {
	return c.Status(status).JSON(map[string]string{"error": msg})
}

func defaultIdempotencyScope(c *core.Context) string {
	if claims := c.JWT(); claims != nil {
		if sub, ok := claims["sub"].(string); ok && sub != "" {
			iss, _ := claims["iss"].(string)
			return "jwt\n" + iss + "\n" + sub
		}
	}
	token := ""
	if c.TokenLookup != "" {
		token = ExtractToken(c, c.TokenLookup)
	}
	auth := c.RequestCtx.Request.Header.Peek("Authorization")
	key := c.RequestCtx.Request.Header.Peek("X-API-Key")
	if token == "" && len(auth) == 0 && len(key) == 0 {
		return "ip\n" + c.ClientIP().String()
	}
	return "sent\n" + strconv.Quote(token) + strconv.Quote(string(auth)) + strconv.Quote(string(key))
}

// parseIdempotencyKey reads the header as a structured-field string, or as a
// bare token for clients that send one unquoted.
func parseIdempotencyKey(raw [][]byte) (string, bool) {
	if len(raw) != 1 {
		return "", false
	}
	v := strings.Trim(string(raw[0]), " \t")
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		var b strings.Builder
		for i := 1; i < len(v)-1; i++ {
			ch := v[i]
			switch {
			case ch == '\\':
				i++
				if i == len(v)-1 || (v[i] != '"' && v[i] != '\\') {
					return "", false
				}
				b.WriteByte(v[i])
			case ch == '"' || ch < 0x20 || ch > 0x7e:
				return "", false
			default:
				b.WriteByte(ch)
			}
		}
		v = b.String()
	} else {
		for i := 0; i < len(v); i++ {
			if v[i] <= 0x20 || v[i] > 0x7e || v[i] == '"' || v[i] == ',' {
				return "", false
			}
		}
	}
	return v, v != "" && len(v) <= maxIdempotencyKey
}

// requestFingerprint hashes what makes two requests the same: method, host,
// path, query, media type and body. A multipart body is hashed from its form, sorted,
// since a retry is sent with a new boundary and fasthttp keeps only the form.
func requestFingerprint(c *core.Context) ([32]byte, error) {
	ctx := c.RequestCtx
	h := sha256.New()
	var size [21]byte
	field := func(b []byte) {
		h.Write(append(strconv.AppendInt(size[:0], int64(len(b)), 10), ':'))
		h.Write(b)
	}
	field(ctx.Method())
	field(ctx.Host())
	field(ctx.URI().PathOriginal())
	field(ctx.QueryArgs().QueryString())
	mediaType, _, _ := strings.Cut(string(ctx.Request.Header.ContentType()), ";")
	field([]byte(strings.ToLower(strings.TrimSpace(mediaType))))
	if len(ctx.Request.Header.MultipartFormBoundary()) > 0 {
		form, err := ctx.MultipartForm()
		if err != nil {
			return [32]byte{}, err
		}
		if err := hashForm(field, form); err != nil {
			return [32]byte{}, err
		}
	} else {
		field(ctx.PostBody())
	}
	var sum [32]byte
	h.Sum(sum[:0])
	return sum, nil
}

func hashForm(field func([]byte), form *multipart.Form) error {
	names := make([]string, 0, len(form.Value))
	for name := range form.Value {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		field([]byte("v" + name))
		for _, v := range form.Value[name] {
			field([]byte(v))
		}
	}
	names = names[:0]
	for name := range form.File {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		field([]byte("f" + name))
		for _, fh := range form.File[name] {
			field([]byte(fh.Filename))
			field([]byte(fh.Header.Get("Content-Type")))
			f, err := fh.Open()
			if err != nil {
				return err
			}
			content := sha256.New()
			_, err = io.Copy(content, f)
			f.Close()
			if err != nil {
				return err
			}
			field(content.Sum(nil))
		}
	}
	return nil
}

type idempotencyEntry struct {
	token   string
	answer  []byte
	expires time.Time
}

// memoryIdempotency is the default IdempotencyStore, for one instance. When it
// is full the oldest answers make room, so keys sent in bulk cannot shut the
// others out; only keys of requests in flight are never dropped.
type memoryIdempotency struct {
	mu       sync.Mutex
	entries  map[string]*idempotencyEntry
	answered []string
	size     int
	maxCount int
	maxBytes int
}

func newMemoryIdempotency(maxCount, maxBytes int) *memoryIdempotency {
	if maxCount <= 0 {
		maxCount = defaultIdempotencyEntries
	}
	if maxBytes <= 0 {
		maxBytes = defaultIdempotencyMaxBytes
	}
	return &memoryIdempotency{entries: map[string]*idempotencyEntry{}, maxCount: maxCount, maxBytes: maxBytes}
}

func (m *memoryIdempotency) remove(key string, e *idempotencyEntry) {
	m.size -= len(e.answer)
	delete(m.entries, key)
}

// makeRoom drops expired and then the oldest answers until there is room for
// keys more keys and extra more bytes. Answers expire in the order they were saved, since they
// share one TTL.
func (m *memoryIdempotency) makeRoom(now time.Time, keys, extra int) bool {
	for len(m.answered) > 0 && (len(m.entries)+keys > m.maxCount || m.size+extra > m.maxBytes || m.oldestExpired(now)) {
		key := m.answered[0]
		m.answered = m.answered[1:]
		if e, ok := m.entries[key]; ok && e.answer != nil {
			m.remove(key, e)
		}
	}
	if len(m.answered) > 2*m.maxCount {
		m.answered = slices.DeleteFunc(m.answered, func(k string) bool {
			e, ok := m.entries[k]
			return !ok || e.answer == nil
		})
	}
	if len(m.entries)+keys <= m.maxCount {
		return true
	}
	for k, e := range m.entries {
		if now.After(e.expires) {
			m.remove(k, e)
		}
	}
	return len(m.entries)+keys <= m.maxCount
}

func (m *memoryIdempotency) oldestExpired(now time.Time) bool {
	e, ok := m.entries[m.answered[0]]
	return !ok || e.answer == nil || now.After(e.expires)
}

func (m *memoryIdempotency) Reserve(_ context.Context, key, token string, lock time.Duration) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if e, ok := m.entries[key]; ok {
		if now.Before(e.expires) {
			if e.answer != nil {
				return e.answer, false, nil
			}
			return nil, true, nil
		}
		m.remove(key, e)
	}
	if !m.makeRoom(now, 1, 0) {
		return nil, false, errIdempotencyFull
	}
	m.entries[key] = &idempotencyEntry{token: token, expires: now.Add(lock)}
	return nil, false, nil
}

func (m *memoryIdempotency) Save(_ context.Context, key, token string, answer []byte, ttl time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e, ok := m.entries[key]
	if !ok || e.token != token || e.answer != nil {
		return nil
	}
	m.makeRoom(time.Now(), 0, len(answer))
	if m.size+len(answer) > m.maxBytes {
		m.remove(key, e)
		return errIdempotencyFull
	}
	e.answer = answer
	e.expires = time.Now().Add(ttl)
	m.size += len(answer)
	m.answered = append(m.answered, key)
	return nil
}

func (m *memoryIdempotency) Release(_ context.Context, key, token string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e, ok := m.entries[key]; ok && e.token == token && e.answer == nil {
		m.remove(key, e)
	}
	return nil
}
