package httpclient

import (
	"context"
	"net"
	"net/netip"
	"syscall"

	"github.com/goichi-dev/goichi/internal/outgoing"
)

// ErrForbidden is the error for a destination the Config does not allow.
var ErrForbidden = outgoing.ErrForbidden

type dialer struct {
	rules *outgoing.Rules
	net   net.Dialer
}

func newDialer(hosts, networks []string) *dialer {
	d := &dialer{rules: outgoing.NewRules("httpclient", hosts, networks)}
	d.net.Control = d.check
	return d
}

// check runs after the name is resolved and before the connection is made, on
// the address it is made to, so a name that resolves differently the next time
// gains nothing.
func (d *dialer) check(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	return d.rules.CheckAddr(ap.Addr())
}

func (d *dialer) dial(ctx context.Context, _, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if err := d.rules.CheckHost(host); err != nil {
		return nil, err
	}
	return d.net.DialContext(ctx, "tcp", addr)
}
