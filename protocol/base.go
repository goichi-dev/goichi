package protocol

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"

	"github.com/goichi-dev/goichi/middleware"
)

type ProtocolHandler interface {
	GetName() string

	Start(ctx context.Context) error

	Stop(ctx context.Context) error

	IsRunning() bool

	// GetInfo returns discovery information for the protocol (e.g., endpoint, port)
	GetInfo() string

	// GetPaths returns the HTTP paths handled by this protocol (if applicable)
	GetPaths() []string

	// SetListener makes the next Start serve ln instead of opening a port. With
	// TLS files set the protocol encrypts it, so ln must be a plain listener.
	// Stop closes it.
	SetListener(ln net.Listener)
}

type ProtocolConfig struct {
	Enabled bool
	Port    int
	Address string

	// TLSCertFile and TLSKeyFile enable TLS for the protocol's own listener (wss
	// / grpcs / mqtts / secure MCP). Set both, or neither for plaintext (e.g.
	// when TLS is terminated by an upstream reverse proxy): Start refuses one
	// without the other. A port shared through EnablePortMultiplexing gets its
	// TLS from ServerConfig instead, and a protocol with files of its own does
	// not start on a shared port in clear text.
	TLSCertFile string
	TLSKeyFile  string
}

// TLSEnabled reports whether both a certificate and key were configured.
func (c ProtocolConfig) TLSEnabled() bool {
	return c.TLSCertFile != "" && c.TLSKeyFile != ""
}

// AuthAware is implemented by protocols that support unified authentication
type AuthAware interface {
	ProtocolHandler
	// SetAuthSecret sets the HMAC secret tokens are checked with. An empty secret
	// turns the check off.
	SetAuthSecret(secret string)
	SetAuthLookup(lookup string)
}

// VerifierAware is implemented by protocols that take any token check, which
// unified auth with public keys needs. Every built-in protocol implements it.
type VerifierAware interface {
	AuthAware
	SetAuthVerifier(v middleware.TokenVerifier)
}

// ApplyAuth hands unified auth to one protocol: verify checks tokens, and
// secret is passed instead to a protocol that only implements AuthAware. Such
// a protocol cannot check public-key tokens, so ApplyAuth returns an error
// when secret is empty but verify is not.
func ApplyAuth(handler ProtocolHandler, verify middleware.TokenVerifier, secret, lookup string) error {
	if va, ok := handler.(VerifierAware); ok {
		va.SetAuthVerifier(verify)
		va.SetAuthLookup(lookup)
		return nil
	}
	aa, ok := handler.(AuthAware)
	if !ok {
		return nil
	}
	if secret == "" && verify != nil {
		return fmt.Errorf("protocol %s supports only HMAC JWT auth, not public keys", handler.GetName())
	}
	aa.SetAuthSecret(secret)
	aa.SetAuthLookup(lookup)
	return nil
}

type ProtocolRegistry struct {
	handlers map[string]ProtocolHandler
}

func NewProtocolRegistry() *ProtocolRegistry {
	return &ProtocolRegistry{
		handlers: make(map[string]ProtocolHandler),
	}
}

func (r *ProtocolRegistry) Register(handler ProtocolHandler) {
	r.handlers[handler.GetName()] = handler
}

func (r *ProtocolRegistry) Get(name string) ProtocolHandler {
	return r.handlers[name]
}

func (r *ProtocolRegistry) GetAll() map[string]ProtocolHandler {
	return r.handlers
}

func (r *ProtocolRegistry) SetUnifiedAuth(secret, lookup string) {
	for _, handler := range r.handlers {
		if aa, ok := handler.(AuthAware); ok {
			aa.SetAuthSecret(secret)
			aa.SetAuthLookup(lookup)
		}
	}
}

func (r *ProtocolRegistry) StartAll(ctx context.Context) error {
	for _, handler := range r.handlers {
		if err := handler.Start(ctx); err != nil {
			return err
		}
	}
	return nil
}

// StopAll stops every running protocol at the same time and joins their errors.
func (r *ProtocolRegistry) StopAll(ctx context.Context) error {
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []error
	)
	for _, handler := range r.handlers {
		if !handler.IsRunning() {
			continue
		}
		wg.Go(func() {
			if err := handler.Stop(ctx); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("%s: %w", handler.GetName(), err))
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return errors.Join(errs...)
}
