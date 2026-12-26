package core

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

const (
	headerLocation  = "Location"
	maxDecodePasses = 4
)

// Redirect sends the client to location, a path on this site such as
// "/login" or "/orders/7?tab=items". code is StatusFound (302, the default),
// StatusMovedPermanently, StatusSeeOther, StatusTemporaryRedirect or
// StatusPermanentRedirect. The response has no body.
//
// location must be a local path: it starts with a single "/". Anything else is
// refused with an error and nothing is set, so a location taken from the
// request (such as a ?next= parameter) cannot send the user to another site.
// Refused are absolute URLs ("https://evil.com", "javascript:..."), and the
// forms browsers read as another host: "//evil.com", "/\evil.com" and
// "\\evil.com", also when their slashes are percent-encoded ("/%2f%2fevil.com",
// "/%5cevil.com"). Control characters such as CR and LF are refused too, which
// keeps location from adding headers to the response. Redirect to another site
// with RedirectExternal.
func (c *Context) Redirect(location string, code ...int) error {
	status, err := redirectCode(code)
	if err != nil {
		return err
	}
	if err := checkLocalPath(location); err != nil {
		return err
	}
	c.setRedirect(location, status)
	return nil
}

// RedirectExternal sends the client to rawURL on another site, as Redirect
// does, only when the site is one of allowedHosts. rawURL must be an absolute
// http or https URL. An entry of allowedHosts is a host name ("example.com"),
// an IP address ("203.0.113.5", "::1" or "[::1]"), or either with a port
// ("example.com:8443"). The comparison ignores case; an entry without a port
// matches any port, an entry with one matches only that port (443 and 80 are
// assumed for https and http URLs that give none). Subdomains are not matched:
// list each host.
//
// It returns an error, and sets nothing, when the host is not allowed, and for
// URLs that a browser could read differently from the check: a URL with user
// information ("https://good.com@evil.com"), a backslash, a percent sign or a
// non-ASCII character in the host part, or a control character or a space
// anywhere. Give internationalised host names in their ASCII (xn--) form.
func (c *Context) RedirectExternal(rawURL string, allowedHosts []string, code ...int) error {
	status, err := redirectCode(code)
	if err != nil {
		return err
	}
	if err := checkExternalURL(rawURL, allowedHosts); err != nil {
		return err
	}
	c.setRedirect(rawURL, status)
	return nil
}

func (c *Context) setRedirect(location string, status int) {
	resp := &c.RequestCtx.Response
	resp.ResetBody()
	resp.SetStatusCode(status)
	resp.Header.Set(headerLocation, location)
}

func redirectCode(code []int) (int, error) {
	if len(code) == 0 {
		return StatusFound, nil
	}
	if len(code) > 1 {
		return 0, fmt.Errorf("goichi: redirect takes one status code, got %d", len(code))
	}
	switch code[0] {
	case StatusMovedPermanently, StatusFound, StatusSeeOther, StatusTemporaryRedirect, StatusPermanentRedirect:
		return code[0], nil
	}
	return 0, fmt.Errorf("goichi: %d is not a redirect status code", code[0])
}

// checkLocalPath accepts only a path on this site. Browsers drop tabs and
// newlines from a URL and read "\" as "/", so "/\evil.com" and "/\t/evil.com"
// mean the host evil.com; control characters are refused outright, and the
// start of the path is checked again after each round of percent-decoding in
// case something between here and the browser decodes it.
func checkLocalPath(location string) error {
	if location == "" {
		return fmt.Errorf("goichi: redirect location is empty")
	}
	if hasControl(location) {
		return fmt.Errorf("goichi: redirect location has a control character")
	}
	s := location
	for range maxDecodePasses {
		if len(s) == 0 || s[0] != '/' {
			return fmt.Errorf("goichi: redirect location %q is not a local path", withoutSecrets(location))
		}
		if len(s) > 1 && (s[1] == '/' || s[1] == '\\') {
			return fmt.Errorf("goichi: redirect location %q would leave the site", withoutSecrets(location))
		}
		d := unescapeLoose(s)
		if d == s {
			return nil
		}
		if hasControl(d) {
			return fmt.Errorf("goichi: redirect location has an encoded control character")
		}
		s = d
	}
	return fmt.Errorf("goichi: redirect location %q is encoded too many times", withoutSecrets(location))
}

