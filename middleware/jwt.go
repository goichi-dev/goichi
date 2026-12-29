package middleware

import (
	"crypto"
	"errors"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/json"
	"github.com/goichi-dev/goichi/internal/netutil"
	"github.com/golang-jwt/jwt/v5"
)

// JWTClaims is the decoded payload of a JSON Web Token.
type JWTClaims map[string]any

// JWTConfig configures token verification: HMAC with Secret, or a public key
// for tokens signed by an identity provider. Set one or the other.
type JWTConfig struct {
	// Secret is the HMAC key; tokens must be signed with HS256, HS384 or HS512.
	Secret string

	// PublicKey verifies tokens signed with a private key: an *rsa.PublicKey
	// of at least 2048 bits (RS256-512, PS256-512), an *ecdsa.PublicKey on
	// P-256, P-384 or P-521 (ES256, ES384, ES512) or an ed25519.PublicKey
	// (EdDSA). Only the algorithms of the key's type are accepted, so an HMAC
	// token signed with the public key as its secret is rejected.
	// ParsePublicKeyPEM reads a key from PEM.
	PublicKey crypto.PublicKey

	// Keys maps key IDs to public keys, for providers that rotate keys: a
	// token's "kid" header picks its key, and a token naming an unknown kid is
	// rejected. A token without a kid is checked against PublicKey.
	Keys map[string]crypto.PublicKey

	// JWKSURL is the https address of an identity provider's JSON Web Key
	// Set, such as https://auth.example.com/.well-known/jwks.json. Tokens are
	// checked against its signing keys, picked by "kid". The set is fetched
	// when the first token needs it, fetched again in the background after
	// JWKSRefresh, and at once (at most once a minute) when a token names a kid
	// it does not hold, so a key rotation is picked up without a restart.
	// Keys are held to the same rules as PublicKey. A failed fetch keeps the
	// keys already held and is logged.
	JWKSURL string
	// JWKSRefresh is how long a fetched key set is used before it is fetched
	// again, at least a minute. Defaults to one hour.
	JWKSRefresh time.Duration
	// JWKSClient fetches JWKSURL. Defaults to a client with a 10-second
	// timeout that follows only https redirects.
	JWKSClient *http.Client

	// Issuer, when set, must equal the token's "iss" claim. When empty, as from an
	// environment variable that is not set, the issuer is not checked.
	Issuer string
	// Audience, when set, must be one of the token's "aud" values. When empty it is
	// not checked, and a token the same issuer signed for another application is
	// accepted: set it whenever the key is shared, as with JWKSURL.
	Audience string
	// Leeway tolerates clock skew between the token's issuer and this server
	// when checking "exp", "nbf" and "iat".
	Leeway time.Duration

	// TokenLookup names where to read the token, as "source:key" — one of
	// "header:Authorization", "query:token" or "cookie:session". Defaults to
	// "header:Authorization".
	TokenLookup  string
	ErrorHandler func(c *core.Context, reason string) error
}

// Enabled reports whether cfg holds a key to verify tokens with.
func (cfg JWTConfig) Enabled() bool {
	return cfg.Secret != "" || cfg.PublicKey != nil || len(cfg.Keys) > 0 || cfg.JWKSURL != ""
}

// JWT rejects requests without a valid token and stores the claims on the
// context, where Context.JWT reads them. It panics when cfg holds an invalid
// key or mixes Secret with public keys; with no key at all every request is
// rejected.
func JWT(cfg JWTConfig) core.Middleware {
	if cfg.TokenLookup == "" {
		cfg.TokenLookup = "header:Authorization"
	}
	if cfg.ErrorHandler == nil {
		cfg.ErrorHandler = func(c *core.Context, reason string) error {
			c.RequestCtx.SetStatusCode(core.StatusUnauthorized)
			return core.WriteJSONError(c.RequestCtx, reason)
		}
	}

	verifier, err := NewJWTVerifier(cfg)
	if errors.Is(err, errNoKey) {
		return func(next core.Handler) core.Handler {
			return func(c *core.Context) error {
				return cfg.ErrorHandler(c, errNoKey.Error())
			}
		}
	}
	if err != nil {
		panic(err)
	}

	// A TokenLookup without a "source:key" separator is a configuration error;
	// fall back to the default rather than panicking at request time.
	if !strings.Contains(cfg.TokenLookup, ":") {
		cfg.TokenLookup = "header:Authorization"
	}

	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			raw := ExtractToken(c, cfg.TokenLookup)

			if raw == "" {
				return cfg.ErrorHandler(c, "missing or empty token")
			}

			claimsMap, errMsg := verifier.Verify(raw)
			if errMsg != "" {
				return cfg.ErrorHandler(c, errMsg)
			}
			c.SetJWT(claimsMap)
			return next(c)
		}
	}
}

