package core

import (
	"bytes"
	"fmt"
	"net"
	"net/netip"
	"strings"

	"github.com/valyala/fasthttp"
)

var headerForwardedFor = []byte("X-Forwarded-For")

// ProxyTrust names the reverse proxies whose word about the client address is
// believed, and the header they put it in. Build one with NewProxyTrust. A nil
// *ProxyTrust trusts nobody.
type ProxyTrust struct {
	prefixes  []netip.Prefix
	header    []byte
	headerStr string
	xff       bool
	unix      bool
}

// NewProxyTrust trusts the proxies listed in proxies, each an IP address or a
// CIDR range such as "10.0.0.0/8", or "unix" for whoever connects to a Unix socket,
// which has no address. header is the request header in which those
// proxies pass on the client address; empty means X-Forwarded-For. With
// X-Forwarded-For the list is read from the right, skipping trusted proxies,
// and the first address that is not one of them is the client. Any other
// header, such as CF-Connecting-IP or X-Real-IP, is taken to hold the single
// client address, so the proxy must replace whatever value the client sent in
// it. An entry that does not parse, or a header name holding
// anything but letters, digits and '-', is an error.
func NewProxyTrust(proxies []string, header string) (*ProxyTrust, error) {
	t := &ProxyTrust{header: headerForwardedFor, headerStr: string(headerForwardedFor), xff: true}
	if header != "" {
		for i := 0; i < len(header); i++ {
			b := header[i]
			if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '-') {
				return nil, fmt.Errorf("goichi: invalid proxy header %q", header)
			}
		}
		t.header, t.headerStr = []byte(header), header
		t.xff = bytes.EqualFold(t.header, headerForwardedFor)
	}
	for _, p := range proxies {
		p = strings.TrimSpace(p)
		if p == "unix" {
			t.unix = true
			continue
		}
		if strings.Contains(p, "/") {
			prefix, err := netip.ParsePrefix(p)
			if err != nil {
				return nil, fmt.Errorf("goichi: invalid trusted proxy %q: %w", p, err)
			}
			t.prefixes = append(t.prefixes, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(p)
		if err != nil {
			return nil, fmt.Errorf("goichi: invalid trusted proxy %q: %w", p, err)
		}
		addr = addr.WithZone("").Unmap()
		t.prefixes = append(t.prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return t, nil
}

func (t *ProxyTrust) trusted(addr netip.Addr) bool {
	if t == nil {
		return false
	}
	for _, p := range t.prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// ClientIP returns the address of the client that sent the request. It is the
// address of the connection unless that is a proxy t trusts, in which case it
// is read from the header t names. A header that is missing or does not hold a
// valid address leaves the connection's address. With a nil t this is always
// the connection's address, which a client cannot forge.
func ClientIP(ctx *fasthttp.RequestCtx, t *ProxyTrust) netip.Addr {
	peer := peerAddr(ctx.RemoteAddr())
	if !t.trustsPeer(ctx.RemoteAddr()) {
		return peer
	}
	if !t.xff {
		if addr, ok := parseAddr(ctx.Request.Header.PeekBytes(t.header)); ok {
			return addr
		}
		return peer
	}
	client := peer
	lines := ctx.Request.Header.PeekAll(t.headerStr)
	for i := len(lines) - 1; i >= 0; i-- {
		line := lines[i]
		if len(line) == 0 {
			continue
		}
		for {
			j := bytes.LastIndexByte(line, ',')
			addr, ok := parseAddr(line[j+1:])
			if !ok {
				return client
			}
			if !t.trusted(addr) {
				return addr
			}
			client = addr
			if j < 0 {
				break
			}
			line = line[:j]
		}
	}
	return client
}

// ClientIP returns the client's address; see the package function ClientIP.
// The proxies it trusts come from ServerConfig.TrustedProxies.
func (c *Context) ClientIP() netip.Addr {
	return ClientIP(c.RequestCtx, c.Proxies)
}

// FromTrustedProxy reports whether the connection comes from one of the
// proxies in ServerConfig.TrustedProxies. Only then can forwarding headers such
// as X-Forwarded-Proto be believed, and only as far as that proxy replaces what
// the client sent.
func (c *Context) FromTrustedProxy() bool {
	return c.Proxies.trustsPeer(c.RequestCtx.RemoteAddr())
}

func (t *ProxyTrust) trustsPeer(addr net.Addr) bool {
	if _, ok := addr.(*net.UnixAddr); ok {
		return t != nil && t.unix
	}
	return t.trusted(peerAddr(addr))
}

func peerAddr(addr net.Addr) netip.Addr {
	var ip netip.Addr
	switch a := addr.(type) {
	case *net.TCPAddr:
		ip, _ = netip.AddrFromSlice(a.IP)
	case *net.UDPAddr:
		ip, _ = netip.AddrFromSlice(a.IP)
	default:
		if addr != nil {
			if ap, err := netip.ParseAddrPort(addr.String()); err == nil {
				ip = ap.Addr()
			}
		}
	}
	return ip.WithZone("").Unmap()
}

func parseAddr(b []byte) (netip.Addr, bool) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(string(b))
	if err != nil {
		ap, perr := netip.ParseAddrPort(string(b))
		if perr != nil {
			return netip.Addr{}, false
		}
		addr = ap.Addr()
	}
	return addr.WithZone("").Unmap(), true
}
