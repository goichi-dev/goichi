//go:build unix || windows

package reuse

import (
	"net"
	"syscall"
)

// look asks the system what has arrived on a connection, without waiting and
// without taking it.
type look struct {
	raw     syscall.RawConn
	ask     func(fd uintptr)
	arrived bool
}

func newLook(c net.Conn) *look {
	sc, ok := c.(syscall.Conn)
	if !ok {
		return nil
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return nil
	}
	l := &look{raw: raw}
	l.ask = l.peek
	return l
}

// now reports whether there is something to read or, where seesEnd, the
// connection has ended.
func (l *look) now() bool {
	l.arrived = true
	return l.raw.Control(l.ask) != nil || l.arrived
}
