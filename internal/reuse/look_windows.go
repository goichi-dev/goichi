package reuse

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	seesEnd  = false
	fionread = 0x4004667f
)

func (l *look) peek(fd uintptr) {
	var waiting, n uint32
	err := windows.WSAIoctl(windows.Handle(fd), fionread, nil, 0, (*byte)(unsafe.Pointer(&waiting)), 4, &n, nil, 0)
	l.arrived = err != nil || waiting > 0
}
