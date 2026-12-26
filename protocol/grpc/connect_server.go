package grpc

import (
	"context"
	"fmt"
	"github.com/goichi-dev/goichi/internal/netutil"
	"github.com/goichi-dev/goichi/middleware"
	"log"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// ConnectServer implements Code-first RPC using ConnectRPC
type ConnectServer struct {
	config    GRPCConfig
	isRunning bool
	mu        sync.RWMutex
	listener  net.Listener
	bound     net.Listener
	mux       *http.ServeMux
	server    *http.Server
	// endCalls ends the context of every call being served.
	endCalls context.CancelFunc

	authVerify middleware.TokenVerifier
	authLookup string
}

func (cs *ConnectServer) SetAuthSecret(secret string) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.authVerify = middleware.SecretVerifier(secret)
}

// SetAuthVerifier sets the check for tokens directly, as unified auth does for
// public-key JWT configurations. Nil disables token checks.
func (cs *ConnectServer) SetAuthVerifier(v middleware.TokenVerifier) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.authVerify = v
}

func (cs *ConnectServer) SetAuthLookup(lookup string) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.authLookup = lookup
}

// authMiddleware enforces a valid JWT (from the Authorization header) when a
// unified auth secret is configured.
func (cs *ConnectServer) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cs.mu.RLock()
		verify := cs.authVerify
		cs.mu.RUnlock()

		if verify != nil {
			raw := netutil.BearerToken(r.Header.Get("Authorization"))
			if _, errMsg := verify(raw); errMsg != "" {
				http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func NewConnectServer(config GRPCConfig) *ConnectServer {
	config.SetDefaults()
	return &ConnectServer{
		config: config,
		mux:    http.NewServeMux(),
	}
}

// Register maps a service implementation to ConnectRPC
// Note: Code-first in ConnectRPC usually requires a generated path,
// but here we are setting up the framework to host it.
func (cs *ConnectServer) Register(path string, handler http.Handler) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.mux.Handle(path, handler)
}

func (cs *ConnectServer) HTTPHandler() http.Handler {
	return cs.authMiddleware(cs.mux)
}

func (cs *ConnectServer) GetName() string {
	return "connect"
}

func (cs *ConnectServer) GetPaths() []string {
	return nil
}

func (cs *ConnectServer) Start(ctx context.Context) error {
	cs.mu.Lock()
	if cs.isRunning {
		cs.mu.Unlock()
		return nil
	}

	if !cs.config.Enabled {
		cs.mu.Unlock()
		log.Printf("[Connect] Disabled, skipping start")
		return nil
	}

	addr := net.JoinHostPort(cs.config.Address, strconv.Itoa(cs.config.Port))
	calls, endCalls := context.WithCancel(context.Background())
	server := &http.Server{
		Addr:              addr,
		Handler:           cs.authMiddleware(cs.mux),
		ReadHeaderTimeout: netutil.FirstBytes,
		IdleTimeout:       120 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return calls },
	}
	cs.server, cs.endCalls = server, endCalls

	ln, err := netutil.Open(cs.listener, addr, cs.config.TLSCertFile, cs.config.TLSKeyFile)
	if err != nil {
		cs.mu.Unlock()
		endCalls()
		return fmt.Errorf("connect: %w", err)
	}
	cs.bound = ln

	cs.isRunning = true
	cs.mu.Unlock()

	go func() {
		if err := server.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("[Connect] Server error: %v", err)
		}
	}()

	log.Printf("[Connect] Server started on %s", addr)
	return nil
}

func (cs *ConnectServer) Stop(ctx context.Context) error {
	cs.mu.Lock()
	if !cs.isRunning {
		cs.mu.Unlock()
		return nil
	}
	server, ln, endCalls := cs.server, cs.bound, cs.endCalls
	cs.isRunning = false
	cs.listener = nil
	cs.mu.Unlock()

	err := server.Shutdown(ctx)
	endCalls()
	if err != nil {
		_ = server.Close()
	}
	_ = ln.Close()
	return err
}

// IsEnabled reports whether Enabled is set in the configuration.
func (cs *ConnectServer) IsEnabled() bool { return cs.config.Enabled }

func (cs *ConnectServer) IsRunning() bool {
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	return cs.isRunning
}

func (cs *ConnectServer) GetInfo() string {
	return fmt.Sprintf("ConnectRPC Service (Port %d)", cs.config.Port)
}

func (cs *ConnectServer) SetListener(ln net.Listener) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.listener = ln
}
