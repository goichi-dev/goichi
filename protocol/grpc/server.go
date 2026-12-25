package grpc

import (
	"context"
	"fmt"
	"github.com/goichi-dev/goichi/internal/netutil"
	"github.com/goichi-dev/goichi/middleware"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"log"
	"net"
	"strconv"
	"sync"
	"time"
)

type GRPCServer struct {
	config    GRPCConfig
	server    *grpc.Server
	isRunning bool
	starting  sync.Mutex
	mu        sync.RWMutex
	listener  net.Listener
	conns     *netutil.Tracked

	RegisterFunc func(*grpc.Server)

	unary  []grpc.UnaryServerInterceptor
	stream []grpc.StreamServerInterceptor

	authVerify middleware.TokenVerifier
	authLookup string
}

func (gs *GRPCServer) SetListener(ln net.Listener) {
	gs.mu.Lock()
	defer gs.mu.Unlock()
	gs.listener = ln
}

func (gs *GRPCServer) SetAuthSecret(secret string) {
	gs.mu.Lock()
	defer gs.mu.Unlock()
	gs.authVerify = middleware.SecretVerifier(secret)
}

// SetAuthVerifier sets the check for tokens directly, as unified auth does for
// public-key JWT configurations. Nil disables token checks.
func (gs *GRPCServer) SetAuthVerifier(v middleware.TokenVerifier) {
	gs.mu.Lock()
	defer gs.mu.Unlock()
	gs.authVerify = v
}

func (gs *GRPCServer) SetAuthLookup(lookup string) {
	gs.mu.Lock()
	defer gs.mu.Unlock()
	gs.authLookup = lookup
}

func NewGRPCServer(config GRPCConfig) *GRPCServer {
	config.SetDefaults()
	return &GRPCServer{
		config: config,
	}
}

// UseUnary adds interceptors for unary calls, run in the order given after the
// server's panic recovery and unified JWT check. A panic in the handler reaches
// them as an INTERNAL error. They apply from the next Start.
func (gs *GRPCServer) UseUnary(i ...grpc.UnaryServerInterceptor) {
	gs.mu.Lock()
	defer gs.mu.Unlock()
	gs.unary = append(gs.unary, i...)
}

// UseStream adds interceptors for streaming calls, run in the order given after
// the server's panic recovery and unified JWT check. A panic in the handler
// reaches them as an INTERNAL error. They apply from the next Start.
func (gs *GRPCServer) UseStream(i ...grpc.StreamServerInterceptor) {
	gs.mu.Lock()
	defer gs.mu.Unlock()
	gs.stream = append(gs.stream, i...)
}

func (gs *GRPCServer) GetInfo() string {
	return fmt.Sprintf("gRPC Service (Port %d)", gs.config.Port)
}

func (gs *GRPCServer) GetName() string {
	return "grpc"
}

func (gs *GRPCServer) GetPaths() []string {
	return nil
}

func (gs *GRPCServer) Start(ctx context.Context) error {
	gs.starting.Lock()
	defer gs.starting.Unlock()
	gs.mu.Lock()
	if gs.isRunning {
		gs.mu.Unlock()
		return nil
	}
	gs.mu.Unlock()

	if !gs.config.Enabled {
		log.Printf("[gRPC] Disabled, skipping start")
		return nil
	}

	opts := []grpc.ServerOption{
		grpc.MaxRecvMsgSize(gs.config.MaxRecvMsgSize),
		grpc.MaxSendMsgSize(gs.config.MaxSendMsgSize),
		grpc.MaxConcurrentStreams(gs.config.MaxConcurrentStreams),
		grpc.ConnectionTimeout(netutil.FirstBytes),
	}

	if gs.config.KeepaliveTime > 0 {
		opts = append(opts, grpc.KeepaliveParams(keepalive.ServerParameters{
			Time: time.Duration(gs.config.KeepaliveTime) * time.Second,
		}))
	}

	gs.mu.RLock()
	listener := gs.listener
	gs.mu.RUnlock()
	own, err := netutil.OwnTLS(listener, gs.config.TLSCertFile, gs.config.TLSKeyFile)
	if err != nil {
		return fmt.Errorf("grpc tls: %w", err)
	}
	if own {
		creds, err := credentials.NewServerTLSFromFile(gs.config.TLSCertFile, gs.config.TLSKeyFile)
		if err != nil {
			return fmt.Errorf("grpc tls: %w", err)
		}
		opts = append(opts, grpc.Creds(creds))
	}

	interceptors := []grpc.UnaryServerInterceptor{recoverUnary}
	streamInterceptors := []grpc.StreamServerInterceptor{recoverStream}

	gs.mu.RLock()
	verify := gs.authVerify
	unary := gs.unary
	stream := gs.stream
	gs.mu.RUnlock()

	// Add Unified Auth Interceptor if secret is provided
	if verify != nil {
		interceptors = append(interceptors, gs.unifiedAuthInterceptor(verify))
		streamInterceptors = append(streamInterceptors, gs.unifiedAuthStreamInterceptor(verify))
	}

	interceptors = append(append(interceptors, unary...), recoverUnary)
	streamInterceptors = append(append(streamInterceptors, stream...), recoverStream)

	opts = append(opts,
		grpc.ChainUnaryInterceptor(interceptors...),
		grpc.ChainStreamInterceptor(streamInterceptors...),
	)

	gs.mu.Lock()
	gs.server = grpc.NewServer(opts...)
	gs.mu.Unlock()

	if gs.RegisterFunc != nil {
		gs.RegisterFunc(gs.server)
	}

	var addr string
	if listener == nil {
		addr = net.JoinHostPort(gs.config.Address, strconv.Itoa(gs.config.Port))
		listener, err = net.Listen("tcp", addr)
		if err != nil {
			return err
		}
	} else {
		addr = "injected listener"
	}

	conns := netutil.Track(listener)
	gs.mu.Lock()
	gs.isRunning = true
	gs.conns = conns
	server := gs.server
	gs.mu.Unlock()

	go func() {
		if err := server.Serve(conns); err != nil {
			log.Printf("[gRPC] Server error: %v", err)
		}
	}()

	log.Printf("[gRPC] Server started on %s", addr)
	return nil
}

