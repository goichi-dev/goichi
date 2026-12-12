package middleware

import (
	"bytes"
	"cmp"
	"github.com/goichi-dev/goichi/core"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const unmatchedRoute = "unmatched"

var defaultBuckets = []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}

// PrometheusConfig configures NewPrometheus.
type PrometheusConfig struct {
	// Buckets are the upper bounds, in seconds, of the request duration
	// histogram, in increasing order. The bucket for everything above the last
	// one is always added. Defaults to Prometheus's default buckets, 5 ms to 10 s.
	Buckets []float64
}

// Prometheus counts requests for a Prometheus server to scrape: requests by
// method, route and status, a duration histogram by method and route, and the
// requests in flight. Labels use the registered route ("/users/:id"), not the
// path, and methods outside the standard ones are counted as OTHER, so clients
// cannot create new series at will. Requests no route matched are counted
// under route "unmatched".
type Prometheus struct {
	buckets  []float64
	inFlight atomic.Int64
	mu       sync.Mutex
	series   atomic.Pointer[map[seriesKey]*promSeries]
}

type seriesKey struct {
	method string
	route  string
}

type promSeries struct {
	buckets []atomic.Uint64
	count   atomic.Uint64
	sumNs   atomic.Int64
	codes   [600]atomic.Uint64
}

// NewPrometheus returns a collector. Install its Middleware with app.Use and
// mount its Handler, for example on GET /metrics. The handler shows every
// route and how much traffic it gets, so keep it off the public internet:
// serve it on an internal address, or behind BasicAuth or KeyAuth.
func NewPrometheus(cfg ...PrometheusConfig) *Prometheus {
	buckets := defaultBuckets
	if len(cfg) > 0 && len(cfg[0].Buckets) > 0 {
		buckets = slices.Clone(cfg[0].Buckets)
		if last := len(buckets) - 1; math.IsInf(buckets[last], 1) {
			buckets = buckets[:last]
		}
		for i, b := range buckets {
			if math.IsNaN(b) || i > 0 && b <= buckets[i-1] {
				panic("goichi: PrometheusConfig.Buckets must be in increasing order")
			}
		}
	}
	p := &Prometheus{buckets: buckets}
	m := map[seriesKey]*promSeries{}
	p.series.Store(&m)
	return p
}

// Middleware records every request that passes through it.
func (p *Prometheus) Middleware() core.Middleware {
	return func(next core.Handler) core.Handler {
		return func(c *core.Context) (err error) {
			p.inFlight.Add(1)
			start := time.Now()
			done := false
			defer func() {
				p.inFlight.Add(-1)
				code := core.StatusInternalServerError
				if done {
					code = c.RequestCtx.Response.StatusCode()
				}
				p.observe(c, code, time.Since(start))
			}()
			err = next(c)
			done = true
			c.AnswerError(err)
			return err
		}
	}
}

func (p *Prometheus) observe(c *core.Context, code int, dur time.Duration) {
	route := c.Route
	if route == "" {
		route = unmatchedRoute
	}
	s := p.get(seriesKey{method: methodLabel(c.RequestCtx.Method()), route: route})
	s.count.Add(1)
	s.sumNs.Add(int64(dur))
	secs := dur.Seconds()
	for i, b := range p.buckets {
		if secs <= b {
			s.buckets[i].Add(1)
			break
		}
	}
	if code < 0 || code >= len(s.codes) {
		code = 0
	}
	s.codes[code].Add(1)
}

