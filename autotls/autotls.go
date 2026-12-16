// Package autotls gets and renews TLS certificates from Let's Encrypt, or any
// other ACME certificate authority, for a goichi app:
//
//	m, err := autotls.New(autotls.Config{
//		Hosts:     []string{"example.com", "www.example.com"},
//		CacheDir:  "/var/lib/myapp/certs",
//		Email:     "ops@example.com",
//		AcceptTOS: true,
//	})
//	if err != nil {
//		log.Fatal(err)
//	}
//	app := goichi.New(goichi.Config{Server: goichi.ServerConfig{TLSConfig: m.TLSConfig()}})
//	log.Fatal(app.Listen(":443"))
//
// The CA proves each name over port 443 itself (TLS-ALPN-01), so nothing else
// has to listen. HTTPHandler answers the HTTP-01 challenge on port 80 too, and
// sends every other request there to https.
//
// Run one process per CacheDir: goichi refuses ServerConfig.Multiprocess with a
// configuration from TLSConfig, since every child would request and renew the
// certificates on its own.
//
// Only the names in Config.Hosts get a certificate. A connection that asks for
// any other name fails its handshake before anything is sent to the CA, so a
// stranger cannot spend the rate limits Let's Encrypt keeps per account and per
// domain. The package imports no goichi: it wraps
// golang.org/x/crypto/acme/autocert.
package autotls

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
	"golang.org/x/net/idna"
)

const (
	// LetsEncrypt is the directory of Let's Encrypt's production CA, the
	// default.
	LetsEncrypt = acme.LetsEncryptURL
	// LetsEncryptStaging is the directory of Let's Encrypt's staging CA. Its
	// certificates are not trusted by browsers, and its rate limits are far
	// higher: use it until the setup works.
	LetsEncryptStaging = "https://acme-staging-v02.api.letsencrypt.org/directory"

	caWait = 20 * time.Second
)

var (
	errUnknownHost = errors.New("autotls: no certificate for the requested name")
	errBackingOff  = errors.New("autotls: the last certificate request for this name failed, the next one waits")
	errPending     = errors.New("autotls: the certificate for this name is still being requested")
)

// Config tells New which certificates to get and where to keep them.
type Config struct {
	// Hosts lists the DNS names to get certificates for. Required. Names are
	// matched without regard to case; a wildcard, an IP address or a port is
	// refused, since the CA cannot prove them over TLS-ALPN-01 or HTTP-01.
	Hosts []string
	// CacheDir keeps the account key and the certificates across restarts.
	// Required: without it every restart asks the CA again, and Let's Encrypt
	// allows only a few certificates for the same names each week. The
	// directory is created with mode 0700 and its files written 0600.
	CacheDir string
	// Email is the contact address of the account at the CA, such as
	// "ops@example.com". Optional. It is sent once, when the account is created:
	// changing it later changes nothing while CacheDir keeps the account key.
	// Do not count on mail about certificates that expire; Let's Encrypt no
	// longer sends it.
	Email string
	// AcceptTOS states that you accept the terms of service of the CA. Required:
	// New refuses to start without it.
	AcceptTOS bool
	// DirectoryURL is the ACME directory of the CA, an https URL. Empty means
	// LetsEncrypt.
	DirectoryURL string
	// HTTPClient talks to the CA. Nil means a client of the net/http package
	// defaults; set one to trust the private root of a CA such as step-ca.
	HTTPClient *http.Client
}

// Manager gets, caches and renews the certificates of one Config. A certificate
// is renewed when a third of its lifetime is left, at most 30 days before it
// expires.
type Manager struct {
	m     *autocert.Manager
	hosts map[string]*host
}

// host is the state of one name. While it has no valid certificate, one
// request to the CA runs at a time, on its own goroutine: handshakes wait for it
// up to caWait and then fail, so a slow CA holds no connection for long and an
// attacker who opens many cannot start more than one request per name. After
// each failed request the next one waits twice as long, from a minute up to an
// hour, so a name whose DNS does not point here yet is not sent to the CA on
// every handshake until the CA's limit on failed validations locks it out.
type host struct {
	mu       sync.Mutex
	notAfter time.Time
	fails    int
	until    time.Time
	err      error
	done     chan struct{}
}

