package websocket

import (
	"context"
	"fmt"
	"github.com/fasthttp/websocket"
	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/guard"
	"github.com/goichi-dev/goichi/internal/logtext"
	"github.com/goichi-dev/goichi/internal/netutil"
	"github.com/goichi-dev/goichi/internal/refuse"
	"github.com/goichi-dev/goichi/middleware"
	"github.com/valyala/fasthttp"
	"log"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

type WebSocketServer struct {
	config      WebSocketConfig
	upgrader    websocket.FastHTTPUpgrader
	isRunning   bool
	stopped     bool
	mu          sync.RWMutex
	connections map[string]*WebSocketConn
	listener    net.Listener
	bound       net.Listener
	server      *fasthttp.Server

	outerMW func(next fasthttp.RequestHandler) fasthttp.RequestHandler

	OnConnect    func(conn *WebSocketConn)
	OnMessage    func(conn *WebSocketConn, messageType int, data []byte)
	OnDisconnect func(conn *WebSocketConn, err error)

	authVerify middleware.TokenVerifier
	authLookup string
}

// WebSocketConn is one client of a WebSocketServer. Send with WriteMessage or
// the server's Broadcast and SendToClient: writing to Conn directly collides
// with them and closes the connection.
type WebSocketConn struct {
	ID   string
	Conn *websocket.Conn
	Ctx  context.Context

	sock *socket
	out  *outbox
}

// WriteMessage sends a message to the client, or queues it behind the ones
// already waiting. It is safe for concurrent use, keeps data no longer than the
// call, and waits for a client that is behind up to the configured
// WriteTimeout.
func (c *WebSocketConn) WriteMessage(messageType int, data []byte) error {
	return c.out.put(messageType, data)
}

func (ws *WebSocketServer) SetAuthSecret(secret string) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	ws.authVerify = middleware.SecretVerifier(secret)
}

// SetAuthVerifier sets the check for tokens directly, as unified auth does for
// public-key JWT configurations. Nil disables token checks.
func (ws *WebSocketServer) SetAuthVerifier(v middleware.TokenVerifier) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	ws.authVerify = v
}

func (ws *WebSocketServer) SetAuthLookup(lookup string) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	ws.authLookup = lookup
}

func (ws *WebSocketServer) SetListener(ln net.Listener) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	ws.listener = ln
}

func NewWebSocketServer(config WebSocketConfig) *WebSocketServer {
	config.SetDefaults()
	ws := &WebSocketServer{
		config:      config,
		connections: make(map[string]*WebSocketConn),
	}
	ws.upgrader = websocket.FastHTTPUpgrader{
		ReadBufferSize:  config.ReadBufferSize,
		WriteBufferSize: config.WriteBufferSize,
		CheckOrigin:     ws.checkOrigin,
		Error: func(ctx *fasthttp.RequestCtx, status int, _ error) {
			ctx.Response.Header.Set("Sec-WebSocket-Version", "13")
			refuse.Text(ctx, status, fasthttp.StatusMessage(status))
		},
	}
	return ws
}

// checkOrigin defends against Cross-Site WebSocket Hijacking by validating the
// Origin header against the configured allowlist. With no allowlist configured
// it falls back to a same-origin policy.
func (ws *WebSocketServer) checkOrigin(ctx *fasthttp.RequestCtx) bool {
	return originAllowed(ctx, ws.config.AllowedOrigins)
}

func originAllowed(ctx *fasthttp.RequestCtx, allowed []string) bool {
	origin := strings.TrimSpace(string(ctx.Request.Header.Peek("Origin")))
	if origin == "" {
		// Non-browser clients (and same-origin requests in some cases) omit Origin.
		return true
	}

	for _, o := range allowed {
		if o == "*" || strings.EqualFold(o, origin) {
			return true
		}
	}

	// Fall back to same-origin: compare the Origin host with the request Host.
	if len(allowed) == 0 {
		host := string(ctx.Host())
		if oh := originHost(origin); oh != "" && strings.EqualFold(oh, host) {
			return true
		}
	}

	log.Printf("[WebSocket] Rejected connection from disallowed origin: %q", origin)
	return false
}

func originHost(origin string) string {
	if i := strings.Index(origin, "://"); i >= 0 {
		return origin[i+3:]
	}
	return origin
}