func (p *Prometheus) get(k seriesKey) *promSeries {
	if s, ok := (*p.series.Load())[k]; ok {
		return s
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	old := *p.series.Load()
	if s, ok := old[k]; ok {
		return s
	}
	s := &promSeries{buckets: make([]atomic.Uint64, len(p.buckets))}
	m := maps.Clone(old)
	m[k] = s
	p.series.Store(&m)
	return s
}

// Handler writes the metrics in the Prometheus text format.
func (p *Prometheus) Handler() core.Handler {
	return func(c *core.Context) error {
		c.RequestCtx.SetContentType("text/plain; version=0.0.4; charset=utf-8")
		c.RequestCtx.SetBody(p.render())
		return nil
	}
}

func (p *Prometheus) render() []byte {
	m := *p.series.Load()
	keys := slices.SortedFunc(maps.Keys(m), func(a, b seriesKey) int {
		return cmp.Or(strings.Compare(a.route, b.route), strings.Compare(a.method, b.method))
	})
	var w bytes.Buffer

	w.WriteString("# HELP http_requests_total Requests served, by method, route and status.\n")
	w.WriteString("# TYPE http_requests_total counter\n")
	for _, k := range keys {
		s := m[k]
		for code := range s.codes {
			n := s.codes[code].Load()
			if n == 0 {
				continue
			}
			status := "other"
			if code > 0 {
				status = strconv.Itoa(code)
			}
			w.WriteString("http_requests_total{")
			writeLabels(&w, k)
			w.WriteString(`,status="`)
			w.WriteString(status)
			w.WriteString(`"} `)
			w.WriteString(strconv.FormatUint(n, 10))
			w.WriteByte('\n')
		}
	}

	w.WriteString("# HELP http_request_duration_seconds Time to serve a request, by method and route.\n")
	w.WriteString("# TYPE http_request_duration_seconds histogram\n")
	for _, k := range keys {
		s := m[k]
		var cum uint64
		for i, b := range p.buckets {
			cum += s.buckets[i].Load()
			writeBucket(&w, k, strconv.FormatFloat(b, 'g', -1, 64), cum)
		}
		count := max(s.count.Load(), cum)
		writeBucket(&w, k, "+Inf", count)
		w.WriteString("http_request_duration_seconds_sum{")
		writeLabels(&w, k)
		w.WriteString("} ")
		w.WriteString(strconv.FormatFloat(time.Duration(s.sumNs.Load()).Seconds(), 'g', -1, 64))
		w.WriteString("\nhttp_request_duration_seconds_count{")
		writeLabels(&w, k)
		w.WriteString("} ")
		w.WriteString(strconv.FormatUint(count, 10))
		w.WriteByte('\n')
	}

	w.WriteString("# HELP http_requests_in_flight Requests being served.\n")
	w.WriteString("# TYPE http_requests_in_flight gauge\n")
	w.WriteString("http_requests_in_flight ")
	w.WriteString(strconv.FormatInt(p.inFlight.Load(), 10))
	w.WriteByte('\n')
	return w.Bytes()
}

func writeBucket(w *bytes.Buffer, k seriesKey, le string, n uint64) {
	w.WriteString("http_request_duration_seconds_bucket{")
	writeLabels(w, k)
	w.WriteString(`,le="`)
	w.WriteString(le)
	w.WriteString(`"} `)
	w.WriteString(strconv.FormatUint(n, 10))
	w.WriteByte('\n')
}

func writeLabels(w *bytes.Buffer, k seriesKey) {
	w.WriteString(`method="`)
	w.WriteString(k.method)
	w.WriteString(`",route="`)
	for i := 0; i < len(k.route); i++ {
		switch ch := k.route[i]; ch {
		case '\\':
			w.WriteString(`\\`)
		case '"':
			w.WriteString(`\"`)
		case '\n':
			w.WriteString(`\n`)
		default:
			w.WriteByte(ch)
		}
	}
	w.WriteByte('"')
}

func methodLabel(m []byte) string {
	switch string(m) {
	case "GET":
		return "GET"
	case "HEAD":
		return "HEAD"
	case "POST":
		return "POST"
	case "PUT":
		return "PUT"
	case "PATCH":
		return "PATCH"
	case "DELETE":
		return "DELETE"
	case "OPTIONS":
		return "OPTIONS"
	case "CONNECT":
		return "CONNECT"
	case "TRACE":
		return "TRACE"
	}
	return "OTHER"
}
