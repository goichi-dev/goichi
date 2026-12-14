package middleware

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strconv"
	"time"

	"github.com/goichi-dev/goichi/core"
)

const defaultWebhookTolerance = 5 * time.Minute

// WebhookScheme checks the signature of one webhook request against one
// secret. now and tolerance bound the timestamp of schemes that sign one.
type WebhookScheme func(c *core.Context, secret []byte, now time.Time, tolerance time.Duration) bool

// WebhookConfig configures Webhook.
type WebhookConfig struct {
	// Secrets are the signing secrets. A request signed with any of them is
	// accepted, so a secret can be rotated without downtime. Webhook panics
	// without one.
	Secrets []string
	// Scheme is how the sender signs. Defaults to WebhookStandard.
	Scheme WebhookScheme
	// Tolerance is how far a signed timestamp may be from now, either way.
	// Defaults to five minutes.
	Tolerance time.Duration
	// ErrorHandler answers a rejected request. Defaults to 401 with a JSON
	// error that does not say what was wrong.
	ErrorHandler func(c *core.Context) error
}

// Webhook accepts a request only when it carries a valid signature of its
// body, made with one of Secrets the way Scheme says, and answers the rest
// with 401. Signatures are compared in constant time.
//
// The body is checked as it arrived, so place Webhook before anything that
// changes it. A multipart body cannot be checked, since fasthttp keeps only
// its form. Schemes without a timestamp (GitHub, LINE) cannot tell a replayed
// request from the first: use the delivery ID the sender puts in a header to
// drop repeats, for example with Idempotency.
func Webhook(cfg WebhookConfig) core.Middleware {
	var secrets [][]byte
	for _, s := range cfg.Secrets {
		if s != "" {
			secrets = append(secrets, []byte(s))
		}
	}
	if len(secrets) == 0 {
		panic("middleware: Webhook needs a secret")
	}
	scheme := cfg.Scheme
	if scheme == nil {
		scheme = WebhookStandard
	}
	tolerance := cfg.Tolerance
	if tolerance <= 0 {
		tolerance = defaultWebhookTolerance
	}
	reject := cfg.ErrorHandler
	if reject == nil {
		reject = func(c *core.Context) error {
			return c.Status(core.StatusUnauthorized).JSON(map[string]string{"error": "invalid webhook signature"})
		}
	}

	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			if len(c.RequestCtx.Request.Header.MultipartFormBoundary()) > 0 {
				return reject(c)
			}
			now := time.Now()
			for _, s := range secrets {
				if scheme(c, s, now, tolerance) {
					c.SetPrivate()
					return next(c)
				}
			}
			return reject(c)
		}
	}
}

func hmacSHA256(key []byte, parts ...[]byte) []byte {
	m := hmac.New(sha256.New, key)
	for _, p := range parts {
		m.Write(p)
	}
	return m.Sum(nil)
}

// singleHeader returns the one value of name, or nil when it is missing or sent
// more than once.
func singleHeader(c *core.Context, name string) []byte {
	all := c.RequestCtx.Request.Header.PeekAll(name)
	if len(all) != 1 {
		return nil
	}
	return all[0]
}

func freshTimestamp(raw []byte, now time.Time, tolerance time.Duration) bool {
	if len(raw) == 0 || len(raw) > 12 {
		return false
	}
	for _, b := range raw {
		if b < '0' || b > '9' {
			return false
		}
	}
	ts, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil {
		return false
	}
	d := now.Sub(time.Unix(ts, 0))
	return d <= tolerance && d >= -tolerance
}

func hexEqual(sig []byte, want []byte) bool {
	got := make([]byte, hex.DecodedLen(len(sig)))
	if n, err := hex.Decode(got, sig); err != nil || n != len(want) {
		return false
	}
	return hmac.Equal(got, want)
}

func base64Equal(sig []byte, want []byte) bool {
	got := make([]byte, base64.StdEncoding.DecodedLen(len(sig)))
	n, err := base64.StdEncoding.Strict().Decode(got, sig)
	return err == nil && n == len(want) && hmac.Equal(got[:n], want)
}

