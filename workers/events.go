//go:build js && wasm

package workers

import (
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"syscall/js"
	"time"

	"github.com/goichi-dev/goichi"
	"github.com/goichi-dev/goichi/internal/logtext"
)

// tasks belongs to the one request the program answers.
var tasks afterwards

type afterwards struct {
	queue   []task
	running bool
	over    bool
}

type task struct {
	name string
	work func()
}

// WaitUntil runs work once the answer of c has gone out, so that the client does not
// wait for it. Work runs in the order it was given, and a panic in it is logged. When
// the answer is a stream, work starts while it is still being sent. In Config.Scheduled
// c is nil, and work runs after the function has returned.
//
// Copy what work needs out of c first: c is empty by the time work runs, and its
// Context has ended, so calls in it take context.Background(). Cloudflare gives it 30
// seconds after the answer and may end it without a word, so what must not be lost
// belongs in a queue or a database.
func WaitUntil(c goichi.Context, work func()) {
	name := "the answer"
	if c != nil && c.RequestCtx != nil {
		name = c.Method() + " " + c.Path()
	}
	tasks.queue = append(tasks.queue, task{name: name, work: work})
	switch {
	case tasks.over: // a stream that is still being sent
		tasks.over = false
		host.Call("later")
		go tasks.run()
	case len(tasks.queue) == 1 && !tasks.running:
		host.Call("later")
	}
}

func (t *afterwards) run() {
	if t.running {
		return
	}
	t.running = true
	for len(t.queue) > 0 {
		next := t.queue[0]
		t.queue = t.queue[1:]
		if err := guarded(next.work); err != nil {
			log.Printf("[PANIC] after %s: %v", logtext.Safe(next.name), err)
		}
	}
	t.running, t.over = false, true
	host.Call("worked")
}

func guarded(work func()) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("%s\n%s", logtext.Value(v), debug.Stack())
		}
	}()
	work()
	return nil
}

func schedule(run func(string, time.Time) error, args []js.Value) {
	cron, at, done := args[0].String(), time.UnixMilli(int64(args[1].Float())), args[2]
	tasks = afterwards{}
	defer func() { tasks.over = len(tasks.queue) == 0 }()
	var err error
	if run == nil {
		err = errors.New("Config.Scheduled is not set")
	} else if crash := guarded(func() { err = run(cron, at) }); crash != nil {
		log.Printf("[PANIC] scheduled %s: %v", cron, crash)
		done.Invoke("goichi: the scheduled run panicked")
		return
	}
	if err != nil {
		log.Printf("[ERROR] scheduled %s: %s", cron, logtext.Value(err))
		done.Invoke("goichi: the scheduled run failed")
		return
	}
	done.Invoke()
}

// await returns what a promise resolves to, or the error it fails with.
func await(promise js.Value) (js.Value, error) {
	var out js.Value
	var failed error
	done := make(chan struct{})
	then := js.FuncOf(func(_ js.Value, args []js.Value) any {
		out = args[0]
		close(done)
		return nil
	})
	defer then.Release()
	catch := js.FuncOf(func(_ js.Value, args []js.Value) any {
		failed = errors.New("unknown error")
		if t := args[0].Type(); t == js.TypeObject || t == js.TypeFunction {
			if m := args[0].Get("message"); m.Type() == js.TypeString {
				failed = errors.New(m.String())
			}
		}
		close(done)
		return nil
	})
	defer catch.Release()
	promise.Call("then", then, catch)
	<-done
	return out, failed
}