// JWTEncode signs whatever claims the handler left on the context and returns
// them in the Authorization response header.
func JWTEncode(cfg JWTConfig) core.Middleware {
	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			if err := next(c); err != nil {
				return err
			}
			claims := c.JWT()
			if claims == nil {
				return nil
			}
			s, err := EncodeJWT(claims, cfg.Secret)
			if err != nil {
				return err
			}
			c.RequestCtx.Response.Header.Set("Authorization", "Bearer "+s)
			return nil
		}
	}
}

// ValidateJWT parses and validates an HMAC-signed token, returning the claims
// or a non-empty error message. The signing method is pinned to HMAC (rejecting
// "alg":"none" and asymmetric-key confusion attacks) and a valid expiration is
// required. This is the single source of truth used by every protocol.
func ValidateJWT(raw, secret string) (JWTClaims, string) {
	if secret == "" {
		return nil, "server misconfiguration: missing JWT secret"
	}
	if raw == "" {
		return nil, "missing or empty token"
	}
	if json.DeepToken(raw) {
		return nil, "invalid token"
	}
	tok, err := jwt.Parse(raw, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, errors.New("unexpected signing method")
		}
		return []byte(secret), nil
	}, jwt.WithValidMethods([]string{"HS256", "HS384", "HS512"}), jwt.WithExpirationRequired())
	if err != nil || !tok.Valid {
		return nil, "invalid token"
	}
	claimsMap := make(JWTClaims)
	if mc, ok := tok.Claims.(jwt.MapClaims); ok {
		maps.Copy(claimsMap, mc)
	}
	return claimsMap, ""
}

// ExtractToken pulls a raw token from a request following a "source:key" lookup
// spec (e.g. "header:Authorization" or "query:token"). The "Bearer " prefix, in
// any case, is stripped for header lookups.
func ExtractToken(c *core.Context, lookup string) string {
	if lookup == "" {
		lookup = "header:Authorization"
	}
	parts := strings.SplitN(lookup, ":", 2)
	if len(parts) != 2 {
		return ""
	}
	switch parts[0] {
	case "header":
		val := string(c.RequestCtx.Request.Header.Peek(parts[1]))
		return netutil.BearerToken(val)
	case "query":
		return string(c.RequestCtx.QueryArgs().Peek(parts[1]))
	case "cookie":
		return string(c.RequestCtx.Request.Header.Cookie(parts[1]))
	}
	return ""
}

// DefaultTokenTTL is the lifetime given to tokens minted by EncodeJWT when the
// claims carry no "exp" of their own. ValidateJWT rejects tokens without an
// expiry, so a default is required for the two to round-trip.
const DefaultTokenTTL = time.Hour

// EncodeJWT signs claims with HS256. An "exp" claim is added when absent so the
// result passes ValidateJWT; supply your own "exp" to override the lifetime.
func EncodeJWT(claims JWTClaims, secret string) (string, error) {
	return EncodeJWTWithTTL(claims, secret, DefaultTokenTTL)
}

// EncodeJWTWithTTL signs claims with HS256, expiring after ttl. A non-positive
// ttl falls back to DefaultTokenTTL. An "exp" already present in claims wins.
func EncodeJWTWithTTL(claims JWTClaims, secret string, ttl time.Duration) (string, error) {
	if secret == "" {
		return "", errors.New("jwt: missing secret")
	}
	if ttl <= 0 {
		ttl = DefaultTokenTTL
	}

	mc := jwt.MapClaims{}
	maps.Copy(mc, claims)
	now := time.Now()
	if _, ok := mc["exp"]; !ok {
		mc["exp"] = jwt.NewNumericDate(now.Add(ttl))
	}
	if _, ok := mc["iat"]; !ok {
		mc["iat"] = jwt.NewNumericDate(now)
	}

	t := jwt.NewWithClaims(jwt.SigningMethodHS256, mc)
	return t.SignedString([]byte(secret))
}

// DecodeJWT validates tokenStr and returns its claims, or a non-empty message
// describing why it was rejected.
func DecodeJWT(tokenStr, secret string) (JWTClaims, string) {
	return ValidateJWT(tokenStr, secret)
}
