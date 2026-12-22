package reqctx

import (
	"io"
	"net/http"
	"sync"
)

// Body is the body of a net/http request made from a fasthttp one, whose bytes
// belong to the next request once the handler has returned. After End it reads
// nothing more: http.TimeoutHandler, for one, answers while the handler inside
// it runs on.
type Body struct {
	mu   sync.Mutex
	from io.ReadCloser
}

// KeepBody replaces the body of r with one End closes, or returns nil when r
// has none.
func KeepBody(r *http.Request) *Body {
	if r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0 {
		return nil
	}
	b := &Body{from: r.Body}
	r.Body = b
	return b
}

func (b *Body) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.from == nil {
		return 0, http.ErrBodyReadAfterClose
	}
	return b.from.Read(p)
}

func (b *Body) Close() error { return nil }

// End makes every later Read fail. A nil Body has nothing to end.
func (b *Body) End() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.from = nil
	b.mu.Unlock()
}
