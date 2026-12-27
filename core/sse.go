package core

import (
	"bufio"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/goichi-dev/goichi/internal/detached"
	"github.com/goichi-dev/goichi/internal/json"
	"github.com/goichi-dev/goichi/internal/logtext"
)

const sseHeartbeat = 15 * time.Second

var (
	errSSEClosed  = errors.New("goichi: event stream closed")
	sseHeartbeatB = []byte(": ping\n\n")
)

// SSEEvent is one server-sent event. Data may span several lines; each line is
// sent as its own data field, so a newline in it cannot start a new field or
// event. Event and ID must not contain a line break or NUL, and Retry, when
// set, tells the browser how long to wait before reconnecting.
type SSEEvent struct {
	ID    string
	Event string
	Data  string
	Retry time.Duration
}

// SSEStream writes events to one client. It is safe for use by several
// goroutines.
type SSEStream struct {
	mu   sync.Mutex
	w    *bufio.Writer
	err  error
	gone chan struct{}
	done chan struct{}
	once sync.Once
}

// SSE answers the request with a stream of server-sent events
// (text/event-stream) and calls stream to write them. stream runs after the
// handler has returned, on its own goroutine, and the stream ends when it
// returns.
//
// stream must not use c or anything from it: the Context is reused for other
// requests once the handler returns. Read what it needs, such as a parameter or
// the Last-Event-ID header, before calling SSE.
//
// A comment line is sent every 15 seconds while the stream is open, which keeps
// proxies from closing an idle connection. Once the client has gone, Send
// returns an error and Done is closed. A stream that sends often learns of it
// at once; a silent one learns of it from the comment lines, within about 45
// seconds. A stream that waits on other work should select on Done, which is
// also closed when the server shuts down. A panic in stream ends the stream and is logged; it does not stop the
// server.
//
// Each open stream holds a connection and a goroutine for as long as it runs,
// so limit how many a client may open (with RateLimit, or by user) on routes
// reachable without authentication.
func (c *Context) SSE(stream func(s *SSEStream) error) error {
	if stream == nil {
		return errors.New("goichi: SSE needs a stream function")
	}
	ctx := c.RequestCtx
	method, path := string(ctx.Method()), string(ctx.Path())
	server := ctx.Done()
	if done := detached.Done(c.Context()); done != nil {
		server = done
	}

	h := &ctx.Response.Header
	h.SetContentType("text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	ctx.SetStatusCode(StatusOK)

	ctx.SetBodyStreamWriter(func(w *bufio.Writer) {
		s := &SSEStream{w: w, gone: make(chan struct{}), done: make(chan struct{})}
		go func() {
			select {
			case <-s.gone:
			case <-server:
			}
			close(s.done)
		}()
		stop := make(chan struct{})
		defer close(stop)
		go s.heartbeat(stop)
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[PANIC] %s %s event stream: %v\n%s", method, logtext.Safe(path), logtext.Value(r), debug.Stack())
			}
			s.close()
		}()
		if err := s.flush(); err != nil {
			return
		}
		if err := stream(s); err != nil && !errors.Is(err, errSSEClosed) {
			log.Printf("[ERROR] %s %s event stream: %v", method, logtext.Safe(path), logtext.Value(err))
		}
	})
	return nil
}

// Send writes ev and flushes it to the client. It returns an error when ev has
// an invalid Event or ID, or once the client has gone.
func (s *SSEStream) Send(ev SSEEvent) error {
	if err := checkSSEField("event", ev.Event); err != nil {
		return err
	}
	if err := checkSSEField("id", ev.ID); err != nil {
		return err
	}
	var b strings.Builder
	if ev.ID != "" {
		b.WriteString("id: ")
		b.WriteString(ev.ID)
		b.WriteByte('\n')
	}
	if ev.Event != "" {
		b.WriteString("event: ")
		b.WriteString(ev.Event)
		b.WriteByte('\n')
	}
	if ev.Retry > 0 {
		b.WriteString("retry: ")
		b.WriteString(strconv.FormatInt(ev.Retry.Milliseconds(), 10))
		b.WriteByte('\n')
	}
	data := strings.ReplaceAll(strings.ReplaceAll(ev.Data, "\r\n", "\n"), "\r", "\n")
	for line := range strings.SplitSeq(data, "\n") {
		b.WriteString("data: ")
		b.WriteString(line)
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	return s.write(b.String())
}

// SendJSON sends v encoded as JSON in the data field of an event named event
// (the browser's default "message" event when event is empty).
func (s *SSEStream) SendJSON(event string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.Send(SSEEvent{Event: event, Data: string(data)})
}

// Done is closed when the client has gone, the stream has ended, or the
// server is shutting down.
func (s *SSEStream) Done() <-chan struct{} {
	return s.done
}

func (s *SSEStream) write(p string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return errSSEClosed
	}
	if _, err := s.w.WriteString(p); err != nil {
		s.fail(err)
		return errSSEClosed
	}
	if err := s.w.Flush(); err != nil {
		s.fail(err)
		return errSSEClosed
	}
	return nil
}

func (s *SSEStream) flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.w.Flush(); err != nil {
		s.fail(err)
		return errSSEClosed
	}
	return nil
}

func (s *SSEStream) heartbeat(stop <-chan struct{}) {
	t := time.NewTicker(sseHeartbeat)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-s.gone:
			return
		case <-t.C:
			s.mu.Lock()
			if s.err == nil {
				if _, err := s.w.Write(sseHeartbeatB); err != nil {
					s.fail(err)
				} else if err := s.w.Flush(); err != nil {
					s.fail(err)
				}
			}
			s.mu.Unlock()
		}
	}
}

// fail records err and closes gone. The caller holds s.mu.
func (s *SSEStream) fail(err error) {
	s.err = err
	s.once.Do(func() { close(s.gone) })
}

func (s *SSEStream) close() {
	s.mu.Lock()
	if s.err == nil {
		s.err = errSSEClosed
	}
	s.mu.Unlock()
	s.once.Do(func() { close(s.gone) })
}

func checkSSEField(name, v string) error {
	if strings.ContainsAny(v, "\r\n\x00") {
		return fmt.Errorf("goichi: SSE %s %q contains a line break or NUL", name, v)
	}
	return nil
}