// New checks cfg and returns a Manager. It contacts nobody: the first
// certificate is requested on the first handshake that asks for one of the
// hosts.
func New(cfg Config) (*Manager, error) {
	if !cfg.AcceptTOS {
		return nil, errors.New("autotls: AcceptTOS must be true: requesting certificates means accepting the terms of service of the CA")
	}
	if cfg.CacheDir == "" {
		return nil, errors.New("autotls: CacheDir is required: without it every restart requests new certificates and runs into the CA's rate limits")
	}
	if len(cfg.Hosts) == 0 {
		return nil, errors.New("autotls: Hosts is required: list the names to get certificates for")
	}
	if cfg.Email != "" {
		if a, err := mail.ParseAddress(cfg.Email); err != nil || a.Address != cfg.Email {
			return nil, errors.New("autotls: Email must be a plain address such as ops@example.com")
		}
	}
	hosts := make(map[string]*host, len(cfg.Hosts))
	names := make([]string, 0, len(cfg.Hosts))
	for _, h := range cfg.Hosts {
		name, err := hostName(h)
		if err != nil {
			return nil, err
		}
		if hosts[name] == nil {
			hosts[name] = &host{}
			names = append(names, name)
		}
	}
	dir := cfg.DirectoryURL
	if dir == "" {
		dir = LetsEncrypt
	}
	if u, err := url.Parse(dir); err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, errors.New("autotls: DirectoryURL must be an https URL")
	}
	m := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		Cache:      autocert.DirCache(cfg.CacheDir),
		HostPolicy: autocert.HostWhitelist(names...),
		Email:      cfg.Email,
		Client:     &acme.Client{DirectoryURL: dir, HTTPClient: cfg.HTTPClient},
	}
	return &Manager{m: m, hosts: hosts}, nil
}

// hostName returns h as the ASCII name the CA is asked for, or an error when
// it is not a name the CA can prove.
func hostName(h string) (string, error) {
	switch {
	case h == "":
		return "", errors.New("autotls: Hosts has an empty name")
	case strings.Contains(h, "*"):
		return "", fmt.Errorf("autotls: %q: wildcard names need the DNS-01 challenge, which autotls does not do", h)
	case strings.ContainsAny(h, ":/[] "):
		return "", fmt.Errorf("autotls: %q: give a host name, without scheme, port or path", h)
	case net.ParseIP(h) != nil:
		return "", fmt.Errorf("autotls: %q: IP addresses are not supported, give a DNS name", h)
	}
	name, err := idna.Lookup.ToASCII(strings.TrimSuffix(h, "."))
	if err != nil {
		return "", fmt.Errorf("autotls: %q: %w", h, err)
	}
	if !strings.Contains(name, ".") {
		return "", fmt.Errorf("autotls: %q: certificates are issued only for names with a dot", h)
	}
	if len(name) > 253 || slices.ContainsFunc(strings.Split(name, "."), func(l string) bool { return l == "" || len(l) > 63 }) {
		return "", fmt.Errorf("autotls: %q: not a valid DNS name", h)
	}
	return strings.ToLower(name), nil
}

// TLSConfig returns a configuration for goichi.ServerConfig.TLSConfig. It
// serves the cached certificate for a listed name, gets one from the CA when
// there is none or it is due for renewal, and answers the CA's TLS-ALPN-01
// challenge. A handshake for any other name, or for none, fails with the same
// error, which does not repeat the name the client sent. Certificates are ECDSA
// P-256: a client that supports only RSA cannot connect.
func (m *Manager) TLSConfig() *tls.Config {
	return &tls.Config{
		GetCertificate: m.getCertificate,
		NextProtos:     []string{"http/1.1", acme.ALPNProto},
		MinVersion:     tls.VersionTLS12,
	}
}

func (m *Manager) getCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	name, err := hostName(hello.ServerName)
	h := m.hosts[name]
	if err != nil || h == nil {
		return nil, errUnknownHost
	}
	if slices.Contains(hello.SupportedProtos, acme.ALPNProto) {
		return m.m.GetCertificate(hello)
	}
	hello = ecdsaHello(name)
	now := time.Now()
	h.mu.Lock()
	if now.Before(h.notAfter.Add(-time.Minute)) {
		h.mu.Unlock()
		cert, err := m.m.GetCertificate(hello)
		if err == nil {
			h.seen(cert)
		}
		return cert, err
	}
	if now.Before(h.until) {
		h.mu.Unlock()
		return nil, errBackingOff
	}
	done := m.start(h, hello)
	h.mu.Unlock()
	wait := time.NewTimer(caWait)
	defer wait.Stop()
	select {
	case <-done:
	case <-wait.C:
		return nil, errPending
	}
	h.mu.Lock()
	ok := time.Now().Before(h.notAfter)
	h.mu.Unlock()
	if !ok {
		return nil, errBackingOff
	}
	return m.m.GetCertificate(hello)
}

// ecdsaHello asks autocert for the ECDSA P-256 certificate of name, whatever
// the client offered. A client that supports only RSA would otherwise make
// autocert order a second, RSA certificate on the handshake's goroutine, outside
// the single request and the backoff of each name.
func ecdsaHello(name string) *tls.ClientHelloInfo {
	return &tls.ClientHelloInfo{
		ServerName:       name,
		CipherSuites:     []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256},
		SignatureSchemes: []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256},
		SupportedCurves:  []tls.CurveID{tls.CurveP256},
	}
}

