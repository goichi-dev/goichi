package httpclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"syscall"
)

// ErrForbidden is the error for a destination the Config does not allow.
var ErrForbidden = errors.New("destination not allowed")

// reserved holds the ranges that are no public destination, and the public
// address under which Azure serves its virtual machines their secrets. IPv6
// outside 2000::/3 is refused as a whole.
var reserved = prefixes(
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
	"192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16", "198.18.0.0/15",
	"198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/3", "168.63.129.16/32",
	"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20",
)

var (
	globalV6 = netip.MustParsePrefix("2000::/3")
	nat64    = netip.MustParsePrefix("64:ff9b::/96")
)

func prefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, s := range list {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			panic(fmt.Sprintf("httpclient: AllowNetworks: %v", err))
		}
		if p.Addr().Is4In6() {
			panic(fmt.Sprintf("httpclient: AllowNetworks: write %q as an IPv4 network", s))
		}
		out[i] = p.Masked()
	}
	return out
}

func contains(list []netip.Prefix, ip netip.Addr) bool {
	for _, p := range list {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func public(ip netip.Addr) bool {
	if nat64.Contains(ip) {
		b := ip.As16()
		ip = netip.AddrFrom4([4]byte(b[12:]))
	}
	return (ip.Is4() || globalV6.Contains(ip)) && !contains(reserved, ip)
}

type dialer struct {
	hosts    []string
	networks []netip.Prefix
	net      net.Dialer
}

func newDialer(hosts, networks []string) *dialer {
	d := &dialer{networks: prefixes(networks...)}
	for _, h := range hosts {
		h = canonicalHost(h)
		if h == "" || strings.ContainsAny(strings.TrimPrefix(h, "*."), "*/:@ ") && net.ParseIP(h) == nil {
			panic(fmt.Sprintf("httpclient: AllowHosts: %q is no host name", h))
		}
		d.hosts = append(d.hosts, h)
	}
	d.net.Control = d.check
	return d
}

func canonicalHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(h), ".")
}

func (d *dialer) hostAllowed(host string) bool {
	if len(d.hosts) == 0 {
		return true
	}
	host = canonicalHost(host)
	for _, h := range d.hosts {
		if suffix, wild := strings.CutPrefix(h, "*"); host == h || wild && len(host) > len(suffix) && strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

// check runs after the name is resolved and before the connection is made, on
// the address it is made to, so a name that resolves differently the next time
// gains nothing.
func (d *dialer) check(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	ip := ap.Addr()
	if ip.Zone() == "" {
		ip = ip.Unmap()
		if public(ip) || contains(d.networks, ip) {
			return nil
		}
	}
	return fmt.Errorf("%w: %s is not a public address and not in AllowNetworks", ErrForbidden, ip)
}

func (d *dialer) dial(ctx context.Context, _, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if !d.hostAllowed(host) {
		return nil, fmt.Errorf("%w: %s is not in AllowHosts", ErrForbidden, host)
	}
	return d.net.DialContext(ctx, "tcp", addr)
}