// checkAuth validates the unified-auth JWT on the upgrade request when a secret
// is configured (or RequireAuth is set). Returns true when the request may proceed.
func (ws *WebSocketServer) checkAuth(ctx *fasthttp.RequestCtx) bool {
	ws.mu.RLock()
	verify := ws.authVerify
	lookup := ws.authLookup
	required := ws.config.RequireAuth
	ws.mu.RUnlock()

	if verify == nil && !required {
		return true
	}
	if verify == nil && required {
		log.Printf("[WebSocket] RequireAuth set but no auth secret configured")
		return false
	}

	c := &core.Context{RequestCtx: ctx}
	raw := middleware.ExtractToken(c, lookup)
	_, errMsg := verify(raw)
	return errMsg == ""
}

func (ws *WebSocketServer) GetInfo() string {
	return fmt.Sprintf("Path: %s (Port %d)", ws.config.Path, ws.config.Port)
}

func (ws *WebSocketServer) GetName() string {
	return "websocket"
}

func (ws *WebSocketServer) GetPaths() []string {
	return []string{ws.config.Path}
}

func (ws *WebSocketServer) SetFastHTTPOuterMiddleware(wrap func(next fasthttp.RequestHandler) fasthttp.RequestHandler) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	ws.outerMW = wrap
}

func (ws *WebSocketServer) Handler() func(c *fasthttp.RequestCtx) {
	h := func(ctx *fasthttp.RequestCtx) {
		ws.handleRequest(ctx)
	}

	ws.mu.RLock()
	outer := ws.outerMW
	ws.mu.RUnlock()
	if outer != nil {
		return outer(h)
	}
	return h
}

func (ws *WebSocketServer) Start(ctx context.Context) error {
	ws.mu.Lock()
	if ws.isRunning {
		ws.mu.Unlock()
		return nil
	}
	ws.mu.Unlock()

	if !ws.config.Enabled {
		log.Printf("[WebSocket] Disabled, skipping start")
		return nil
	}

	addr := net.JoinHostPort(ws.config.Address, strconv.Itoa(ws.config.Port))

	handler := fasthttp.RequestHandler(ws.handleRequest)
	ws.mu.RLock()
	outer := ws.outerMW
	ws.mu.RUnlock()
	if outer != nil {
		handler = outer(handler)
	}

	server := &fasthttp.Server{
		Handler:               handler,
		ErrorHandler:          netutil.RequestError,
		SecureErrorLogMessage: true,
		ReadTimeout:           time.Duration(ws.config.HandshakeTimeout) * time.Second,
		WriteTimeout:          time.Duration(ws.config.WriteTimeout) * time.Second,
		IdleTimeout:           time.Duration(ws.config.HandshakeTimeout) * time.Second,
		NoDefaultServerHeader: true,
	}

	ws.mu.Lock()
	defer ws.mu.Unlock()
	if ws.isRunning {
		return nil
	}
	ln, err := netutil.OpenHTTP(ws.listener, addr, ws.config.TLSCertFile, ws.config.TLSKeyFile, server.ReadTimeout)
	if err != nil {
		return fmt.Errorf("websocket: %w", err)
	}
	ws.server = server
	ws.bound = ln
	ws.isRunning = true
	ws.stopped = false

	go func() {
		if err := server.Serve(ln); err != nil {
			log.Printf("[WebSocket] Server error: %v", err)
		}
	}()

	scheme := "ws"
	if ws.config.TLSEnabled() {
		scheme = "wss"
	}
	log.Printf("[WebSocket] Server started on %s (path: %s, scheme: %s)", addr, ws.config.Path, scheme)
	return nil
}

