package middleware

import (
	"github.com/goichi-dev/goichi/core"
	"log"
	"sync"
	"sync/atomic"
	"time"
)

var (
	totalRequests  uint64
	activeRequests int64
)

// Metrics returns a middleware that tracks basic request statistics
func Metrics() core.Middleware {
	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			atomic.AddUint64(&totalRequests, 1)
			atomic.AddInt64(&activeRequests, 1)
			defer atomic.AddInt64(&activeRequests, -1)

			return next(c)
		}
	}
}

// GetStats returns the current global request statistics
func GetStats() (total uint64, active int64) {
	return atomic.LoadUint64(&totalRequests), atomic.LoadInt64(&activeRequests)
}

// StatsLogger logs the request statistics every interval until the returned
// function is called. An interval of zero or less means one minute.
func StatsLogger(interval time.Duration) (stop func()) {
	if interval <= 0 {
		interval = time.Minute
	}
	done := make(chan struct{})
	var once sync.Once
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				total, active := GetStats()
				log.Printf("[Metrics] Total Requests: %d, Active: %d", total, active)
			case <-done:
				return
			}
		}
	}()
	return func() { once.Do(func() { close(done) }) }
}
