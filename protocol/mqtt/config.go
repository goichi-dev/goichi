package mqtt

import "github.com/goichi-dev/goichi/protocol"

type MQTTConfig struct {
	protocol.ProtocolConfig
	// MaxMessageSize is the largest message, in bytes, the broker accepts from a
	// client. A larger one closes the connection. Default 256KB.
	MaxMessageSize int
	// KeepAlive is how often, in seconds, MQTTServer pings its broker. Default
	// 60. The clients of MQTTBroker choose their own.
	KeepAlive int
	// MaxQueuedMessages is how many messages the broker holds for a client that
	// is slow or away; more are dropped. Default 1000.
	MaxQueuedMessages int
	// AuthEnabled refuses every client while no token check is configured.
	AuthEnabled bool
	// AllowAnonymous lets clients on other machines connect without a token
	// when no token check is configured. Without it such a broker accepts
	// anonymous clients only from this machine. AuthEnabled overrides it.
	AllowAnonymous bool
	// MaxConnections is how many clients MQTTBroker serves at once. Default 5000.
	MaxConnections int
}

func (c *MQTTConfig) SetDefaults() {
	if c.Address == "" {
		c.Address = "0.0.0.0"
	}
	if c.Port == 0 {
		c.Port = 1883
	}
	if c.MaxMessageSize <= 0 {
		c.MaxMessageSize = 256 * 1024 // 256KB
	}
	if c.KeepAlive == 0 {
		c.KeepAlive = 60
	}
	if c.MaxQueuedMessages <= 0 {
		c.MaxQueuedMessages = 1000
	}
	if c.MaxConnections <= 0 {
		c.MaxConnections = 5000
	}
}
