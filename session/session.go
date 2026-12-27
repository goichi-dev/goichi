// Package session keeps per-visitor state on the server, identified by a
// random ID in a cookie.
//
//	app.Use(session.New(session.Config{Store: session.NewMemoryStore()}))
//
//	app.POST("/login", func(c goichi.Context) error {
//		// ... check the password
//		s := session.Get(c)
//		s.Regenerate()
//		return s.Set("user_id", user.ID)
//	})
//
// A session is created only when a handler stores something in it, so
// anonymous traffic costs the store nothing. The ID is 256 random bits made by
// the server: an ID the store does not know is ignored, never adopted, so an
// attacker cannot plant one (session fixation). Call Regenerate whenever the
// privilege of the session changes, such as on login, to give it a new ID.
// Once Destroy or Regenerate has ended an ID, a request still running with it
// cannot bring it back: what it stores is dropped.
package session

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"sync"
	"time"

	"github.com/goichi-dev/goichi/internal/json"

	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/private"
)

const (
	localsKey  = "goichi.session"
	idBytes    = 32
	idLen      = 43
	defaultTTL = 30 * time.Minute
	defaultAbs = 24 * time.Hour
)

var errNoStore = errors.New("session: Config.Store is required")

// Store keeps encoded sessions by ID. Get returns nil data and a nil error
// for an ID it does not hold or that has expired. Set stores a new session.
// Update replaces the data and ttl of a session the store still holds and
// reports false, storing nothing, when it does not: the check and the write
// must be one atomic step, or a request that ends after a logout would bring
// the session back. Implementations must be safe for concurrent use.
type Store interface {
	Get(ctx context.Context, id string) ([]byte, error)
	Set(ctx context.Context, id string, data []byte, ttl time.Duration) error
	Update(ctx context.Context, id string, data []byte, ttl time.Duration) (bool, error)
	Delete(ctx context.Context, id string) error
}

// Config configures New.
type Config struct {
	// Store holds the sessions. Required.
	Store Store
	// CookieName defaults to "session".
	CookieName string
	// CookieDomain and CookiePath scope the cookie; Path defaults to "/".
	CookieDomain string
	CookiePath   string
	// SameSite is SameSiteLax (the default), SameSiteStrict or SameSiteNone.
	SameSite string
	// Secure sends the cookie over HTTPS only. It is set automatically on
	// HTTPS requests; set it to require HTTPS on every request.
	Secure bool
	// IdleTimeout ends a session not used for this long. Default 30 minutes.
	IdleTimeout time.Duration
	// AbsoluteTimeout ends a session this long after it was created, however
	// active it is. Default 24 hours.
	AbsoluteTimeout time.Duration
}

type record struct {
	Created int64                      `json:"c"`
	Touched int64                      `json:"t"`
	Values  map[string]json.RawMessage `json:"v,omitempty"`
}

// Session is the current visitor's session. It is only valid during the
// request it was taken from, where it is safe for concurrent use: a handler
// that outlives the Timeout middleware may still hold it while it is saved, and
// what it stores after that is dropped.
type Session struct {
	mu          sync.Mutex
	id          string
	oldID       string
	rec         record
	dirty       bool
	regenerated bool
	destroyed   bool
}

// New returns middleware that loads the session before the handler and saves
// it after. It panics if cfg.Store is nil.
func New(cfg Config) core.Middleware {
	if cfg.Store == nil {
		panic(errNoStore)
	}
	if cfg.CookieName == "" {
		cfg.CookieName = "session"
	}
	if cfg.CookiePath == "" {
		cfg.CookiePath = "/"
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = defaultTTL
	}
	if cfg.AbsoluteTimeout <= 0 {
		cfg.AbsoluteTimeout = defaultAbs
	}
	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			s, err := load(c, &cfg)
			if err != nil {
				return err
			}
			c.Set(localsKey, s)
			c.Set(private.Key, s.changed)
			err = next(c)
			if serr := save(c, &cfg, s); err == nil {
				err = serr
			}
			return err
		}
	}
}

// Get returns the request's session. It panics when the session middleware
// is not installed on the route.
func Get(c *core.Context) *Session {
	s, ok := c.Get(localsKey).(*Session)
	if !ok {
		panic("session: session.New middleware is not installed on this route")
	}
	return s
}

// ID returns the session ID, or "" for a session not saved yet.
func (s *Session) ID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.id
}

