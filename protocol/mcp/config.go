package mcp

import "github.com/goichi-dev/goichi/protocol"

// MCPConfig configures the Model Context Protocol server.
//
// MCPServer speaks JSON-RPC over a raw TCP connection, not HTTP, so it always
// opens its own listener and is never mounted on the shared HTTP router. To
// serve the same tools to clients that connect by URL, wrap it in an HTTPServer.
type MCPConfig struct {
	protocol.ProtocolConfig

	// MaxToolCount caps how many tools may be registered. Default 100.
	MaxToolCount int

	// MaxResourceCount caps how many resources may be registered. Default 100.
	MaxResourceCount int

	// Timeout is the deadline in seconds for one tool call, how long a client
	// may stay silent between requests, and how long it may take to accept an
	// answer. Default 30, negative for no limit.
	Timeout int

	// MaxRequestBytes caps the size of a single JSON-RPC request to prevent
	// memory-exhaustion DoS. Default 1MB.
	MaxRequestBytes int64

	// RequireAuth rejects all requests until the client authenticates. Implied
	// automatically when a unified auth secret is configured.
	RequireAuth bool

	// AllowAnonymous serves clients on other machines when no auth is
	// configured. Without it such a server answers only clients on this
	// machine.
	AllowAnonymous bool
}

func (c *MCPConfig) SetDefaults() {
	if c.Address == "" {
		c.Address = "0.0.0.0"
	}
	if c.Port == 0 {
		c.Port = 8083
	}
	if c.MaxToolCount == 0 {
		c.MaxToolCount = 100
	}
	if c.MaxResourceCount == 0 {
		c.MaxResourceCount = 100
	}
	if c.Timeout == 0 {
		c.Timeout = 30
	}
	if c.MaxRequestBytes <= 0 {
		c.MaxRequestBytes = 1 << 20 // 1MB
	}
}
