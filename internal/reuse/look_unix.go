//go:build unix

package reuse

import "syscall"

const seesEnd = true

func (l *look) peek(fd uintptr) {
	var b [1]byte
	for {
		_, _, err := syscall.Recvfrom(int(fd), b[:], syscall.MSG_PEEK)
		if err != syscall.EINTR {
			l.arrived = err != syscall.EAGAIN
			return
		}
	}
}
