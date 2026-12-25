package goichi

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/valyala/fasthttp/fasthttputil"
)

const defaultTestTimeout = 5 * time.Second

// Test sends req to the app and returns its response, without opening a port.
// The request goes through the same server, middleware, timeouts and router as
// one arriving over the network, so a test sees exactly what a client would.
// The response body is read in full, so it may be read after Test returns, and
// closing it is optional.
//
// timeout bounds the whole exchange and defaults to 5 seconds; pass zero or a
// negative duration to wait indefinitely. A request without a host is sent with
// Host "example.com", as net/http/httptest.NewRequest does.
//
// Test serves the HTTP routes only: protocol servers (gRPC, MQTT, …) are not
// started, and TLS is not used even when it is configured. The first call
// finalises the route table as Listen does, so routes added after it are not
// served.
func (a *App) Test(req *http.Request, timeout ...time.Duration) (*http.Response, error) {
	if req == nil {
		return nil, errors.New("goichi: Test needs a request")
	}
	ln, err := a.testListener()
	if err != nil {
		return nil, err
	}

	wait := defaultTestTimeout
	if len(timeout) > 0 {
		wait = timeout[0]
	}

	conn, err := ln.Dial()
	if err != nil {
		return nil, fmt.Errorf("goichi: Test: %w", err)
	}
	defer conn.Close()
	if wait > 0 {
		if err := conn.SetDeadline(time.Now().Add(wait)); err != nil {
			return nil, fmt.Errorf("goichi: Test: %w", err)
		}
	}

	if req.Host == "" && (req.URL == nil || req.URL.Host == "") {
		req.Host = "example.com"
	}
	unsent := req.Write(conn)
	if unsent != nil {
		// The server may have answered and hung up without reading all of the
		// request, for a body over the limit. What it said can still be read.
		_ = conn.Close()
	}

	r := bufio.NewReader(conn)
	resp, err := http.ReadResponse(r, req)
	for err == nil && resp.StatusCode < 200 && resp.StatusCode != http.StatusSwitchingProtocols {
		resp, err = http.ReadResponse(r, req) // 100 Continue and 103 Early Hints come before the answer
	}
	if err != nil && unsent != nil {
		return nil, fmt.Errorf("goichi: Test: writing request: %w", unsent)
	}
	if err != nil {
		return nil, testError(err, wait)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return nil, testError(err, wait)
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return resp, nil
}

func (a *App) testListener() (*fasthttputil.InmemoryListener, error) {
	a.testOnce.Do(func() {
		if err := a.prepare(); err != nil {
			a.testErr = err
			return
		}
		ln := fasthttputil.NewInmemoryListener()
		cfg := &a.Config.Server
		server := a.newServer()
		go func() {
			_ = server.Serve(newTimeoutListener(ln, cfg.ReadTimeout, cfg.WriteTimeout, cfg.IdleTimeout, cfg.Concurrency))
		}()
		a.testLn = ln
	})
	return a.testLn, a.testErr
}

func testError(err error, wait time.Duration) error {
	var te interface{ Timeout() bool }
	if errors.As(err, &te) && te.Timeout() {
		return fmt.Errorf("goichi: Test: no response within %s: %w", wait, err)
	}
	return fmt.Errorf("goichi: Test: reading response: %w", err)
}
