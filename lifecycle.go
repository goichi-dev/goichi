package goichi

import (
	"context"
	"errors"
	"log"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/goichi-dev/goichi/internal/reqctx"
	"github.com/soheilhy/cmux"
	"github.com/valyala/fasthttp"
)

const (
	listenShutdownTimeout   = 5 * time.Second
	gracefulShutdownTimeout = 10 * time.Second
	masterExtraWait         = 2 * time.Second
)

type lifecycle struct {
	mu      sync.Mutex
	serving int
	limit   time.Duration
	closing bool
	ctx     context.Context
	stop    chan struct{}
	stopped chan struct{}
	err     error
	// requests holds the contexts of the requests being served.
	requests *reqctx.Server
}

func newLifecycle() *lifecycle {
	return &lifecycle{stop: make(chan struct{}), stopped: make(chan struct{}), requests: reqctx.NewServer()}
}

// enter counts a server that starts, with the time a signal gives its running
// requests to finish.
func (l *lifecycle) enter(limit time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closing {
		return false
	}
	l.serving++
	l.limit = max(l.limit, limit)
	return true
}

func (l *lifecycle) request(ctx context.Context) (first, idle bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closing {
		return false, false
	}
	l.closing, l.ctx = true, ctx
	close(l.stop)
	return true, l.serving == 0
}

func (l *lifecycle) leave(err error) (last bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err == nil {
		l.err = err
	}
	l.serving--
	return l.serving == 0 && l.closing
}

// Stop stops the app from code, as SIGINT and SIGTERM do: for a Windows service,
// a test or an app with signal handling of its own. New connections are refused
// at once and requests already running have ServerConfig.ShutdownTimeout to
// finish. Then the OnShutdown functions run, whatever came of the requests, and
// Stop and Listen return: with nil, or with context.DeadlineExceeded when
// requests were still running.
//
// Stop waits for the running requests, so a handler calls it in a new goroutine:
// go app.Stop(). An app that was stopped stays so: a Listen that comes later
// returns nil without serving.
func (a *App) Stop() error {
	a.life.mu.Lock()
	limit := a.life.limit
	a.life.mu.Unlock()
	if limit == 0 {
		limit = a.shutdownTimeout(gracefulShutdownTimeout)
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	return a.Shutdown(ctx)
}

// Shutdown is Stop with a limit of the caller's own: requests already running
// may finish until ctx ends, and its error is what Shutdown and Listen return
// when some were still running then. Give ctx a deadline, or one client that
// never finishes keeps the app from stopping.
func (a *App) Shutdown(ctx context.Context) error {
	first, idle := a.life.request(ctx)
	if !first {
		select {
		case <-a.life.stopped:
			return a.life.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if idle {
		a.finishShutdown()
	}
	<-a.life.stopped
	return a.life.err
}

func (a *App) finishShutdown() {
	defer close(a.life.stopped)
	a.runShutdownHooks()
}

func (a *App) leave(err error) {
	if a.life.leave(err) {
		a.finishShutdown()
	}
}

// notServing logs why Listen returns although nobody stopped the app, for the
// many main functions that do not look at its error. What goes wrong while the
// app stops is logged there.
func (a *App) notServing(err error) error {
	if err != nil {
		a.life.mu.Lock()
		closing := a.life.closing
		a.life.mu.Unlock()
		if !closing {
			log.Printf("❌ %s is not serving: %v", a.Config.Server.AppName, err)
		}
	}
	return err
}

func (a *App) shutdownTimeout(def time.Duration) time.Duration {
	if d := a.Config.Server.ShutdownTimeout; d > 0 {
		return d
	}
	return def
}

// awaitStop blocks until Shutdown, a signal or a failure ends the serving that
// failed reports on. It returns the context that bounds the shutdown, or the
// failure.
func (a *App) awaitStop(failed <-chan error, timeout time.Duration) (context.Context, context.CancelFunc, error) {
	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-failed:
		signal.Stop(sigChan)
		if err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, cmux.ErrListenerClosed) {
			return nil, nil, err
		}
		log.Print("🛑 The listener was closed")
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		a.life.request(ctx)
		return ctx, cancel, nil
	case <-a.life.stop:
		signal.Stop(sigChan)
		return a.life.ctx, func() {}, nil
	case sig := <-sigChan:
		log.Printf("\n📡 Received signal: %v", sig)
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		a.life.request(ctx)
		return ctx, cancel, nil
	}
}

func (a *App) serveUntilStopped(root, httpLn net.Listener, m cmux.CMux, timeout time.Duration) error {
	if !a.life.enter(timeout) {
		_ = root.Close()
		return nil
	}

	server := a.newServer()

	started := make(chan struct{})
	go func() {
		defer close(started)
		if err := a.StartAllProtocols(context.Background()); err != nil {
			log.Printf("⚠️  Error starting protocols: %v", err)
		}
		a.refuseUnserved()
	}()

	defer func() { _ = root.Close() }()
	failed := make(chan error, 2)
	go func() {
		failed <- a.serve(server, httpLn)
	}()
	if m != nil {
		go func() {
			failed <- m.Serve()
		}()
	}

	ctx, cancel, err := a.awaitStop(failed, timeout)
	if err != nil || ctx == nil {
		a.leave(err)
		return err
	}
	defer cancel()

	log.Print("🛑 Shutting down...")
	err = a.drain(ctx, server, root, m, started)
	if err != nil {
		log.Printf("⚠️  Error during shutdown: %v", err)
	}
	a.leave(err)
	if err == nil {
		log.Print("✅ Server shutdown complete")
	}
	return err
}

func (a *App) drain(ctx context.Context, server *fasthttp.Server, root net.Listener, m cmux.CMux, started <-chan struct{}) error {
	if m != nil {
		m.Close()
	}

	protocols := make(chan struct{})
	go func() {
		defer close(protocols)
		select {
		case <-started:
		case <-ctx.Done():
		}
		if err := a.StopAllProtocols(ctx); err != nil {
			log.Printf("⚠️  Error stopping protocols: %v", err)
		}
	}()

	a.life.requests.Close()
	err := server.ShutdownWithContext(ctx)
	if errors.Is(err, net.ErrClosed) {
		err = nil
	}
	a.life.requests.Expire()
	_ = root.Close()

	select {
	case <-protocols:
	case <-ctx.Done():
	}
	return err
}
