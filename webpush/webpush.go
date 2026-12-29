// Package webpush sends Web Push notifications to browsers, also while no page of the
// site is open. It works on a server and in a Cloudflare Worker.
//
//	push, err := webpush.New(webpush.Config{
//		PrivateKey: os.Getenv("VAPID_PRIVATE_KEY"),
//		Subject:    "mailto:admin@example.com",
//	})
//
//	err = push.Send(ctx, subscription, webpush.Message{
//		Body:    []byte(`{"title":"A new order"}`),
//		Urgency: webpush.High,
//	})
//	if errors.Is(err, webpush.ErrGone) {
//		// delete the subscription
//	}
//
// A message is encrypted for its browser (RFC 8291), so the push service in between
// cannot read it, and signed with your key (RFC 8292).
package webpush

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/goichi-dev/goichi/internal/json"
)

// The values of Message.Urgency. A device that saves its battery may wait with the less
// urgent ones.
const (
	VeryLow = "very-low"
	Low     = "low"
	Normal  = "normal"
	High    = "high"
)

// MaxBody is the most bytes Message.Body can have, which is what every push service takes.
const MaxBody = recordSize - headerSize - paddingSize - tagSize

const (
	recordSize  = 4096
	headerSize  = saltSize + 4 + 1 + pointSize
	saltSize    = 16
	pointSize   = 65
	scalarSize  = 32
	authSize    = 16
	paddingSize = 1
	tagSize     = 16

	defaultTTL  = time.Hour
	maxTTL      = 28 * 24 * time.Hour
	tokenLife   = 12 * time.Hour
	tokenRenew  = 6 * time.Hour
	maxTokens   = 64
	maxAnswer   = 64 << 10
	maxEndpoint = 4096
)

// ErrGone is the error of a subscription that has ended, because the user took the
// permission back or the browser made a new one. Delete it.
var ErrGone = errors.New("webpush: the subscription is gone")

// StatusError is the error of a push service that refused a message for another reason.
type StatusError struct {
	// Status is the status of the answer. 429 and 5xx can be tried again later.
	Status int
	// Reason is what the push service says about it, cut short.
	Reason string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("webpush: the push service answers %d: %q", e.Status, e.Reason)
}

// Config configures New.
type Config struct {
	// PrivateKey is what identifies your site to the push services, made once with NewKey
	// and kept secret: the 32 bytes in base64url, or a JWK. A subscription works with the
	// key it was made for only.
	PrivateKey string
	// Subject is where a push service can reach you: a mailto: or https: URL.
	Subject string
	// Timeout covers one Send. Defaults to 10 seconds.
	Timeout time.Duration
	// AllowHosts, when not empty, lists the only push services that are called, such as
	// "*.push.apple.com".
	AllowHosts []string
	// AllowNetworks lists the networks besides the public Internet a push service may be
	// in, such as "127.0.0.1/32" in a test. One whose URL names an address in them may use http.
	AllowNetworks []string
}

// Subscription is what PushManager.subscribe of a browser returns, as its JSON.
type Subscription struct {
	Endpoint string `json:"endpoint" validate:"required"`
	Keys     Keys   `json:"keys"`
}

// Keys are what a message is encrypted with, in base64url.
type Keys struct {
	P256dh string `json:"p256dh" validate:"required"`
	Auth   string `json:"auth" validate:"required"`
}

// Message is one notification.
type Message struct {
	// Body is what the push event of the service worker gets, up to MaxBody bytes.
	Body []byte
	// TTL is how long the push service keeps the message for a device that is off. Zero
	// means one hour, a negative one is for devices that are on only. The most is four weeks.
	TTL time.Duration
	// Urgency is one of the constants. Empty is the same as Normal.
	Urgency string
	// Topic names messages of which only the last is worth keeping for a device that is
	// off: up to 32 letters, digits, "-" and "_".
	Topic string
}

// Sender sends messages. Make one and share it.
type Sender struct {
	client  client
	key     *ecdsa.PrivateKey
	public  string
	subject string
	plain   []netip.Prefix

	mu     sync.Mutex
	tokens map[string]token
}

type token struct {
	value string
	until time.Time
}

