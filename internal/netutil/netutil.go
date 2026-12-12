// Package netutil holds what every listener in goichi needs.
package netutil

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

const (
	// FirstBytes is how long a new connection may take to say which protocol it
	// speaks or to introduce itself.
	FirstBytes = 10 * time.Second

	minAcceptDelay = 5 * time.Millisecond
	maxAcceptDelay = time.Second
)

// LoadTLS returns the configuration for a certificate and key file, or nil when
// neither is set. One without the other is an error: serving in clear text
// instead is never what was meant.
func LoadTLS(certFile, keyFile string) (*tls.Config, error) {
	if err := CheckTLS(certFile, keyFile); err != nil || certFile == "" {
		return nil, err
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, nil
}

// CheckTLS reports a certificate file without a key file, or the reverse.
func CheckTLS(certFile, keyFile string) error {
	switch {
	case certFile != "" && keyFile == "":
		return errors.New("TLSCertFile is set without TLSKeyFile")
	case certFile == "" && keyFile != "":
		return errors.New("TLSKeyFile is set without TLSCertFile")
	}
	return nil
}

// Listen opens addr, with TLS when both files are set. The files are read first,
// so a failure leaves nothing listening.
func Listen(addr, certFile, keyFile string) (net.Listener, error) {
	conf, err := LoadTLS(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("tls: %w", err)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil || conf == nil {
		return ln, err
	}
	return tls.NewListener(ln, conf), nil
}

// Shared marks the part of a shared port that belongs to one protocol. TLS tells
// whether the port is encrypted already.
type Shared struct {
	net.Listener
	TLS bool
}

// OwnTLS reports whether a protocol has to encrypt ln itself, with its own
// files. ln may be nil. Files on a shared port in clear text are an error,
// since the protocol would be served without the TLS it was configured for.
func OwnTLS(ln net.Listener, certFile, keyFile string) (bool, error) {
	if err := CheckTLS(certFile, keyFile); err != nil || certFile == "" {
		return false, err
	}
	shared, ok := ln.(*Shared)
	if ok && !shared.TLS {
		return false, errors.New("TLSCertFile is set, but the shared port is not encrypted: set ServerConfig.TLSCertFile")
	}
	return !ok, nil
}

// Open returns what a protocol serves on: the listener it was given, or else a
// new one on addr, with TLS when both files are set.
func Open(given net.Listener, addr, certFile, keyFile string) (net.Listener, error) {
	if given == nil {
		return Listen(addr, certFile, keyFile)
	}
	own, err := OwnTLS(given, certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("tls: %w", err)
	}
	if !own {
		return given, nil
	}
	conf, err := LoadTLS(certFile, keyFile)
	if err != nil {
		return nil, fmt.Errorf("tls: %w", err)
	}
	return tls.NewListener(given, conf), nil
}

// AcceptLoop calls serve in a goroutine of its own for every connection, until
// ln is closed or done is. An error that passes, such as too many open files,
// does not end it.
func AcceptLoop(ln net.Listener, done <-chan struct{}, report func(error), serve func(net.Conn)) {
	var delay time.Duration
	for {
		c, err := ln.Accept()
		if err == nil {
			delay = 0
			go serve(c)
			continue
		}
		select {
		case <-done:
			return
		default:
		}
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if delay == 0 {
			report(err)
		}
		delay = min(max(delay*2, minAcceptDelay), maxAcceptDelay)
		select {
		case <-done:
			return
		case <-time.After(delay):
		}
	}
}

// BearerToken strips the Bearer scheme, in any case, from an Authorization value.
func BearerToken(v string) string {
	const scheme = "bearer "
	v = strings.TrimSpace(v)
	if len(v) >= len(scheme) && strings.EqualFold(v[:len(scheme)], scheme) {
		v = strings.TrimSpace(v[len(scheme):])
	}
	return v
}
