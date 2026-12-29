package middleware

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/goichi-dev/goichi/internal/json"
	"github.com/golang-jwt/jwt/v5"
)

const minRSABits = 2048

var (
	hmacAlgs  = []string{"HS256", "HS384", "HS512"}
	rsaAlgs   = []string{"RS256", "RS384", "RS512", "PS256", "PS384", "PS512"}
	errNoKey  = errors.New("server misconfiguration: missing JWT secret")
	curveAlgs = map[elliptic.Curve]string{elliptic.P256(): "ES256", elliptic.P384(): "ES384", elliptic.P521(): "ES512"}
)

// TokenVerifier checks a raw token and returns its claims, or a non-empty
// reason when the token is rejected.
type TokenVerifier func(raw string) (JWTClaims, string)

// JWTVerifier checks tokens against the keys and claims of a JWTConfig. Build
// it once with NewJWTVerifier; it is safe for concurrent use.
type JWTVerifier struct {
	secret []byte
	key    *verifyKey
	keys   map[string]*verifyKey
	jwks   *jwksSource
	parser *jwt.Parser
}

type verifyKey struct {
	key  crypto.PublicKey
	algs []string
}

// NewJWTVerifier checks cfg and returns a verifier for it. It fails when cfg
// has no key, mixes Secret with public keys, holds a key of an unsupported
// type or strength, or names a JWKSURL that is not https. It makes no network
// request: a JWKS is fetched when the first token needs it.
func NewJWTVerifier(cfg JWTConfig) (*JWTVerifier, error) {
	hasPublic := cfg.PublicKey != nil || len(cfg.Keys) > 0 || cfg.JWKSURL != ""
	switch {
	case cfg.Secret == "" && !hasPublic:
		return nil, errNoKey
	case cfg.Secret != "" && hasPublic:
		return nil, errors.New("jwt: set either Secret or public keys, not both")
	}

	v := &JWTVerifier{}
	var algs []string
	if cfg.Secret != "" {
		v.secret = []byte(cfg.Secret)
		algs = hmacAlgs
	}
	if cfg.PublicKey != nil {
		k, err := newVerifyKey(cfg.PublicKey)
		if err != nil {
			return nil, err
		}
		v.key = k
		algs = append(algs, k.algs...)
	}
	if len(cfg.Keys) > 0 {
		v.keys = make(map[string]*verifyKey, len(cfg.Keys))
		for _, kid := range slices.Sorted(maps.Keys(cfg.Keys)) {
			k, err := newVerifyKey(cfg.Keys[kid])
			if err != nil {
				return nil, fmt.Errorf("jwt: key %q: %w", kid, err)
			}
			v.keys[kid] = k
			algs = append(algs, k.algs...)
		}
	}
	if cfg.JWKSURL != "" {
		src, err := newJWKSSource(cfg)
		if err != nil {
			return nil, err
		}
		v.jwks = src
		algs = append(algs, asymmetricAlgs...)
	}
	slices.Sort(algs)

	opts := []jwt.ParserOption{jwt.WithValidMethods(slices.Compact(algs)), jwt.WithExpirationRequired()}
	if cfg.Issuer != "" {
		opts = append(opts, jwt.WithIssuer(cfg.Issuer))
	}
	if cfg.Audience != "" {
		opts = append(opts, jwt.WithAudience(cfg.Audience))
	}
	if cfg.Leeway > 0 {
		opts = append(opts, jwt.WithLeeway(cfg.Leeway))
	}
	v.parser = jwt.NewParser(opts...)
	return v, nil
}

func newVerifyKey(key crypto.PublicKey) (*verifyKey, error) {
	switch k := key.(type) {
	case *rsa.PublicKey:
		if k.N.BitLen() < minRSABits {
			return nil, fmt.Errorf("jwt: RSA key of %d bits, want at least %d", k.N.BitLen(), minRSABits)
		}
		return &verifyKey{key: k, algs: rsaAlgs}, nil
	case *ecdsa.PublicKey:
		alg, ok := curveAlgs[k.Curve]
		if !ok {
			return nil, errors.New("jwt: ECDSA key must use P-256, P-384 or P-521")
		}
		return &verifyKey{key: k, algs: []string{alg}}, nil
	case ed25519.PublicKey:
		if len(k) != ed25519.PublicKeySize {
			return nil, errors.New("jwt: malformed Ed25519 key")
		}
		return &verifyKey{key: k, algs: []string{"EdDSA"}}, nil
	}
	return nil, fmt.Errorf("jwt: unsupported key type %T", key)
}

// Verify parses raw and checks its signature, expiry and the configured issuer
// and audience. It returns the claims, or a non-empty reason.
func (v *JWTVerifier) Verify(raw string) (JWTClaims, string) {
	if raw == "" {
		return nil, "missing or empty token"
	}
	if json.DeepToken(raw) {
		return nil, "invalid token"
	}
	claims := jwt.MapClaims{}
	tok, err := v.parser.ParseWithClaims(raw, claims, v.keyFor)
	if err != nil || !tok.Valid {
		return nil, "invalid token"
	}
	return JWTClaims(claims), ""
}

// TokenVerifier returns v.Verify as a TokenVerifier.
func (v *JWTVerifier) TokenVerifier() TokenVerifier {
	return v.Verify
}

func (v *JWTVerifier) keyFor(t *jwt.Token) (any, error) {
	alg := t.Method.Alg()
	if v.secret != nil {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, errors.New("unexpected signing method")
		}
		return v.secret, nil
	}
	k := v.key
	if kid, ok := t.Header["kid"]; ok && (v.keys != nil || v.jwks != nil) {
		s, isString := kid.(string)
		if !isString || s == "" {
			return nil, errors.New("malformed kid")
		}
		k = v.keys[s]
		if k == nil && v.jwks != nil {
			k = v.jwks.key(s)
		}
		if k == nil {
			return nil, errors.New("unknown kid")
		}
	}
	if k == nil || !slices.Contains(k.algs, alg) {
		return nil, errors.New("unexpected signing method")
	}
	return k.key, nil
}

// ParsePublicKeyPEM reads a public key for JWTConfig.PublicKey or Keys from a
// PEM block: "PUBLIC KEY" (PKIX), "RSA PUBLIC KEY" (PKCS #1) or "CERTIFICATE",
// whose key is used.
func ParsePublicKeyPEM(data []byte) (crypto.PublicKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("jwt: no PEM block found")
	}
	switch block.Type {
	case "PUBLIC KEY":
		return x509.ParsePKIXPublicKey(block.Bytes)
	case "RSA PUBLIC KEY":
		return x509.ParsePKCS1PublicKey(block.Bytes)
	case "CERTIFICATE":
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		return cert.PublicKey, nil
	}
	return nil, fmt.Errorf("jwt: unsupported PEM block %q", block.Type)
}

// SecretVerifier returns a TokenVerifier for HMAC tokens signed with secret, or
// nil when secret is empty.
func SecretVerifier(secret string) TokenVerifier {
	if secret == "" {
		return nil
	}
	v, err := NewJWTVerifier(JWTConfig{Secret: secret})
	if err != nil {
		return nil
	}
	return v.Verify
}