func (gs *GRPCServer) Stop(ctx context.Context) error {
	gs.mu.Lock()
	if !gs.isRunning {
		gs.mu.Unlock()
		return nil
	}
	gs.isRunning = false
	server, conns := gs.server, gs.conns
	gs.listener = nil
	gs.mu.Unlock()

	done := make(chan struct{})
	go func() {
		server.GracefulStop()
		close(done)
	}()

	var err error
	select {
	case <-done:
	case <-ctx.Done():
		err = ctx.Err()
		// The server waits for the handshake of a client it has not heard from yet.
		conns.CloseConns()
		server.Stop()
	}
	log.Printf("[gRPC] Server stopped")
	return err
}

func (gs *GRPCServer) IsRunning() bool {
	gs.mu.RLock()
	defer gs.mu.RUnlock()
	return gs.isRunning
}

func (gs *GRPCServer) GetServer() *grpc.Server {
	gs.mu.RLock()
	defer gs.mu.RUnlock()
	return gs.server
}

type jwtClaimsCtxKey struct{}

func (gs *GRPCServer) unifiedAuthInterceptor(verify middleware.TokenVerifier) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {
		md, ok := metadata.FromIncomingContext(ctx)
		if !ok {
			return nil, status.Error(codes.Unauthenticated, "missing metadata")
		}

		vals := md.Get("authorization")
		if len(vals) == 0 {
			vals = md.Get("Authorization")
		}

		var raw string
		if len(vals) > 0 {
			raw = netutil.BearerToken(vals[0])
		}

		if raw == "" {
			return nil, status.Error(codes.Unauthenticated, "missing or empty token")
		}

		claims, errMsg := verify(raw)
		if errMsg != "" {
			return nil, status.Error(codes.Unauthenticated, errMsg)
		}

		// Inject claims into context
		ctx = context.WithValue(ctx, jwtClaimsCtxKey{}, claims)
		return handler(ctx, req)
	}
}

// GetClaims retrieves JWT claims from gRPC context if present
func GetClaims(ctx context.Context) middleware.JWTClaims {
	v := ctx.Value(jwtClaimsCtxKey{})
	if v == nil {
		return nil
	}
	c, _ := v.(middleware.JWTClaims)
	return c
}

func (gs *GRPCServer) unifiedAuthStreamInterceptor(verify middleware.TokenVerifier) grpc.StreamServerInterceptor {
	return func(srv interface{}, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx := ss.Context()
		md, ok := metadata.FromIncomingContext(ctx)
		if !ok {
			return status.Error(codes.Unauthenticated, "missing metadata")
		}

		vals := md.Get("authorization")
		if len(vals) == 0 {
			vals = md.Get("Authorization")
		}

		var raw string
		if len(vals) > 0 {
			raw = netutil.BearerToken(vals[0])
		}

		if raw == "" {
			return status.Error(codes.Unauthenticated, "missing or empty token")
		}

		claims, errMsg := verify(raw)
		if errMsg != "" {
			return status.Error(codes.Unauthenticated, errMsg)
		}

		// Inject claims into context of wrapped stream
		wrapped := newWrappedServerStream(ss)
		wrapped.wrappedContext = context.WithValue(ctx, jwtClaimsCtxKey{}, claims)
		return handler(srv, wrapped)
	}
}

type wrappedServerStream struct {
	grpc.ServerStream
	wrappedContext context.Context
}

func (w *wrappedServerStream) Context() context.Context {
	return w.wrappedContext
}

func newWrappedServerStream(ss grpc.ServerStream) *wrappedServerStream {
	return &wrappedServerStream{
		ServerStream:   ss,
		wrappedContext: ss.Context(),
	}
}