// start returns the channel closed when the running request for h ends,
// starting one when none runs. h.mu is held.
func (m *Manager) start(h *host, hello *tls.ClientHelloInfo) chan struct{} {
	if h.done == nil {
		h.done = make(chan struct{})
		go m.obtain(h, hello, h.done)
	}
	return h.done
}

// obtain asks the CA for the certificate of one name, on behalf of every
// handshake waiting for it, and records the result.
func (m *Manager) obtain(h *host, hello *tls.ClientHelloInfo, done chan struct{}) {
	cert, err := m.m.GetCertificate(hello)
	if err == nil {
		h.seen(cert)
	}
	h.mu.Lock()
	h.err = err
	if err != nil {
		h.fails = min(h.fails+1, 7)
		h.until = time.Now().Add(min(time.Minute<<(h.fails-1), time.Hour))
	} else {
		h.fails = 0
		h.until = time.Time{}
	}
	h.done = nil
	h.mu.Unlock()
	close(done)
}

func (h *host) seen(cert *tls.Certificate) {
	leaf := cert.Leaf
	if leaf == nil {
		if len(cert.Certificate) == 0 {
			return
		}
		var err error
		if leaf, err = x509.ParseCertificate(cert.Certificate[0]); err != nil {
			return
		}
	}
	h.mu.Lock()
	if leaf.NotAfter.After(h.notAfter) {
		h.notAfter = leaf.NotAfter
	}
	h.mu.Unlock()
}

// Obtain gets the certificate of every host now, from the cache or else from
// the CA, and returns once all are there, an error for the first that failed,
// or ctx's error. A host whose last request failed a moment ago is not sent to
// the CA again: its error comes back at once.
//
// The CA proves each name while Obtain runs, over port 443 first: start Obtain
// from a goroutine right before Listen, rather than before it, or the first
// attempt of each name fails and counts against the CA's limit on failed
// validations.
func (m *Manager) Obtain(ctx context.Context) error {
	for name, h := range m.hosts {
		hello := ecdsaHello(name)
		h.mu.Lock()
		if time.Now().Before(h.notAfter.Add(-time.Minute)) {
			h.mu.Unlock()
			continue
		}
		if time.Now().Before(h.until) {
			err := h.err
			h.mu.Unlock()
			return fmt.Errorf("autotls: %s: %w", name, err)
		}
		done := m.start(h, hello)
		h.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
		h.mu.Lock()
		err := h.err
		h.mu.Unlock()
		if err != nil {
			return fmt.Errorf("autotls: %s: %w", name, err)
		}
	}
	return nil
}

// HTTPHandler answers the CA's HTTP-01 challenge for the listed names, and
// redirects other GET and HEAD requests to the same name on https. Requests
// for a name that is not listed get 404, so the handler is not an open
// redirect; other methods get 400, so no form is sent in clear text and then
// again. Serve it on port 80 with net/http; ListenHTTP does that.
func (m *Manager) HTTPHandler() http.Handler {
	challenge := m.m.HTTPHandler(http.HandlerFunc(m.redirect))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := m.listed(r.Host)
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		r2 := *r
		r2.Host = name
		challenge.ServeHTTP(w, &r2)
	})
}

// listed returns the name of a Host header without its port, and whether it
// is one of the hosts.
func (m *Manager) listed(reqHost string) (string, bool) {
	if h, port, err := net.SplitHostPort(reqHost); err == nil {
		if len(port) > 5 || strings.Trim(port, "0123456789") != "" {
			return "", false
		}
		reqHost = h
	}
	name, err := hostName(reqHost)
	return name, err == nil && m.hosts[name] != nil
}

func (m *Manager) redirect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "use https", http.StatusBadRequest)
		return
	}
	uri := r.URL.RequestURI()
	if !strings.HasPrefix(uri, "/") {
		uri = "/"
	}
	w.Header().Set("Connection", "close")
	http.Redirect(w, r, "https://"+r.Host+uri, http.StatusMovedPermanently)
}

// ListenHTTP serves HTTPHandler on addr, normally ":80", until ctx is done.
// The server times out slow clients and reads at most 8 KB of headers.
func (m *Manager) ListenHTTP(ctx context.Context, addr string) error {
	srv := &http.Server{
		Addr:              addr,
		Handler:           m.HTTPHandler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}
	stopped := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = srv.Shutdown(shutdown)
		case <-stopped:
		}
	}()
	err := srv.ListenAndServe()
	close(stopped)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
