package middleware

import (
	"bytes"
	"fmt"
	"net/netip"
	"strings"

	"github.com/goichi-dev/goichi/core"
)

// AllowedHostsConfig configures AllowedHosts.
type AllowedHostsConfig struct {
	// Hosts are the names clients reach the app by: a name such as
	// "api.example.com", "*.example.com" for every name below example.com but
	// not example.com itself, or an IP address. Write them without a port: any
	// port is accepted. A name outside ASCII is written as browsers send it,
	// "xn--...".
	Hosts []string
	// AllowHostFunc decides on a host Hosts does not list, such as the domain of
	// a tenant. It gets the name in lower case without port, trailing dot or
	// brackets, and only names that can be one: letters, digits, "-", "_" and
	// dots, or an IP address. It runs on every such request, so keep it fast,
	// and must be safe for concurrent use.
	AllowHostFunc func(host string) bool
	// SkipPaths are request paths answered for any host, such as "/healthz" for
	// a health check that calls the app by its address.
	SkipPaths []string
	// ErrorHandler answers a rejected request. Defaults to 403 with a JSON error.
	ErrorHandler func(c *core.Context) error
}

// AllowedHosts answers only requests sent to one of the app's own names. Install
// it with UseAll, or Use, ahead of other middleware.
//
// It stops DNS rebinding, where a site gives its own name the address of an app
// on the visitor's machine or network and then reads the answers as its own, and
// it keeps a Host a client made up out of links, redirects and cache keys that
// are built from it. A request line that holds a whole URL is checked by the host
// in it, which HTTP puts before the Host header. It is not authentication: a client
// that is not a browser can send any Host.
//
// Behind a proxy, list the name the proxy sends. X-Forwarded-Host is not checked:
// do not build links from it.
//
// AllowedHosts panics without Hosts and AllowHostFunc, and on an entry that no
// request could match.
func AllowedHosts(cfg AllowedHostsConfig) core.Middleware {
	if len(cfg.Hosts) == 0 && cfg.AllowHostFunc == nil {
		panic("middleware: AllowedHosts needs Hosts or AllowHostFunc")
	}
	exact := make(map[string]struct{}, len(cfg.Hosts))
	var below []string
	for _, entry := range cfg.Hosts {
		name, wildcard := strings.CutPrefix(entry, "*.")
		if addr, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(name, "["), "]")); err == nil && addr.Zone() == "" && !wildcard {
			exact[addr.String()] = struct{}{}
			continue
		}
		host, ok := hostName([]byte(name))
		if !ok || strings.ContainsAny(name, ":[]") {
			panic(fmt.Sprintf("middleware: AllowedHosts entry %q is not a host name, \"*.\" and a host name, or an IP address, without scheme and port", entry))
		}
		if wildcard {
			below = append(below, "."+host)
		} else {
			exact[host] = struct{}{}
		}
	}
	skip := make(map[string]struct{}, len(cfg.SkipPaths))
	for _, p := range cfg.SkipPaths {
		skip[p] = struct{}{}
	}
	reject := cfg.ErrorHandler
	if reject == nil {
		reject = func(c *core.Context) error {
			return c.Status(core.StatusForbidden).JSON(map[string]string{"error": "host not allowed"})
		}
	}

	allowed := func(raw []byte) bool {
		if _, ok := exact[string(raw)]; ok && bytes.IndexByte(raw, ':') < 0 {
			return true
		}
		host, ok := hostName(raw)
		if !ok {
			return false
		}
		if _, ok := exact[host]; ok {
			return true
		}
		for _, suffix := range below {
			if strings.HasSuffix(host, suffix) {
				return true
			}
		}
		return cfg.AllowHostFunc != nil && cfg.AllowHostFunc(host)
	}

	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			if _, ok := skip[string(c.RequestCtx.Path())]; ok {
				return next(c)
			}
			header, target := c.RequestCtx.Request.Header.Host(), c.RequestCtx.Host()
			if !allowed(header) || !bytes.Equal(header, target) && !allowed(target) {
				return reject(c)
			}
			return next(c)
		}
	}
}

// hostName reads the host of an authority: in lower case, without port, one
// trailing dot and the brackets of an IPv6 address. It refuses what is neither an
// address nor a dotted name, so that "evil.example#.example.com" does not end in
// ".example.com".
func hostName(authority []byte) (string, bool) {
	if len(authority) > 0 && authority[0] == '[' {
		end := bytes.IndexByte(authority, ']')
		if end < 0 || !portOrNothing(authority[end+1:]) {
			return "", false
		}
		addr, err := netip.ParseAddr(string(authority[1:end]))
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return "", false
		}
		return addr.String(), true
	}
	name := authority
	if i := bytes.IndexByte(name, ':'); i >= 0 {
		if !portOrNothing(name[i:]) {
			return "", false
		}
		name = name[:i]
	}
	name = bytes.TrimSuffix(name, []byte("."))
	if len(name) == 0 || len(name) > 253 || name[0] == '.' {
		return "", false
	}
	for i, b := range name {
		switch {
		case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9', b == '-', b == '_':
		case b == '.' && i+1 < len(name) && name[i+1] != '.':
		default:
			return "", false
		}
	}
	return strings.ToLower(string(name)), true
}

func portOrNothing(b []byte) bool {
	if len(b) == 0 {
		return true
	}
	if b[0] != ':' || len(b) > 6 {
		return false
	}
	for _, d := range b[1:] {
		if d < '0' || d > '9' {
			return false
		}
	}
	return true
}
