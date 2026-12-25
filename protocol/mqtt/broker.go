package mqtt

import (
	"bytes"
	"context"
	"fmt"
	"github.com/goichi-dev/goichi/internal/guard"
	"github.com/goichi-dev/goichi/internal/netutil"
	"github.com/goichi-dev/goichi/middleware"
	mqtt "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/packets"
	"log"
	"math"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
)

// maxPacketHead is what a packet may hold besides the message: the topic and
// properties, or the credentials of a CONNECT.
const maxPacketHead = 128 << 10

// authHook is the single source of truth for MQTT connection authentication.
// It reads the broker's live auth state so that precedence is unambiguous:
//   - if a JWT secret is configured, the CONNECT password MUST be a valid JWT;
//   - otherwise AuthEnabled refuses every client, AllowAnonymous accepts any,
//     and without either only clients on this machine may connect.
//
// This replaces the previous design where a permissive AllowHook could win over
// the JWT hook and silently bypass authentication.
type authHook struct {
	mqtt.HookBase
	broker *MQTTBroker
}

func (h *authHook) ID() string {
	return "goichi-auth"
}

func (h *authHook) Provides(b byte) bool {
	return bytes.Contains([]byte{
		mqtt.OnConnectAuthenticate,
		mqtt.OnACLCheck,
		mqtt.OnPublish,
	}, []byte{b})
}

func (h *authHook) OnConnectAuthenticate(cl *mqtt.Client, pk packets.Packet) bool {
	defer guard.Log("MQTT token verifier")
	verify, anyone, local := h.broker.authState()

	if verify == nil {
		return anyone || local && isLoopback(cl.Net.Remote)
	}

	// The 'Password' field in the CONNECT packet carries the JWT.
	token := string(pk.Connect.Password)
	_, errMsg := verify(token)
	return errMsg == ""
}

// OnACLCheck authorizes publish/subscribe for already-authenticated clients.
func (h *authHook) OnACLCheck(cl *mqtt.Client, topic string, write bool) bool {
	return true
}

// OnPublish drops a client whose message is over MaxMessageSize: the broker's
// own limit counts the whole packet.
func (h *authHook) OnPublish(cl *mqtt.Client, pk packets.Packet) (packets.Packet, error) {
	if !cl.Net.Inline && len(pk.Payload) > h.broker.config.MaxMessageSize {
		cl.Stop(packets.ErrPacketTooLarge)
		return pk, packets.ErrRejectPacket
	}
	return pk, nil
}

type Message struct {
	Topic    string
	QoS      int
	Retain   bool
	Payload  []byte
	ClientID string
}

type subscription struct {
	id      int
	handler mqtt.InlineSubFn
}

type MQTTBroker struct {
	config    MQTTConfig
	server    *mqtt.Server
	isRunning bool
	stopped   bool
	starting  sync.Mutex
	mu        sync.RWMutex
	listener  net.Listener
	serving   *brokerListener

	authVerify middleware.TokenVerifier
	authLookup string

	// subs maps a topic filter to the inline subscription held by the broker
	// itself, so a filter can be replaced or removed later, and registered again
	// when the broker starts again.
	subs   map[string]subscription
	subSeq int
}

func (mb *MQTTBroker) SetListener(ln net.Listener) {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	mb.listener = ln
}

// SetAuthSecret updates the live JWT secret. The auth hook reads this value on
// every CONNECT, so updates take effect immediately and cannot be bypassed.
func (mb *MQTTBroker) SetAuthSecret(secret string) {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	mb.authVerify = middleware.SecretVerifier(secret)
}

// SetAuthVerifier sets the check for tokens directly, as unified auth does for
// public-key JWT configurations. Nil disables token checks.
func (mb *MQTTBroker) SetAuthVerifier(v middleware.TokenVerifier) {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	mb.authVerify = v
}

func (mb *MQTTBroker) SetAuthLookup(lookup string) {
	mb.mu.Lock()
	defer mb.mu.Unlock()
	mb.authLookup = lookup
}

// authState returns the current token check and, for when there is none,
// whether any client or only one on this machine may connect anonymously, read
// under the broker lock.
func (mb *MQTTBroker) authState() (verify middleware.TokenVerifier, anyone, local bool) {
	mb.mu.RLock()
	defer mb.mu.RUnlock()
	if mb.config.AuthEnabled {
		return mb.authVerify, false, false
	}
	return mb.authVerify, mb.config.AllowAnonymous, true
}

func isLoopback(remote string) bool {
	addr, err := netip.ParseAddrPort(remote)
	return err == nil && addr.Addr().Unmap().IsLoopback()
}

func NewMQTTBroker(config MQTTConfig) *MQTTBroker {
	config.SetDefaults()
	mb := &MQTTBroker{config: config}
	mb.server = mb.newServer()
	return mb
}

func (mb *MQTTBroker) newServer() *mqtt.Server {
	config := mb.config
	limits := mqtt.NewDefaultServerCapabilities()
	limits.MaximumPacketSize = uint32(min(int64(config.MaxMessageSize)+maxPacketHead, math.MaxUint32))
	limits.MaximumClients = int64(config.MaxConnections)
	limits.MaximumClientWritesPending = int32(min(config.MaxQueuedMessages, math.MaxInt32))
	limits.MaximumInflight = uint16(min(config.MaxQueuedMessages, math.MaxUint16))

	server := mqtt.New(&mqtt.Options{
		Capabilities: limits,
		InlineClient: true, // Allows us to use Publish/Subscribe directly on the server object
	})

	// Exactly one auth hook governs all connections. It decides at CONNECT time
	// based on the live auth state (JWT secret vs. AllowAnonymous), so there is
	// no permissive hook that can override JWT validation.
	_ = server.AddHook(&authHook{broker: mb}, nil)

	return server
}

