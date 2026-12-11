package middleware

import (
	"fmt"
	"github.com/goichi-dev/goichi/core"
	"log"
	"log/slog"
	"os"
	"strconv"
	"time"
	"unicode/utf8"
)

// LoggerConfig configures Logger.
type LoggerConfig struct {
	// Logger, when set, receives one record per request instead of the
	// standard log line: message "request" with method, path, route, status,
	// duration, ip and, when present, request_id. The level is Info, Warn for
	// 4xx and Error for 5xx. slog.New(slog.NewJSONHandler(os.Stdout, nil))
	// writes JSON lines.
	Logger *slog.Logger
	// SkipPaths are request paths left out of the log, such as "/healthz".
	SkipPaths []string
	// Skip, when it returns true, leaves the request out of the log.
	Skip func(c *core.Context) bool
}

// Logger logs one line per request through the standard log package: method,
// path, status and duration. Control characters and invalid UTF-8 in the path
// are escaped, so a request cannot forge extra log lines. The status is
// coloured only when the log output is a terminal. LoggerConfig sends the
// records to a slog.Logger instead and leaves chosen requests out.
func Logger(cfg ...LoggerConfig) core.Middleware {
	var conf LoggerConfig
	if len(cfg) > 0 {
		conf = cfg[0]
	}
	skipPaths := make(map[string]struct{}, len(conf.SkipPaths))
	for _, p := range conf.SkipPaths {
		skipPaths[p] = struct{}{}
	}
	colors := conf.Logger == nil && isTerminal(log.Writer())
	return func(next core.Handler) core.Handler {
		return func(c *core.Context) (err error) {
			start := time.Now()
			done := false
			defer func() {
				if !done {
					logRequest(c, conf, skipPaths, colors, core.StatusInternalServerError, time.Since(start))
				}
			}()
			err = next(c)
			done = true
			c.AnswerError(err)
			logRequest(c, conf, skipPaths, colors, c.RequestCtx.Response.StatusCode(), time.Since(start))
			return err
		}
	}
}

func logRequest(c *core.Context, conf LoggerConfig, skipPaths map[string]struct{}, colors bool, status int, dur time.Duration) {
	if len(skipPaths) > 0 {
		if _, ok := skipPaths[string(c.RequestCtx.Path())]; ok {
			return
		}
	}
	if conf.Skip != nil && conf.Skip(c) {
		return
	}
	if conf.Logger != nil {
		logRecord(conf.Logger, c, status, dur)
		return
	}

	method := string(c.RequestCtx.Method())
	path := logSafe(c.RequestCtx.Path())

	color, reset := "", ""
	if colors {
		color, reset = statusColor(status), "\033[0m"
	}

	log.Printf("[GoICHI] %-6s %-30s %s%d%s  %s",
		method, path, color, status, reset, formatDur(dur))
}

func logRecord(l *slog.Logger, c *core.Context, status int, dur time.Duration) {
	level := slog.LevelInfo
	switch {
	case status >= 500:
		level = slog.LevelError
	case status >= 400:
		level = slog.LevelWarn
	}
	ctx := c.Context()
	if !l.Enabled(ctx, level) {
		return
	}
	attrs := make([]slog.Attr, 0, 7)
	attrs = append(attrs,
		slog.String("method", string(c.RequestCtx.Method())),
		slog.String("path", string(c.RequestCtx.Path())),
		slog.String("route", c.Route),
		slog.Int("status", status),
		slog.Duration("duration", dur),
		slog.String("ip", c.ClientIP().String()),
	)
	if id := c.RequestCtx.Response.Header.Peek("X-Request-ID"); len(id) > 0 {
		attrs = append(attrs, slog.String("request_id", string(id)))
	}
	l.LogAttrs(ctx, level, "request", attrs...)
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
