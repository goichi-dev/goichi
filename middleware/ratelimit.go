package middleware

import (
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/goichi-dev/goichi/core"
)

type visitor struct {
	mu      sync.Mutex
	count   int
	resetAt time.Time
}

type rateLimiter struct {
	limit     int
	window    time.Duration
	visitors  sync.Map
	nextSweep atomic.Int64
	sweeping  atomic.Bool
}

// RateLimit allows each client at most limit requests per window and answers
// the rest with 429 and a Retry-After header. Clients are told apart by the
// address of the connection; IPv6 clients are counted per /64, since one host
// usually holds a whole /64. Every call keeps its own counters, so a stricter
// limit on one route does not share a budget with a looser one elsewhere.
//
// Behind a reverse proxy every request comes from the proxy's address, so all
// clients share one budget. A window of zero or less means one minute; a limit
// of zero or less rejects every request.
func RateLimit(limit int, window time.Duration) core.Middleware {
	if window <= 0 {
		window = time.Minute
	}
	rl := &rateLimiter{limit: limit, window: window}
	rl.nextSweep.Store(time.Now().Add(2 * window).UnixNano())

	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			now := time.Now()
			rl.maybeSweep(now)

			v := rl.visitor(clientKey(c.RequestCtx.RemoteAddr()), now)
			v.mu.Lock()
			if now.After(v.resetAt) {
				v.count = 0
				v.resetAt = now.Add(rl.window)
			}
			v.count++
			over := v.count > rl.limit
			wait := v.resetAt.Sub(now)
			v.mu.Unlock()

			if over {
				secs := int64((wait + time.Second - 1) / time.Second)
				c.RequestCtx.Response.Header.Set("Retry-After", strconv.FormatInt(max(secs, 1), 10))
				return c.Status(core.StatusTooManyRequests).JSON(map[string]string{"error": "too many requests, slow down"})
			}
			return next(c)
		}
	}
}

func (rl *rateLimiter) visitor(key netip.Addr, now time.Time) *visitor {
	if v, ok := rl.visitors.Load(key); ok {
		return v.(*visitor)
	}
	v, _ := rl.visitors.LoadOrStore(key, &visitor{resetAt: now.Add(rl.window)})
	return v.(*visitor)
}

func (rl *rateLimiter) maybeSweep(now time.Time) {
	if now.UnixNano() < rl.nextSweep.Load() || !rl.sweeping.CompareAndSwap(false, true) {
		return
	}
	rl.nextSweep.Store(now.Add(2 * rl.window).UnixNano())
	go func() {
		defer rl.sweeping.Store(false)
		rl.visitors.Range(func(key, val any) bool {
			v := val.(*visitor)
			v.mu.Lock()
			expired := now.After(v.resetAt)
			v.mu.Unlock()
			if expired {
				rl.visitors.Delete(key)
			}
			return true
		})
	}()
}

func clientKey(addr net.Addr) netip.Addr {
	var ip netip.Addr
	switch a := addr.(type) {
	case *net.TCPAddr:
		ip, _ = netip.AddrFromSlice(a.IP)
	case *net.UDPAddr:
		ip, _ = netip.AddrFromSlice(a.IP)
	default:
		if ap, err := netip.ParseAddrPort(addr.String()); err == nil {
			ip = ap.Addr()
		}
	}
	ip = ip.Unmap()
	if ip.Is6() {
		if p, err := ip.Prefix(64); err == nil {
			return p.Addr()
		}
	}
	return ip
}
