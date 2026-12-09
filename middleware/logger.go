package middleware

import (
	"fmt"
	"github.com/goichi-dev/goichi/core"
	"log"
	"os"
	"strconv"
	"time"
	"unicode/utf8"
)

// Logger logs one line per request through the standard log package: method,
// path, status and duration. Control characters and invalid UTF-8 in the path
// are escaped, so a request cannot forge extra log lines. The status is
// coloured only when the log output is a terminal.
func Logger() core.Middleware {
	colors := isTerminal(log.Writer())
	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			start := time.Now()
			err := next(c)
			dur := time.Since(start)

			status := c.RequestCtx.Response.StatusCode()
			method := string(c.RequestCtx.Method())
			path := logSafe(c.RequestCtx.Path())

			color, reset := "", ""
			if colors {
				color, reset = statusColor(status), "\033[0m"
			}

			log.Printf("[GoICHI] %-6s %-30s %s%d%s  %s",
				method, path, color, status, reset, formatDur(dur))

			return err
		}
	}
}

func statusColor(code int) string {
	switch {
	case code >= 500:
		return "\033[31m" // red
	case code >= 400:
		return "\033[33m" // yellow
	case code >= 300:
		return "\033[36m" // cyan
	default:
		return "\033[32m" // green
	}
}

func formatDur(d time.Duration) string {
	if d < time.Millisecond {
		return fmt.Sprintf("%.2fµs", float64(d.Microseconds()))
	}
	return fmt.Sprintf("%.2fms", float64(d.Microseconds())/1000)
}

func logSafe(b []byte) string {
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) || r == 0x2028 || r == 0x2029 ||
			(r == utf8.RuneError && size == 1) {
			q := strconv.Quote(string(b))
			return q[1 : len(q)-1]
		}
		i += size
	}
	return string(b)
}

func isTerminal(w any) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