// WebhookStandard checks Standard Webhooks (standardwebhooks.com, used by
// Svix and others): webhook-id, webhook-timestamp and webhook-signature, a
// space-separated list of "v1,<base64>" over "id.timestamp.body". A secret
// written as "whsec_<base64>" is decoded first.
func WebhookStandard(c *core.Context, secret []byte, now time.Time, tolerance time.Duration) bool {
	id := singleHeader(c, "webhook-id")
	ts := singleHeader(c, "webhook-timestamp")
	sigs := singleHeader(c, "webhook-signature")
	if len(id) == 0 || len(sigs) == 0 || !freshTimestamp(ts, now, tolerance) {
		return false
	}
	if rest, ok := bytes.CutPrefix(secret, []byte("whsec_")); ok {
		key, err := base64.StdEncoding.DecodeString(string(rest))
		if err != nil || len(key) == 0 {
			return false
		}
		secret = key
	}
	want := hmacSHA256(secret, id, []byte{'.'}, ts, []byte{'.'}, c.RequestCtx.PostBody())
	ok := false
	for sig := range bytes.FieldsSeq(sigs) {
		if v, found := bytes.CutPrefix(sig, []byte("v1,")); found && base64Equal(v, want) {
			ok = true
		}
	}
	return ok
}

// WebhookGitHub checks GitHub's X-Hub-Signature-256: "sha256=<hex>" over the
// body. It signs no timestamp; drop repeats by X-GitHub-Delivery.
func WebhookGitHub(c *core.Context, secret []byte, _ time.Time, _ time.Duration) bool {
	sig, ok := bytes.CutPrefix(singleHeader(c, "X-Hub-Signature-256"), []byte("sha256="))
	return ok && hexEqual(sig, hmacSHA256(secret, c.RequestCtx.PostBody()))
}

// WebhookStripe checks Stripe-Signature: "t=<timestamp>,v1=<hex>,..." over
// "timestamp.body"; any v1 may match.
func WebhookStripe(c *core.Context, secret []byte, now time.Time, tolerance time.Duration) bool {
	header := singleHeader(c, "Stripe-Signature")
	var ts []byte
	var sigs [][]byte
	for part := range bytes.SplitSeq(header, []byte{','}) {
		k, v, found := bytes.Cut(bytes.TrimSpace(part), []byte{'='})
		switch {
		case !found:
		case string(k) == "t":
			if ts != nil {
				return false
			}
			ts = v
		case string(k) == "v1":
			sigs = append(sigs, v)
		}
	}
	if len(sigs) == 0 || !freshTimestamp(ts, now, tolerance) {
		return false
	}
	want := hmacSHA256(secret, ts, []byte{'.'}, c.RequestCtx.PostBody())
	ok := false
	for _, sig := range sigs {
		if hexEqual(sig, want) {
			ok = true
		}
	}
	return ok
}

// WebhookSlack checks X-Slack-Signature: "v0=<hex>" over
// "v0:timestamp:body", with the timestamp in X-Slack-Request-Timestamp.
func WebhookSlack(c *core.Context, secret []byte, now time.Time, tolerance time.Duration) bool {
	ts := singleHeader(c, "X-Slack-Request-Timestamp")
	sig, ok := bytes.CutPrefix(singleHeader(c, "X-Slack-Signature"), []byte("v0="))
	if !ok || !freshTimestamp(ts, now, tolerance) {
		return false
	}
	return hexEqual(sig, hmacSHA256(secret, []byte("v0:"), ts, []byte{':'}, c.RequestCtx.PostBody()))
}

// WebhookLINE checks the LINE Messaging API's x-line-signature: the base64
// HMAC-SHA256 of the body with the channel secret. It signs no timestamp; drop
// repeats by the webhookEventId of each event.
func WebhookLINE(c *core.Context, secret []byte, _ time.Time, _ time.Duration) bool {
	sig := singleHeader(c, "x-line-signature")
	return len(sig) > 0 && base64Equal(sig, hmacSHA256(secret, c.RequestCtx.PostBody()))
}
