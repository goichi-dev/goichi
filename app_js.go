package goichi

import (
	"net"
)

// multiprocessSupported is false because a WebAssembly program is one process.
const multiprocessSupported = false

func getListenConfig(_ bool) net.ListenConfig {
	return net.ListenConfig{}
}

func startMonitor(_ func(pid int)) {
	// A WebAssembly program has no children.
}