func (ws *WebSocketServer) handleRequest(ctx *fasthttp.RequestCtx) {
	// The path check stays permissive: the server may be mounted under a prefix
	// So we only check path if we are NOT running as a mounted handler?
	if ws.IsRunning() && string(ctx.Path()) != ws.config.Path {
		refuse.Text(ctx, fasthttp.StatusNotFound, "Not Found")
		return
	}

	// Reject unauthenticated upgrades when unified auth is configured.
	if !ws.checkAuth(ctx) {
		refuse.Text(ctx, fasthttp.StatusUnauthorized, "Unauthorized")
		return
	}

	// Enforce the maximum concurrent connection limit.
	ws.mu.RLock()
	atCapacity := len(ws.connections) >= ws.config.MaxConnections
	ws.mu.RUnlock()
	if atCapacity {
		refuse.Text(ctx, fasthttp.StatusServiceUnavailable, "Too Many Connections")
		return
	}

	remote := ctx.RemoteAddr().String()
	err := ws.upgrader.Upgrade(ctx, func(conn *websocket.Conn) {
		defer guard.Log("WebSocket callback")

		sock := &socket{Conn: conn}
		wsConn := &WebSocketConn{
			ID:   fmt.Sprintf("%s-%d", remote, time.Now().UnixNano()),
			Conn: conn,
			Ctx:  context.Background(),
			sock: sock,
			out:  newOutbox(sock, time.Duration(ws.config.WriteTimeout)*time.Second),
		}

		// The client has its 101 before this runs: a Stop in between finds
		// no connection to close, so one that arrives after it is closed here.
		ws.mu.Lock()
		code := 0
		switch {
		case ws.stopped:
			code = websocket.CloseGoingAway
		case len(ws.connections) >= ws.config.MaxConnections:
			code = websocket.CloseTryAgainLater
		default:
			ws.connections[wsConn.ID] = wsConn
		}
		ws.mu.Unlock()
		if code != 0 {
			_ = conn.WriteControl(websocket.CloseMessage,
				websocket.FormatCloseMessage(code, ""), time.Now().Add(time.Second))
			return
		}

		// The writer must be gone before this function returns: the buffer it
		// writes with then goes to another connection.
		written := make(chan struct{})
		pongWait := time.Duration(ws.config.PongWait) * time.Second
		ping := time.Duration(ws.config.PingInterval) * time.Second
		if ping <= 0 {
			ping = pongWait * 9 / 10
		}
		go func() {
			defer close(written)
			wsConn.out.run(ping)
		}()

		var cause error
		defer func() {
			ws.mu.Lock()
			delete(ws.connections, wsConn.ID)
			ws.mu.Unlock()
			wsConn.out.close()
			wsConn.sock.end()
			<-written
			if ws.OnDisconnect != nil {
				ws.OnDisconnect(wsConn, cause)
			}
		}()

		conn.SetReadLimit(ws.config.MaxMessageSize)
		wsConn.sock.readWithin(pongWait)
		conn.SetPongHandler(func(string) error {
			wsConn.sock.readWithin(pongWait)
			return nil
		})

		if ws.OnConnect != nil {
			ws.OnConnect(wsConn)
		}

		for {
			messageType, p, err := conn.ReadMessage()
			if err != nil {
				cause = err
				return
			}
			// Reset read deadline on message receipt
			wsConn.sock.readWithin(pongWait)
			if ws.OnMessage != nil {
				ws.OnMessage(wsConn, messageType, p)
			}
		}
	})

	if err != nil {
		log.Printf("[WebSocket] Upgrade error: %v", logtext.Value(err))
	}
}

func (ws *WebSocketServer) Stop(ctx context.Context) error {
	ws.mu.Lock()
	if !ws.isRunning {
		ws.mu.Unlock()
		return nil
	}

	ws.isRunning = false
	ws.stopped = true
	server, ln := ws.server, ws.bound
	ws.listener = nil
	for _, conn := range ws.connections {
		if !conn.sock.use() {
			continue
		}
		go func() {
			defer conn.sock.release()
			_ = conn.Conn.WriteControl(websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.CloseGoingAway, ""), time.Now().Add(time.Second))
			conn.sock.kill()
		}()
	}
	ws.mu.Unlock()

	var err error
	if server != nil {
		err = server.ShutdownWithContext(ctx)
	}
	_ = ln.Close()
	log.Printf("[WebSocket] Server stopped")
	return err
}

// IsEnabled reports whether Enabled is set in the configuration.
func (ws *WebSocketServer) IsEnabled() bool { return ws.config.Enabled }

func (ws *WebSocketServer) IsRunning() bool {
	ws.mu.RLock()
	defer ws.mu.RUnlock()
	return ws.isRunning
}

// Broadcast queues a text message to every client and does not wait for any of
// them: a client too far behind to take it is disconnected, so it cannot hold
// up the others.
func (ws *WebSocketServer) Broadcast(data []byte) error {
	ws.mu.RLock()
	defer ws.mu.RUnlock()

	msg := outMessage{websocket.TextMessage, slices.Clone(data)}
	for _, conn := range ws.connections {
		if conn.out.offer(msg) != nil {
			conn.out.close()
			conn.sock.kill()
		}
	}
	return nil
}

// SendToClient sends a message to one client, as WebSocketConn.WriteMessage
// does.
func (ws *WebSocketServer) SendToClient(clientID string, messageType int, data []byte) error {
	ws.mu.RLock()
	conn, exists := ws.connections[clientID]
	ws.mu.RUnlock()

	if !exists {
		return fmt.Errorf("client %s not found", clientID)
	}
	return conn.WriteMessage(messageType, data)
}

func (ws *WebSocketServer) GetConnections() map[string]*WebSocketConn {
	ws.mu.RLock()
	defer ws.mu.RUnlock()

	conns := make(map[string]*WebSocketConn)
	for id, conn := range ws.connections {
		conns[id] = conn
	}
	return conns
}
