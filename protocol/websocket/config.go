package websocket

import (
	"time"

	"github.com/goichi-dev/goichi/protocol"
)

const (
	defaultMaxMessageSize = 1 << 20
	defaultWriteTimeout   = 10 * time.Second
)

type WebSocketConfig struct {
	protocol.ProtocolConfig
	Path             string // default "/ws"
	MaxConnections   int    // default 1000
	ReadBufferSize   int    // default 1024
	WriteBufferSize  int    // default 1024
	HandshakeTimeout int    // seconds, default 5
	PingInterval     int    // seconds, default nine tenths of PongWait
	PongWait         int    // seconds, default 60
	WriteTimeout     int    // seconds a write may wait for a client, default 10

	// MaxMessageSize is the largest message accepted, in bytes. A larger one
	// closes the connection. Defaults to 1 MiB.
	MaxMessageSize int64

	// AllowedOrigins is the allowlist of Origin headers permitted to open a
	// WebSocket connection (defends against Cross-Site WebSocket Hijacking).
	// Use ["*"] to explicitly allow any origin. When empty, only same-origin
	// requests (Origin matches Host) and requests with no Origin are allowed. A
	// site that gives its own name the server's address passes for the same
	// origin: middleware.AllowedHosts stops it.
	AllowedOrigins []string

	// RequireAuth, when true, rejects the upgrade unless a valid JWT is present
	// (per the unified auth lookup). It is implied automatically when a unified
	// auth secret is configured.
	RequireAuth bool
}

func (c *WebSocketConfig) SetDefaults() {
	if c.Address == "" {
		c.Address = "0.0.0.0"
	}
	if c.Port == 0 {
		c.Port = 8080
	}
	if c.Path == "" {
		c.Path = "/ws"
	}
	if c.MaxConnections == 0 {
		c.MaxConnections = 1000
	}
	if c.ReadBufferSize == 0 {
		c.ReadBufferSize = 1024
	}
	if c.WriteBufferSize == 0 {
		c.WriteBufferSize = 1024
	}
	if c.HandshakeTimeout == 0 {
		c.HandshakeTimeout = 5
	}
	if c.WriteTimeout <= 0 {
		c.WriteTimeout = int(defaultWriteTimeout / time.Second)
	}
	if c.MaxMessageSize <= 0 {
		c.MaxMessageSize = defaultMaxMessageSize
	}
	if c.PongWait <= 0 {
		c.PongWait = 60
	}
	if c.PingInterval <= 0 {
		c.PingInterval = (c.PongWait * 9) / 10
	}
}
