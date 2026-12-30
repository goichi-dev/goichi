//go:build !unix && !windows

package reuse

import "net"

const seesEnd = false

type look struct{}

func newLook(net.Conn) *look { return nil }

func (*look) now() bool { return false }
