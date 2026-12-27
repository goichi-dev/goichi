package middleware

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/goichi-dev/goichi/internal/json"
	"github.com/goichi-dev/goichi/internal/logtext"
)

const (
	defaultJWKSRefresh = time.Hour
	jwksMinInterval    = time.Minute
	jwksRetryEmpty     = 5 * time.Second
	jwksMaxBody        = 1 << 20
	jwksTimeout        = 10 * time.Second
)

var (
	asymmetricAlgs = []string{"RS256", "RS384", "RS512", "PS256", "PS384", "PS512", "ES256", "ES384", "ES512", "EdDSA"}
	jwkCurves      = map[string]elliptic.Curve{"P-256": elliptic.P256(), "P-384": elliptic.P384(), "P-521": elliptic.P521()}
)

type jwksSet struct {
	keys    map[string]*verifyKey
	fetched time.Time
}

type jwksCall struct {
	done chan struct{}
}

type jwksSource struct {
	url string
	// shown is url without a password and the query, for the log.
	shown   string
	client  *http.Client
	refresh time.Duration

	set         atomic.Pointer[jwksSet]
	mu          sync.Mutex
	inflight    *jwksCall
	lastAttempt time.Time
}

type jwk struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

func newJWKSSource(cfg JWTConfig) (*jwksSource, error) {
	u, err := url.Parse(cfg.JWKSURL)
	if err != nil || u.Host == "" {
		return nil, errors.New("jwt: JWKSURL is not an absolute URL")
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !isLoopbackHost(u.Hostname())) {
		return nil, errors.New("jwt: JWKSURL must use https (http is allowed only for loopback hosts)")
	}
	client := cfg.JWKSClient
	if client == nil {
		client = &http.Client{
			Timeout: jwksTimeout,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if req.URL.Scheme != "https" || len(via) >= 5 {
					return errors.New("jwt: refusing JWKS redirect")
				}
				return nil
			},
		}
	}
	refresh := cfg.JWKSRefresh
	if refresh <= 0 {
		refresh = defaultJWKSRefresh
	}
	return &jwksSource{url: cfg.JWKSURL, shown: u.Scheme + "://" + u.Host + u.EscapedPath(), client: client, refresh: refresh}, nil
}

func isLoopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func (s *jwksSource) key(kid string) *verifyKey {
	set := s.set.Load()
	if set != nil {
		if time.Since(set.fetched) >= s.refresh {
			s.refreshAsync()
		}
		if k := set.keys[kid]; k != nil {
			return k
		}
	}
	if set = s.refreshNow(); set != nil {
		return set.keys[kid]
	}
	return nil
}

func (s *jwksSource) refreshAsync() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inflight != nil || time.Since(s.lastAttempt) < jwksMinInterval {
		return
	}
	call := s.start()
	go s.run(call)
}

func (s *jwksSource) refreshNow() *jwksSet {
	s.mu.Lock()
	call := s.inflight
	if call == nil {
		wait := jwksMinInterval
		if s.set.Load() == nil {
			wait = jwksRetryEmpty
		}
		if time.Since(s.lastAttempt) < wait {
			s.mu.Unlock()
			return s.set.Load()
		}
		call = s.start()
		s.mu.Unlock()
		s.run(call)
	} else {
		s.mu.Unlock()
		<-call.done
	}
	return s.set.Load()
}

func (s *jwksSource) start() *jwksCall {
	call := &jwksCall{done: make(chan struct{})}
	s.inflight = call
	s.lastAttempt = time.Now()
	return call
}

func (s *jwksSource) run(call *jwksCall) {
	keys, err := s.fetch()
	if err != nil {
		if e, ok := errors.AsType[*url.Error](err); ok {
			err = e.Err
		}
		log.Printf("[goichi] JWKS %s: %v", s.shown, logtext.Value(err))
	} else {
		s.set.Store(&jwksSet{keys: keys, fetched: time.Now()})
	}
	s.mu.Lock()
	s.inflight = nil
	s.mu.Unlock()
	close(call.done)
}

func (s *jwksSource) fetch() (map[string]*verifyKey, error) {
	req, err := http.NewRequest(http.MethodGet, s.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, jwksMaxBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > jwksMaxBody {
		return nil, errors.New("key set larger than 1 MiB")
	}
	var doc struct {
		Keys []jwk `json:"keys"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("invalid key set: %w", err)
	}
	keys := make(map[string]*verifyKey, len(doc.Keys))
	for _, j := range doc.Keys {
		if j.Kid == "" || (j.Use != "" && j.Use != "sig") {
			continue
		}
		k, err := j.verifyKey()
		if err != nil {
			continue
		}
		keys[j.Kid] = k
	}
	if len(keys) == 0 {
		return nil, errors.New("no usable signing keys")
	}
	return keys, nil
}

func (j jwk) verifyKey() (*verifyKey, error) {
	var k *verifyKey
	var err error
	switch j.Kty {
	case "RSA":
		n, errN := b64Int(j.N)
		e, errE := b64Int(j.E)
		if errN != nil || errE != nil || !e.IsInt64() || e.Int64() < 3 || e.Int64() > 1<<31-1 {
			return nil, errors.New("malformed RSA key")
		}
		k, err = newVerifyKey(&rsa.PublicKey{N: n, E: int(e.Int64())})
	case "EC":
		curve, ok := jwkCurves[j.Crv]
		if !ok {
			return nil, errors.New("unsupported curve")
		}
		x, errX := base64.RawURLEncoding.DecodeString(j.X)
		y, errY := base64.RawURLEncoding.DecodeString(j.Y)
		size := (curve.Params().BitSize + 7) / 8
		if errX != nil || errY != nil || len(x) != size || len(y) != size {
			return nil, errors.New("malformed EC key")
		}
		pub, perr := ecdsa.ParseUncompressedPublicKey(curve, append(append([]byte{4}, x...), y...))
		if perr != nil {
			return nil, perr
		}
		k, err = newVerifyKey(pub)
	case "OKP":
		x, derr := base64.RawURLEncoding.DecodeString(j.X)
		if j.Crv != "Ed25519" || derr != nil {
			return nil, errors.New("unsupported OKP key")
		}
		k, err = newVerifyKey(ed25519.PublicKey(x))
	default:
		return nil, errors.New("unsupported key type")
	}
	if err != nil {
		return nil, err
	}
	if j.Alg != "" {
		if !slices.Contains(k.algs, j.Alg) {
			return nil, errors.New("alg does not match key")
		}
		k.algs = []string{j.Alg}
	}
	return k, nil
}

func b64Int(s string) (*big.Int, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(b) == 0 {
		return nil, errors.New("malformed integer")
	}
	return new(big.Int).SetBytes(b), nil
}
