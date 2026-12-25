package proxy

import (
	"bytes"
	"errors"
	"io"
	"log"
	"sync"
	"sync/atomic"

	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/detached"
	"github.com/goichi-dev/goichi/internal/logtext"
	"github.com/valyala/fasthttp"
)

// maxWhole is the largest answer Config.Stream still reads whole before it is
// sent on, when its length is known.
const maxWhole = 64 << 10

// streams reports whether an answer is sent on while it arrives.
func (p *Proxy) streams(h *fasthttp.ResponseHeader) bool {
	if isEventStream(h) {
		return true
	}
	size, limit := h.ContentLength(), p.cfg.MaxResponseBodySize
	return p.cfg.Stream && (size < 0 || size > maxWhole) && (limit <= 0 || size <= limit)
}

func isEventStream(h *fasthttp.ResponseHeader) bool {
	kind, _, _ := bytes.Cut(h.ContentType(), []byte(";"))
	return bytes.EqualFold(bytes.TrimSpace(kind), []byte("text/event-stream"))
}

// stream is the body of an answer that is sent on while it arrives. It owns
// the upstream's response until it is closed.
type stream struct {
	res    *fasthttp.Response
	body   io.Reader
	name   string
	capped bool
	left   int64

	stopped atomic.Bool
	closed  chan struct{}
	once    sync.Once
	done    func()
}

// sendOn makes the body of res that of the answer. done is called when it has
// ended, which is long after the handler has returned.
func (p *Proxy) sendOn(c *core.Context, res *fasthttp.Response, done func()) {
	ctx := c.RequestCtx
	s := &stream{
		res:    res,
		body:   res.BodyStream(),
		name:   string(ctx.Method()) + " " + logtext.Safe(ctx.Path()),
		closed: make(chan struct{}),
		done:   done,
	}
	if isEventStream(&res.Header) {
		server := ctx.Done()
		if copied := detached.Done(c.Context()); copied != nil {
			server = copied
		}
		go func() {
			select {
			case <-server:
				s.stopped.Store(true)
				s.interrupt()
			case <-s.closed:
			}
		}()
	} else {
		s.capped, s.left = p.cfg.MaxResponseBodySize > 0, int64(p.cfg.MaxResponseBodySize)
	}

	out := &ctx.Response
	size := res.Header.ContentLength()
	prepareHeaders(res, out)
	out.Reset()
	res.Header.CopyTo(&out.Header)
	out.SetBodyStream(s, max(size, -1))
	out.ImmediateHeaderFlush = true
	p.modify(c, out)
}

func (s *stream) Read(b []byte) (int, error) {
	n, err := s.body.Read(b)
	if s.capped {
		if s.left -= int64(n); s.left < 0 {
			n, err = 0, fasthttp.ErrBodyTooLarge
		}
	}
	if err == nil || errors.Is(err, io.EOF) {
		return n, err
	}
	if s.stopped.Load() {
		return n, io.EOF
	}
	log.Printf("[ERROR] proxy %s: the answer broke off: %v", s.name, logtext.Value(err))
	return n, err
}

// interrupt ends the connection to the upstream, also while Read waits for it.
func (s *stream) interrupt() {
	if c, ok := s.body.(interface{ CloseWithError(err error) error }); ok {
		_ = c.CloseWithError(nil)
	}
}

func (s *stream) Close() error {
	s.once.Do(func() {
		close(s.closed)
		fasthttp.ReleaseResponse(s.res) // closes the body too
		s.done()
	})
	return nil
}
