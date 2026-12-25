package middleware

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
)

// askStore calls a store and waits no longer than timeout, whether or not the
// store keeps to its context: go-redis does not unless told to. When the call
// failed, or ended after nobody waited for it any more, undo runs.
func askStore[T any](ctx context.Context, timeout time.Duration, call func(context.Context) (T, error), undo func()) (T, error) {
	type reply struct {
		v   T
		err error
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	done := make(chan reply, 1)
	var settled atomic.Bool
	go func() {
		defer cancel()
		r := reply{err: errors.New("the store stopped the goroutine")}
		defer func() {
			if v := recover(); v != nil {
				r.err = fmt.Errorf("panic: %v", v)
			}
			waited := settled.CompareAndSwap(false, true)
			if waited {
				done <- r
			}
			if undo != nil && (r.err != nil || !waited) {
				undo()
			}
		}()
		r.v, r.err = call(ctx)
	}()
	select {
	case r := <-done:
		return r.v, r.err
	case <-ctx.Done():
		if settled.CompareAndSwap(false, true) {
			return reply{}.v, errStoreTimeout
		}
		r := <-done
		return r.v, r.err
	}
}