type jwk struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	D   string `json:"d"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// NewKey returns a new private key for Config.PrivateKey.
func NewKey() (string, error) {
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(key.Bytes()), nil
}

// New returns a Sender. A malformed entry of AllowHosts or AllowNetworks panics.
func New(cfg Config) (*Sender, error) {
	key, err := parseKey(strings.TrimSpace(cfg.PrivateKey))
	if err != nil {
		return nil, fmt.Errorf("webpush: PrivateKey: %w", err)
	}
	point, err := key.PublicKey.Bytes()
	if err != nil {
		return nil, fmt.Errorf("webpush: PrivateKey: %w", err)
	}
	if !contact(cfg.Subject) {
		return nil, errors.New("webpush: Subject has to be a mailto: or https: URL")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	s := &Sender{
		client: newClient(cfg), key: key, subject: cfg.Subject, tokens: map[string]token{},
		public: base64.RawURLEncoding.EncodeToString(point),
	}
	for _, network := range cfg.AllowNetworks {
		s.plain = append(s.plain, netip.MustParsePrefix(network))
	}
	return s, nil
}

func contact(subject string) bool {
	u, err := url.Parse(subject)
	return err == nil && (u.Scheme == "mailto" && strings.Contains(u.Opaque, "@") || u.Scheme == "https" && u.Host != "")
}

func parseKey(text string) (*ecdsa.PrivateKey, error) {
	var j jwk
	if strings.HasPrefix(text, "{") {
		if json.Unmarshal([]byte(text), &j) != nil {
			return nil, errors.New("not a JWK")
		}
		if j.Kty != "EC" || j.Crv != "P-256" || j.D == "" {
			return nil, errors.New("not a private JWK of the curve P-256")
		}
		text = j.D
	}
	d, err := decode(text)
	if err != nil || len(d) != scalarSize {
		return nil, errors.New("not 32 bytes in base64url")
	}
	private, err := ecdh.P256().NewPrivateKey(d)
	if err != nil {
		return nil, errors.New("not a key of the curve P-256")
	}
	if j.X != "" || j.Y != "" {
		x, errX := decode(j.X)
		y, errY := decode(j.Y)
		if errX != nil || errY != nil || string(private.PublicKey().Bytes()[1:]) != string(x)+string(y) {
			return nil, errors.New("the public part of the JWK belongs to another key")
		}
	}
	return ecdsa.ParseRawPrivateKey(elliptic.P256(), d)
}

// decode reads base64url with and without padding.
func decode(text string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(text, "="))
}

// PublicKey is the applicationServerKey a page gives to PushManager.subscribe.
func (s *Sender) PublicKey() string { return s.public }

// Send encrypts m for the browser of the subscription and gives it to its push service.
// The error is ErrGone for a subscription to delete, a *StatusError for another refusal, and
// one of its own for a subscription that is malformed, which a client can send you: only
// https URLs are called, and no address outside the public Internet. A Worker sees only an
// address that stands in the URL, not the one a name leads to: set Config.AllowHosts there.
func (s *Sender) Send(ctx context.Context, to Subscription, m Message) error {
	origin, err := s.origin(to.Endpoint)
	if err != nil {
		return err
	}
	header, err := m.header()
	if err != nil {
		return err
	}
	body, err := seal(to.Keys, m.Body)
	if err != nil {
		return err
	}
	if header["Authorization"], err = s.authorization(origin, time.Now()); err != nil {
		return err
	}
	status, answer, err := s.client.post(ctx, to.Endpoint, header, body)
	switch {
	case err != nil:
		return fmt.Errorf("webpush: %w", err)
	case status == 404 || status == 410:
		return ErrGone
	case status < 200 || status > 299:
		return &StatusError{Status: status, Reason: strings.ToValidUTF8(string(answer[:min(len(answer), 200)]), "")}
	}
	return nil
}

// origin is whom the token for an endpoint is made out to.
func (s *Sender) origin(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || len(endpoint) > maxEndpoint || u.Host == "" || u.User != nil {
		return "", errors.New("webpush: the endpoint is not a URL")
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !s.isPlain(u.Hostname())) {
		return "", errors.New("webpush: the endpoint is not an https URL")
	}
	host := strings.TrimSuffix(strings.ToLower(u.Host), ":")
	if u.Scheme == "https" {
		host = strings.TrimSuffix(host, ":443")
	}
	return u.Scheme + "://" + host, nil
}

func (s *Sender) isPlain(host string) bool {
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	for _, network := range s.plain {
		if network.Contains(addr) {
			return true
		}
	}
	return false
}

func (m Message) header() (map[string]string, error) {
	ttl := m.TTL
	switch {
	case ttl == 0:
		ttl = defaultTTL
	case ttl < 0:
		ttl = 0
	}
	header := map[string]string{
		"TTL":              strconv.FormatInt(int64(min(ttl, maxTTL)/time.Second), 10),
		"Content-Encoding": "aes128gcm",
		"Content-Type":     "application/octet-stream",
	}
	switch m.Urgency {
	case "":
	case VeryLow, Low, Normal, High:
		header["Urgency"] = m.Urgency
	default:
		return nil, fmt.Errorf("webpush: unknown Urgency %q", m.Urgency)
	}
	if m.Topic != "" {
		if len(m.Topic) > 32 || strings.ContainsFunc(m.Topic, func(r rune) bool {
			return (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && r != '-' && r != '_'
		}) {
			return nil, errors.New(`webpush: a Topic has up to 32 letters, digits, "-" and "_"`)
		}
		header["Topic"] = m.Topic
	}
	return header, nil
}

// authorization signs who sends the message. The token of a push service is used again
// for some hours, as RFC 8292 asks for.
func (s *Sender) authorization(origin string, now time.Time) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t, ok := s.tokens[origin]; ok && now.Before(t.until) {
		return t.value, nil
	}
	claims, err := json.Marshal(map[string]any{"aud": origin, "exp": now.Add(tokenLife).Unix(), "sub": s.subject})
	if err != nil {
		return "", err
	}
	b64 := base64.RawURLEncoding
	unsigned := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + b64.EncodeToString(claims)
	sum := sha256.Sum256([]byte(unsigned))
	r, v, err := ecdsa.Sign(rand.Reader, s.key, sum[:])
	if err != nil {
		return "", err
	}
	signature := make([]byte, 2*scalarSize)
	r.FillBytes(signature[:scalarSize])
	v.FillBytes(signature[scalarSize:])
	value := "vapid t=" + unsigned + "." + b64.EncodeToString(signature) + ", k=" + s.public
	if len(s.tokens) >= maxTokens {
		clear(s.tokens)
	}
	s.tokens[origin] = token{value: value, until: now.Add(tokenRenew)}
	return value, nil
}

func seal(keys Keys, body []byte) ([]byte, error) {
	private, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return sealWith(keys, body, private, salt)
}

// sealWith is the encryption of RFC 8291 in the one record of RFC 8188.
func sealWith(keys Keys, body []byte, private *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(body) > MaxBody {
		return nil, fmt.Errorf("webpush: the body has %d bytes, more than %d", len(body), MaxBody)
	}
	point, err := decode(keys.P256dh)
	if err != nil {
		return nil, errors.New("webpush: the p256dh of the subscription is not base64url")
	}
	browser, err := ecdh.P256().NewPublicKey(point)
	if err != nil {
		return nil, errors.New("webpush: the p256dh of the subscription is not a key")
	}
	auth, err := decode(keys.Auth)
	if err != nil || len(auth) != authSize {
		return nil, errors.New("webpush: the auth of the subscription is not 16 bytes in base64url")
	}
	shared, err := private.ECDH(browser)
	if err != nil {
		return nil, err
	}
	own := private.PublicKey().Bytes()
	secret, err := hkdf.Key(sha256.New, shared, auth, "WebPush: info\x00"+string(point)+string(own), sha256.Size)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, secret, salt)
	if err != nil {
		return nil, err
	}
	key, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, headerSize+len(body)+paddingSize+tagSize)
	out = append(out, salt...)
	out = binary.BigEndian.AppendUint32(out, recordSize)
	out = append(out, pointSize)
	out = append(out, own...)
	plain := append(append(make([]byte, 0, len(body)+paddingSize), body...), 2)
	return gcm.Seal(out, nonce, plain, nil), nil
}