// Get decodes the value stored under key into dst. It reports false when
// there is no such key.
func (s *Session) Get(key string, dst any) (bool, error) {
	s.mu.Lock()
	raw, ok := s.rec.Values[key]
	s.mu.Unlock()
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, dst)
}

// Set stores v, encoded as JSON, under key.
func (s *Session) Set(key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rec.Values == nil {
		s.rec.Values = map[string]json.RawMessage{}
	}
	s.rec.Values[key] = raw
	s.destroyed = false
	s.dirty = true
	return nil
}

// Delete removes key.
func (s *Session) Delete(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.rec.Values[key]; ok {
		delete(s.rec.Values, key)
		s.dirty = true
	}
}

// Regenerate gives the session a new ID and removes the old one from the
// store, keeping its values. Call it on login and on any change of privilege.
func (s *Session) Regenerate() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.id != "" && s.oldID == "" {
		s.oldID = s.id
	}
	s.id = ""
	s.regenerated = true
	s.dirty = true
}

// Destroy deletes the session from the store and clears the cookie, as on
// logout.
func (s *Session) Destroy() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.id != "" && s.oldID == "" {
		s.oldID = s.id
	}
	s.id = ""
	s.rec = record{}
	s.destroyed = true
	s.dirty = false
}

func load(c *core.Context, cfg *Config) (*Session, error) {
	s := &Session{}
	id := c.Cookie(cfg.CookieName)
	if !validID(id) {
		return s, nil
	}
	var data []byte
	var err error
	if m, ok := cfg.Store.(*MemoryStore); ok {
		data = m.peek(id)
	} else {
		data, err = cfg.Store.Get(c.Context(), id)
	}
	if err != nil || data == nil {
		return s, err
	}
	if json.Unmarshal(data, &s.rec) != nil {
		s.rec = record{}
		return s, nil
	}
	now := time.Now()
	if now.Sub(time.Unix(s.rec.Created, 0)) >= cfg.AbsoluteTimeout || now.Sub(time.Unix(s.rec.Touched, 0)) >= cfg.IdleTimeout {
		s.rec = record{}
		_ = cfg.Store.Delete(c.Context(), id)
		return s, nil
	}
	s.id = id
	return s, nil
}

func save(c *core.Context, cfg *Config, s *Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx := c.Context()
	if s.oldID != "" {
		if err := cfg.Store.Delete(ctx, s.oldID); err != nil {
			return err
		}
	}
	if s.destroyed {
		if c.Cookie(cfg.CookieName) != "" {
			setCookie(c, cfg, "", -1)
		}
		return nil
	}
	now := time.Now()
	if !s.dirty {
		if s.id == "" || now.Sub(time.Unix(s.rec.Touched, 0)) < cfg.IdleTimeout/4 {
			return nil
		}
	}
	created := s.id == ""
	if created {
		if len(s.rec.Values) == 0 && !s.regenerated {
			return nil
		}
		id, err := newID()
		if err != nil {
			return err
		}
		s.id = id
	}
	if s.rec.Created == 0 {
		s.rec.Created = now.Unix()
	}
	s.rec.Touched = now.Unix()
	ttl := min(cfg.IdleTimeout, time.Unix(s.rec.Created, 0).Add(cfg.AbsoluteTimeout).Sub(now))
	if ttl <= 0 {
		return nil
	}
	data, err := json.Marshal(&s.rec)
	if err != nil {
		return err
	}
	if created {
		if err := cfg.Store.Set(ctx, s.id, data, ttl); err != nil {
			return err
		}
	} else if ok, err := cfg.Store.Update(ctx, s.id, data, ttl); err != nil || !ok {
		return err
	}
	setCookie(c, cfg, s.id, 0)
	return nil
}

func setCookie(c *core.Context, cfg *Config, value string, maxAge int) {
	_ = c.SetCookie(core.Cookie{
		Name:     cfg.CookieName,
		Value:    value,
		Path:     cfg.CookiePath,
		Domain:   cfg.CookieDomain,
		MaxAge:   maxAge,
		SameSite: cfg.SameSite,
		Secure:   cfg.Secure,
	})
}

func newID() (string, error) {
	b := make([]byte, idBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func validID(id string) bool {
	if len(id) != idLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		b := id[i]
		if !(b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-' || b == '_') {
			return false
		}
	}
	return true
}

// changed reports whether the answer may hold what this visitor's session does.
func (s *Session) changed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.id != "" || s.dirty || s.regenerated || s.destroyed
}
