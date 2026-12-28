// Package outgoing holds what the clients of goichi have in common: which requests they
// refuse, where a request may go and what a redirect may take along.
package outgoing

import (
	"errors"
	"fmt"
	"net/textproto"
	"net/url"
	"strings"
)

var (
	// ErrTooLarge is the error for an answer over the limit.
	ErrTooLarge = errors.New("the response is too large")
	// ErrRedirect is the error for a redirect that is not followed.
	ErrRedirect = errors.New("redirect refused")
)

// Hop is one request on the wire; a redirect leads to the next.
type Hop struct {
	Method string
	URL    *url.URL
	Header map[string]string
	Body   []byte

	owner string
}

// Prepare checks a request. A body that is JSON gets its Content-Type here. Errors
// name owner, the package the request came to.
func Prepare(owner, method, rawURL string, header map[string]string, body []byte, isJSON bool) (*Hop, error) {
	h := &Hop{Method: method, Body: body, owner: owner}
	if h.Method == "" {
		h.Method = "GET"
	}
	if !validToken(h.Method) || h.Method == "CONNECT" {
		return nil, fmt.Errorf("%s: invalid method", owner)
	}

	var err error
	if h.URL, err = parseURL(nil, rawURL); err != nil {
		return nil, fmt.Errorf("%s: %w", owner, err)
	}

	if len(header) > 0 || isJSON {
		h.Header = make(map[string]string, len(header)+1)
	}
	for k, v := range header {
		name := textproto.CanonicalMIMEHeaderKey(k)
		switch name {
		case "Host", "Content-Length", "Transfer-Encoding", "Connection", "Upgrade", "Te", "Trailer", "Keep-Alive", "Proxy-Connection", "Expect":
			return nil, fmt.Errorf("%s: the %s header cannot be set", owner, name)
		}
		if !validToken(k) || !ValidValue(v) {
			return nil, fmt.Errorf("%s: the header %q is malformed", owner, k)
		}
		h.Header[name] = v
	}
	if isJSON && h.Header["Content-Type"] == "" {
		h.Header["Content-Type"] = "application/json"
	}
	if len(h.Body) > 0 && (h.Method == "GET" || h.Method == "HEAD") {
		return nil, fmt.Errorf("%s: a %s request has no body", owner, h.Method)
	}
	return h, nil
}

// Fail wraps err with the method and the host. The path and the query stay out, which
// may hold secrets.
func (h *Hop) Fail(err error) error {
	return fmt.Errorf("%s: %s %s: %w", h.owner, h.Method, h.URL.Host, err)
}

// IsRedirect reports whether status sends the client to its Location.
func IsRedirect(status int) bool {
	switch status {
	case 301, 302, 303, 307, 308:
		return true
	}
	return false
}

// Follow returns the request a redirect leads to, or an ErrRedirect.
func (h *Hop) Follow(status int, location string) (*Hop, error) {
	u, err := parseURL(h.URL, location)
	if err != nil {
		return nil, h.Fail(fmt.Errorf("%w: %w", ErrRedirect, err))
	}
	if h.URL.Scheme == "https" && u.Scheme != "https" {
		return nil, h.Fail(fmt.Errorf("%w: from https to http", ErrRedirect))
	}

	next := &Hop{Method: h.Method, URL: u, Header: h.Header, Body: h.Body, owner: h.owner}
	keepsMethod := status == 307 || status == 308
	if !keepsMethod && h.Method != "GET" && h.Method != "HEAD" {
		next.Method, next.Body = "GET", nil
		next.Header = make(map[string]string, len(h.Header))
		for k, v := range h.Header {
			if !strings.HasPrefix(k, "Content-") {
				next.Header[k] = v
			}
		}
	}
	if u.Scheme != h.URL.Scheme || origin(u) != origin(h.URL) {
		if len(next.Body) > 0 {
			return nil, h.Fail(fmt.Errorf("%w: it would send the body to %s", ErrRedirect, u.Host))
		}
		kept := make(map[string]string, 3)
		for _, k := range []string{"Accept", "Accept-Language", "User-Agent"} {
			if v, ok := next.Header[k]; ok {
				kept[k] = v
			}
		}
		next.Header = kept
	}
	return next, nil
}

func origin(u *url.URL) string {
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return canonicalHost(u.Hostname()) + ":" + port
}

func parseURL(base *url.URL, raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("malformed URL")
	}
	if base != nil {
		u = base.ResolveReference(u)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("the URL is not an absolute http or https URL")
	}
	if u.User != nil {
		return nil, errors.New("the URL holds a user name or password")
	}
	host := u.Hostname()
	if host == "" || u.Opaque != "" {
		return nil, errors.New("the URL has no host")
	}
	for i := range len(host) {
		if b := host[i]; !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.IndexByte("-._:", b) >= 0) {
			return nil, errors.New("the host of the URL holds a character that is not allowed; write an international name in its xn-- form")
		}
	}
	u.Fragment, u.RawFragment = "", ""
	u.RawQuery = escapeQuery(u.RawQuery)
	return u, nil
}

// escapeQuery encodes what may not stand in a request line and leaves the rest
// of the query as it was written.
func escapeQuery(q string) string {
	bad := func(c byte) bool { return c <= ' ' || c >= 0x7f }
	clean := true
	for i := range len(q) {
		if bad(q[i]) {
			clean = false
			break
		}
	}
	if clean {
		return q
	}
	var b strings.Builder
	start := 0
	for i := range len(q) {
		if bad(q[i]) {
			b.WriteString(q[start:i])
			fmt.Fprintf(&b, "%%%02X", q[i])
			start = i + 1
		}
	}
	b.WriteString(q[start:])
	return b.String()
}

func validToken(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if b := s[i]; !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.IndexByte("!#$%&'*+-.^_`|~", b) >= 0) {
			return false
		}
	}
	return true
}

// ValidValue reports whether s can stand in a header.
func ValidValue(s string) bool {
	for i := range len(s) {
		if b := s[i]; b < ' ' && b != '\t' || b == 0x7f {
			return false
		}
	}
	return true
}
