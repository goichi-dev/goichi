//go:build js && wasm

package workers

import (
	stdjson "encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strconv"
	"strings"
	"syscall/js"
	"time"

	"github.com/goichi-dev/goichi/internal/json"
	"github.com/goichi-dev/goichi/internal/logtext"
)

const (
	maxMessages  = 100
	maxBatchSize = 256_000
	messageExtra = 100 // what Cloudflare counts on top of a message
	maxMessage   = 128_000 - messageExtra
	maxSafe      = 1 << 53
)

// Queue sends messages of type T to a queue of Cloudflare, as JSON. It may be a package
// variable.
type Queue[T any] struct {
	binding string
}

// Message is a message of a queue that Config.Queue gets.
type Message struct {
	// Queue is the name of the queue, for a Worker that reads several.
	Queue string
	ID    string
	// Attempts counts how often the message was delivered, from 1.
	Attempts int
	// Time is when it was sent.
	Time time.Time
	body []byte
}

// NewQueue returns the queue of an entry under queues.producers in the wrangler
// configuration, by the name of its binding. A binding that is missing is an error of
// Send.
func NewQueue[T any](binding string) *Queue[T] {
	if binding == "" {
		panic("workers: NewQueue needs a binding")
	}
	return &Queue[T]{binding: binding}
}

// Send puts messages in the queue. A message may have 127,900 bytes of JSON and no integer
// above 2^53, which JavaScript would round: either is an error before anything is sent. Over 100 messages or
// 256 KB go in several requests, of which the first can succeed when a later one fails.
func (q *Queue[T]) Send(messages ...T) error {
	bodies := make([]any, len(messages))
	for i, m := range messages {
		b, err := json.Marshal(m)
		if err != nil {
			return fmt.Errorf("workers: Queue.Send: message %d: %w", i, err)
		}
		if len(b) > maxMessage {
			return fmt.Errorf("workers: Queue.Send: message %d has %d bytes, more than %d", i, len(b), maxMessage)
		}
		if err := safeNumbers(string(b)); err != nil {
			return fmt.Errorf("workers: Queue.Send: message %d: %w", i, err)
		}
		bodies[i] = string(b)
	}
	for len(bodies) > 0 {
		n, size := 0, 0
		for n < len(bodies) && n < maxMessages {
			size += len(bodies[n].(string)) + messageExtra
			if size > maxBatchSize {
				break
			}
			n++
		}
		done, err := await(host.Call("enqueue", q.binding, bodies[:n]))
		if err != nil {
			return fmt.Errorf("workers: Queue.Send: %w", err)
		}
		if done.IsUndefined() {
			return missing("queues.producers", q.binding)
		}
		bodies = bodies[n:]
	}
	return nil
}

// safeNumbers refuses the integers JavaScript would change without a word.
func safeNumbers(text string) error {
	d := stdjson.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	for {
		token, err := d.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		number, ok := token.(stdjson.Number)
		if !ok || strings.ContainsAny(number.String(), ".eE") {
			continue
		}
		if n, err := strconv.ParseInt(number.String(), 10, 64); err != nil || n > maxSafe || n < -maxSafe {
			return fmt.Errorf("the integer %s does not fit a number of JavaScript, send it as a string", number)
		}
	}
}

// Bind reads the JSON of the message into v.
func (m *Message) Bind(v any) error {
	if err := json.Unmarshal(m.body, v); err != nil {
		return fmt.Errorf("workers: Message.Bind: %w", err)
	}
	return nil
}

func receive(run func(*Message) error, args []js.Value) {
	m := &Message{
		Queue: args[0].String(), ID: args[1].String(), Attempts: args[2].Int(),
		Time: time.UnixMilli(int64(args[3].Float())), body: []byte(args[4].String()),
	}
	var job func() error
	if run != nil {
		job = func() error { return run(m) }
	}
	event("message "+m.ID+" of queue "+m.Queue, "Config.Queue", job, args[5])
}

// event runs what no request started and tells worker.mjs how it went.
func event(name, field string, run func() error, done js.Value) {
	tasks = afterwards{}
	defer func() { tasks.over = len(tasks.queue) == 0 }()
	var err error
	if run == nil {
		err = errors.New(field + " is not set")
	} else if crash := guarded(func() { err = run() }); crash != nil {
		log.Printf("[PANIC] %s: %v", logtext.Safe(name), crash)
		done.Invoke("goichi: it panicked")
		return
	}
	if err != nil {
		log.Printf("[ERROR] %s: %s", logtext.Safe(name), logtext.Value(err))
		done.Invoke("goichi: it failed")
		return
	}
	done.Invoke()
}
