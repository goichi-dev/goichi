package outgoing

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

var (
	// ErrForbidden is the error for a destination the Rules do not allow.
	ErrForbidden = errors.New("destination not allowed")

	// reserved holds the ranges that are no public destination, and the public
	// address under which Azure serves its virtual machines their secrets. IPv6
	// outside 2000::/3 is refused as a whole.
	reserved = mustPrefixes("outgoing",
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
		"192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/3", "168.63.129.16/32",
		"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20",
	)

	globalV6 = netip.MustParsePrefix("2000::/3")
	nat64    = netip.MustParsePrefix("64:ff9b::/96")
)

// Rules says where requests may go.
type Rules struct {
	hosts    []string
	networks []netip.Prefix
}

// NewRules panics on a malformed entry and names owner, the package it came to.
func NewRules(owner string, hosts, networks []string) *Rules {
	r := &Rules{networks: mustPrefixes(owner, networks...)}
	for _, h := range hosts {
		h = canonicalHost(h)
		if ip, err := netip.ParseAddr(h); h == "" || strings.ContainsAny(strings.TrimPrefix(h, "*."), "*/:@ ") && (err != nil || ip.Zone() != "") {
			panic(fmt.Sprintf("%s: AllowHosts: %q is no host name", owner, h))
		}
		r.hosts = append(r.hosts, h)
	}
	return r
}

// CheckHost returns an ErrForbidden for a host that AllowHosts does not name.
func (r *Rules) CheckHost(host string) error {
	if len(r.hosts) == 0 {
		return nil
	}
	name := canonicalHost(host)
	for _, h := range r.hosts {
		if suffix, wild := strings.CutPrefix(h, "*"); name == h || wild && len(name) > len(suffix) && strings.HasSuffix(name, suffix) {
			return nil
		}
	}
	return fmt.Errorf("%w: %s is not in AllowHosts", ErrForbidden, host)
}

// CheckAddr returns an ErrForbidden for an address that is neither public nor in
// AllowNetworks.
func (r *Rules) CheckAddr(ip netip.Addr) error {
	if ip.Zone() == "" {
		ip = ip.Unmap()
		if public(ip) || contains(r.networks, ip) {
			return nil
		}
	}
	return fmt.Errorf("%w: %s is not a public address and not in AllowNetworks", ErrForbidden, ip)
}

// CheckName does what it can for a client that cannot see the address a name leads
// to: it checks the host, an address in its place and the names of this machine. host
// is read as the fetch of a browser does, to which 2130706433 and 0x7f.1 are 127.0.0.1.
func (r *Rules) CheckName(host string) error {
	if err := r.CheckHost(host); err != nil {
		return err
	}
	name := canonicalHost(host)
	if ip, err := netip.ParseAddr(name); err == nil {
		return r.CheckAddr(ip)
	}
	if name == "localhost" || strings.HasSuffix(name, ".localhost") {
		return r.CheckAddr(netip.AddrFrom4([4]byte{127, 0, 0, 1}))
	}
	if last := name[strings.LastIndexByte(name, '.')+1:]; isNumber(last) {
		return fmt.Errorf("%w: %s is no host name and no address in its usual form", ErrForbidden, host)
	}
	return nil
}

func isNumber(s string) bool {
	digits, hex := "0123456789", false
	if s, hex = strings.CutPrefix(s, "0x"); hex {
		digits += "abcdef"
	}
	return (s != "" || hex) && strings.Trim(s, digits) == ""
}

func canonicalHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(h), ".")
}

func mustPrefixes(owner string, list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, s := range list {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			panic(fmt.Sprintf("%s: AllowNetworks: %v", owner, err))
		}
		if p.Addr().Is4In6() {
			panic(fmt.Sprintf("%s: AllowNetworks: write %q as an IPv4 network", owner, s))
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
