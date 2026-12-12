// Package guard keeps a panic in application code that goichi runs on a
// goroutine of its own from terminating the process.
package guard

import (
	"log"
	"runtime/debug"

	"github.com/goichi-dev/goichi/internal/logtext"
)

// Log recovers a panic and logs it with its stack. Defer it directly.
func Log(where string) {
	if r := recover(); r != nil {
		log.Printf("[PANIC] %s: %v\n%s", where, logtext.Value(r), debug.Stack())
	}
}