func (mb *MQTTBroker) GetInfo() string {
	return fmt.Sprintf("MQTT Broker (Port %d)", mb.config.Port)
}

func (mb *MQTTBroker) GetName() string {
	return "mqtt"
}

func (mb *MQTTBroker) GetPaths() []string {
	return nil
}

func (mb *MQTTBroker) Start(ctx context.Context) error {
	mb.starting.Lock()
	defer mb.starting.Unlock()
	mb.mu.Lock()
	if mb.isRunning {
		mb.mu.Unlock()
		return nil
	}
	mb.mu.Unlock()

	if !mb.config.Enabled {
		log.Printf("[MQTT] Disabled, skipping start")
		return nil
	}

	mb.mu.Lock()
	addr := net.JoinHostPort(mb.config.Address, strconv.Itoa(mb.config.Port))
	listener, err := netutil.Open(mb.listener, addr, mb.config.TLSCertFile, mb.config.TLSKeyFile)
	if err != nil {
		mb.mu.Unlock()
		return fmt.Errorf("mqtt: %w", err)
	}
	if mb.stopped {
		mb.server = mb.newServer()
		for topic, sub := range mb.subs {
			_ = mb.server.Subscribe(topic, sub.id, sub.handler)
		}
		mb.stopped = false
	}
	server := mb.server
	serving := newBrokerListener(listener, 2*int64(mb.config.MaxConnections))
	mb.serving = serving
	mb.mu.Unlock()
	if err = server.AddListener(serving); err != nil {
		_ = listener.Close()
		return err
	}

	go func() {
		err := server.Serve()
		if err != nil {
			log.Printf("[MQTT] Server error: %v", err)
		}
	}()

	mb.mu.Lock()
	mb.isRunning = true
	mb.mu.Unlock()

	log.Printf("[MQTT] Broker started on %s", addr)
	if verify, anyone, local := mb.authState(); verify == nil {
		switch {
		case anyone:
			log.Printf("[MQTT] No auth configured and AllowAnonymous set: any client may connect")
		case local:
			log.Printf("[MQTT] No auth configured: only clients on this machine may connect (set AllowAnonymous to accept others)")
		default:
			log.Printf("[MQTT] AuthEnabled without a token check: every client is refused")
		}
	}
	return nil
}

func (mb *MQTTBroker) Stop(ctx context.Context) error {
	mb.mu.Lock()
	if !mb.isRunning {
		mb.mu.Unlock()
		return nil
	}
	server, serving := mb.server, mb.serving
	mb.isRunning = false
	mb.stopped = true
	mb.listener = nil
	mb.mu.Unlock()

	// The lock is free here: the broker waits for its clients, and one that is
	// connecting reads the auth state under it.
	done := make(chan error, 1)
	go func() { done <- server.Close() }()

	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		err = ctx.Err()
		serving.conns.Close()
	}
	log.Printf("[MQTT] Broker stopped")
	return err
}

func (mb *MQTTBroker) IsRunning() bool {
	mb.mu.RLock()
	defer mb.mu.RUnlock()
	return mb.isRunning
}

func (mb *MQTTBroker) Publish(ctx context.Context, topic string, payload []byte, qos byte, retain bool) error {
	return mb.current().Publish(topic, payload, retain, qos)
}

// Subscribe registers a server-side handler for every message published to a
// topic filter, including messages the broker publishes itself. The filter may
// contain the usual MQTT wildcards ("+" and "#").
//
// Subscribing twice to the same filter replaces the previous handler.
func (mb *MQTTBroker) Subscribe(topic string, handler func(topic string, payload []byte)) error {
	if handler == nil {
		return fmt.Errorf("mqtt: subscribe %q: handler is nil", topic)
	}

	deliver := func(_ *mqtt.Client, _ packets.Subscription, pk packets.Packet) {
		defer guard.Log("MQTT subscriber")
		handler(pk.TopicName, pk.Payload)
	}

	mb.mu.Lock()
	if mb.subs == nil {
		mb.subs = make(map[string]subscription)
	}
	old, exists := mb.subs[topic]
	id := old.id
	if !exists {
		mb.subSeq++
		id = mb.subSeq
	}
	mb.subs[topic] = subscription{id: id, handler: deliver}
	server := mb.server
	mb.mu.Unlock()

	if exists {
		_ = server.Unsubscribe(topic, id)
	}
	return server.Subscribe(topic, id, deliver)
}

// Unsubscribe removes a handler previously registered with Subscribe.
func (mb *MQTTBroker) Unsubscribe(topic string) error {
	mb.mu.Lock()
	sub, ok := mb.subs[topic]
	delete(mb.subs, topic)
	server := mb.server
	mb.mu.Unlock()

	if !ok {
		return nil
	}
	return server.Unsubscribe(topic, sub.id)
}

func (mb *MQTTBroker) GetClientCount() int {
	return int(atomic.LoadInt64(&mb.current().Info.ClientsConnected))
}

func (mb *MQTTBroker) current() *mqtt.Server {
	mb.mu.RLock()
	defer mb.mu.RUnlock()
	return mb.server
}