// withoutSecrets is a refused URL for an error, which ends in the log: without the query
// and fragment, where a reset link has its token, and without a user name and password.
func withoutSecrets(raw string) string {
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	at := strings.LastIndexByte(raw, '@')
	if at < 0 || raw[0] == '/' && !strings.HasPrefix(raw, "//") && !strings.HasPrefix(raw, "/\\") {
		return raw
	}
	start := 0
	if i := strings.Index(raw[:at], "//"); i >= 0 {
		start = i + 2
	}
	return raw[:start] + "***" + raw[at:]
}

func checkExternalURL(rawURL string, allowedHosts []string) error {
	if rawURL == "" {
		return fmt.Errorf("goichi: redirect URL is empty")
	}
	for i := 0; i < len(rawURL); i++ {
		if b := rawURL[i]; b <= 0x20 || b == 0x7f {
			return fmt.Errorf("goichi: redirect URL has a control character or a space")
		}
	}
	lower := strings.ToLower(rawURL)
	var rest string
	switch {
	case strings.HasPrefix(lower, "https://"):
		rest = rawURL[len("https://"):]
	case strings.HasPrefix(lower, "http://"):
		rest = rawURL[len("http://"):]
	default:
		return fmt.Errorf("goichi: redirect URL %q is not an absolute http or https URL", withoutSecrets(rawURL))
	}
	authority := rest
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		authority = rest[:i]
	}
	if authority == "" {
		return fmt.Errorf("goichi: redirect URL %q has no host", withoutSecrets(rawURL))
	}
	for i := 0; i < len(authority); i++ {
		switch b := authority[i]; {
		case b == '\\', b == '@', b == '%', b >= 0x80:
			return fmt.Errorf("goichi: redirect URL %q has an ambiguous host", withoutSecrets(rawURL))
		}
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		if e, ok := errors.AsType[*url.Error](err); ok {
			err = e.Err
		}
		return fmt.Errorf("goichi: redirect URL %q is not valid: %w", withoutSecrets(rawURL), err)
	}
	if u.User != nil || u.Opaque != "" || u.Host != authority {
		return fmt.Errorf("goichi: redirect URL %q has an ambiguous host", withoutSecrets(rawURL))
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return fmt.Errorf("goichi: redirect URL %q has no host", withoutSecrets(rawURL))
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if strings.EqualFold(u.Scheme, "https") {
			port = "443"
		}
	}
	for _, entry := range allowedHosts {
		if hostAllowed(entry, host, port) {
			return nil
		}
	}
	return fmt.Errorf("goichi: redirect host %q is not allowed", u.Host)
}

func hostAllowed(entry, host, port string) bool {
	entry = strings.ToLower(strings.TrimSpace(entry))
	if entry == "" {
		return false
	}
	if h, p, err := net.SplitHostPort(entry); err == nil {
		return h == host && p == port
	}
	return strings.TrimSuffix(strings.TrimPrefix(entry, "["), "]") == host
}

func hasControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if b := s[i]; b < 0x20 || b == 0x7f {
			return true
		}
	}
	return false
}

// unescapeLoose decodes each valid %XX escape in s and keeps any other "%" as
// it is, as browsers do with a malformed escape.
func unescapeLoose(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			b.WriteByte(unhex(s[i+1])<<4 | unhex(s[i+2]))
			i += 2
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isHex(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'a' && b <= 'f' || b >= 'A' && b <= 'F'
}

func unhex(b byte) byte {
	switch {
	case b >= 'a':
		return b - 'a' + 10
	case b >= 'A':
		return b - 'A' + 10
	}
	return b - '0'
}
