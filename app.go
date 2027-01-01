package goichi

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/autodoc"
	"github.com/goichi-dev/goichi/internal/json"
	"github.com/goichi-dev/goichi/internal/logtext"
	"github.com/goichi-dev/goichi/internal/netutil"
	"github.com/goichi-dev/goichi/middleware"
	"github.com/goichi-dev/goichi/openapi"
	"github.com/goichi-dev/goichi/protocol"
	"github.com/valyala/fasthttp"
	"github.com/valyala/fasthttp/fasthttputil"
)

// ServerConfig controls the HTTP listener and process model.
type ServerConfig struct {
	AppName string
	// Multiprocess runs NumChildren processes on one port, GOMAXPROCS when it is 0:
	// one per CPU the program may use. Each runs main again, with the timers and
	// workers it starts, so leave it off in a pod and add pods instead.
	Multiprocess bool
	NumChildren  int
	// ShowStartup set to false prints nothing about the app at startup.
	ShowStartup *bool
	// StartupBanner replaces the line that names the app and its address.
	StartupBanner          string
	EnablePortMultiplexing bool
	ReadTimeout            time.Duration
	WriteTimeout           time.Duration
	IdleTimeout            time.Duration
	MaxRequestBodySize     int

	// ShutdownTimeout is how long running requests may take to finish after
	// SIGINT, SIGTERM or App.Stop. Zero means 5 seconds with Listen and 10 with
	// ListenGraceful. App.Shutdown uses the context it is given instead.
	ShutdownTimeout time.Duration

	// Concurrency caps the connections served at once; zero means fasthttp's
	// default (256 * 1024). A connection over the cap gets 503 and is closed.
	Concurrency int
	// MaxConnsPerIP caps the open connections from one address; zero means no
	// cap. A connection over the cap gets 429 and is closed. It counts the connection's address, so behind a reverse proxy every
	// client shares the proxy's quota.
	MaxConnsPerIP int
	// MaxRequestsPerConn closes a keep-alive connection after that many
	// requests; zero means no limit.
	MaxRequestsPerConn int
	// ReadBufferSize is the per-connection read buffer, which also caps the
	// size of the request line and headers; zero means fasthttp's default
	// (4096). Requests with larger headers get 431.
	ReadBufferSize int

	// RequestError gives the answer to a request the server could not read, which
	// no route, middleware or SetErrorHandler ever sees: 400 for a malformed one,
	// 413 for a body over MaxRequestBodySize, 431 for headers over ReadBufferSize
	// and 408 for one that came too slowly, where there is still an answer to give. It is
	// called once for each of them when the app starts, before any request, and
	// an empty body keeps goichi's {"error":"..."}.
	RequestError func(status int) (contentType string, body []byte)

	// TrustedProxies lists the reverse proxies, as IP addresses or CIDR ranges, or
	// "unix" for the proxy that connects to a Unix socket given to App.Serve,
	// whose ProxyHeader Context.ClientIP believes. Empty trusts nobody, and
	// ClientIP is the connection's address. New panics on an entry that does
	// not parse.
	TrustedProxies []string
	// ProxyHeader is the header in which the trusted proxies pass on the client
	// address. Defaults to X-Forwarded-For; set CF-Connecting-IP or X-Real-IP
	// when the proxy in front sends that instead.
	ProxyHeader string

	// ServerHeader is the value of the Server response header. Empty sends none,
	// which tells a scanner nothing about the software to look up.
	ServerHeader string

	// DisableSecurityHeaders leaves out middleware.SecurityHeaders, which New
	// installs for every route otherwise. Set it when a proxy in front adds
	// these headers, or when no browser reads the answers. Pages and files
	// opened in a browser need them on a private network too:
	// add middleware.SecurityHeaders to the groups that serve those.
	DisableSecurityHeaders bool

	// TLSCertFile and TLSKeyFile serve the main port over TLS (https), and with
	// EnablePortMultiplexing every protocol on it. Set both, or neither when TLS
	// is terminated upstream: Listen refuses one without the other.
	TLSCertFile string
	TLSKeyFile  string

	// TLSConfig serves the main port over TLS with certificates that come from
	// elsewhere, such as the autotls module, which gets them from Let's Encrypt.
	// Set it or TLSCertFile and TLSKeyFile, not both. goichi serves a copy that
	// accepts TLS 1.2 at the lowest and offers its own application protocols,
	// keeping "acme-tls/1" when the configuration lists it; the configurations
	// GetConfigForClient returns get the same treatment.
	TLSConfig *tls.Config
}

// TLSEnabled reports whether the main HTTP listener serves TLS, from a
// certificate and key file or from TLSConfig.
func (c *ServerConfig) TLSEnabled() bool {
	return c.TLSConfig != nil || c.TLSCertFile != "" && c.TLSKeyFile != ""
}

// SetDefaults fills in the timeouts, body limit and application name that were
// left at their zero value.
func (c *ServerConfig) SetDefaults() {
	if c.AppName == "" {
		c.AppName = "GoICHI"
	}
	if c.ReadTimeout == 0 {
		c.ReadTimeout = 60 * time.Second
	}
	if c.WriteTimeout == 0 {
		c.WriteTimeout = 60 * time.Second
	}
	if c.IdleTimeout == 0 {
		c.IdleTimeout = 120 * time.Second
	}
	if c.MaxRequestBodySize <= 0 {
		c.MaxRequestBodySize = 30 * 1024 * 1024 // 30MB
	}
}

// RoutingConfig tunes how request paths are matched.
type RoutingConfig struct {
	// StrictSlash treats "/users" and "/users/" as different routes.
	StrictSlash bool

	// CaseSensitive matches literal path segments exactly. When false (the
	// default) "/Users" also reaches a "/users" route; parameter values keep
	// their original casing either way.
	CaseSensitive bool
}

// Config is the application configuration passed to New.
type Config struct {
	Server  ServerConfig
	Routing RoutingConfig
	Docs    DocsConfig
	JWT     middleware.JWTConfig
	// Security is the security scheme generated docs advertise unless their
	// DocsConfig names another.
	Security openapi.SecurityScheme
	// JSON replaces go-json in Context.JSON and Context.Bind for routes served
	// by the router. Leave it zero to keep go-json.
	JSON JSONCodec
	// Validator replaces the validate tags goichi checks in Context.Bind for
	// routes served by the router, for an app with its own rules or another
	// validation package. It gets the pointer given to Bind. What it returns
	// reaches the handler as a *ValidationError with the same text.
	Validator func(v any) error
}

// DocsConfig describes one API reference page, generated from the routes unless
// Spec is set.
type DocsConfig struct {
	Enable      bool
	Path        string
	Title       string
	Desc        string
	PageTitle   string
	DarkMode    bool
	ScalarJSURL string
	Security    openapi.SecurityScheme
	Filter      func(*RouteInfo) bool

	// SwaggerPath is the path of a page that shows the same document with Swagger UI,
	// such as /swagger, beside the one with Scalar at Path. Empty shows none. The
	// other fields apply to both pages. The app does not start when a path of the
	// docs is the path of another route or docs page.
	SwaggerPath string
	// DisableScalar leaves out the page at Path, for an app that shows its document
	// with Swagger UI only. The document stays at /openapi.json under Path.
	DisableScalar bool
	// SwaggerUIURL is the folder of a copy of swagger-ui-dist of your own, with
	// swagger-ui-bundle.js and swagger-ui.css in it, such as /assets/swagger-ui.
	// Empty loads a fixed version from a CDN, which the browser checks against a
	// known hash.
	SwaggerUIURL string

	// Version is the version of the API shown in the document. Empty shows none:
	// the version the program was built from is not shown unless you set it.
	Version string
	// Spec is an existing Swagger 2.0 or OpenAPI 3 document in JSON, such as the
	// swagger.json swag writes. The page shows it as it is, so Title, Desc, Version,
	// Security and Filter have no effect, unless Auto adds the typed routes Filter
	// keeps to it. Anything else panics at startup.
	Spec []byte
	// Auto builds the document as OpenAPI 3.1 from the routes added with Get,
	// Post, Put, Patch and Delete, once, when the app starts: their paths,
	// parameters, bodies and answers come from the types In and Out and from
	// their json, query, param, header, form, validate and doc tags. Each
	// operation's operationId is its method and path, such as get-users-by-id for
	// GET /users/:id, with -2, -3 added when two would be the same. Routes
	// added with GET, POST and the other methods of App, Group and Router are
	// left out, and so are those Filter rejects. With Spec, which must then be
	// OpenAPI 3.1, the routes are added to Spec: a path and method both describe
	// stops the start with an error, and a schema name Spec already uses stays
	// Spec's, the routes' schema taking another name. The validate tags are read
	// as goichi's own rules, also when Config.Validator replaces them. When In
	// has SetDefaults, it is called once on an empty In at startup, and a field
	// it fills is not required.
	Auto bool
	// DescribeFields are asked, in this order, for the description of a field that
	// has no doc tag, each time with the struct that declares the field; the first
	// text wins and "" passes the question on. The function that cmd/fieldcomments
	// writes and ColumnComments of goichi-orm are made for it. The page shows what
	// they return, so give it no text that is meant for the team only. With Auto.
	DescribeFields []func(owner reflect.Type, field reflect.StructField) string
	// Middleware guards the page and the document, which anyone can read
	// otherwise.
	Middleware []Middleware
}

func (d *DocsConfig) checkSpec() {
	if d.Spec == nil {
		return
	}
	var doc struct{ Swagger, OpenAPI string }
	if err := json.Unmarshal(d.Spec, &doc); err != nil {
		panic(fmt.Sprintf("goichi: the Spec of the docs at %q is not JSON: %v", d.Path, err))
	}
	if doc.Swagger == "" && doc.OpenAPI == "" {
		panic(fmt.Sprintf("goichi: the Spec of the docs at %q is no Swagger or OpenAPI document", d.Path))
	}
	if d.Auto && !strings.HasPrefix(doc.OpenAPI, "3.1.") {
		panic(fmt.Sprintf("goichi: Auto adds to an OpenAPI 3.1 Spec only; serve the Spec of the docs at %q on a page of its own", d.Path))
	}
	d.Spec = bytes.Clone(d.Spec)
}

// App is a configured application: a router, a set of protocol servers and the
// middleware shared between them. Create one with New.
type App struct {
	Router      *Router
	Config      Config
	docsConfigs []DocsConfig
	onShutdown  []func()
	life        *lifecycle

	protocolMiddlewares []protocolMiddleware
	// builtinProtocolMiddlewares is how many of them New added itself.
	builtinProtocolMiddlewares int
	shared                     map[protocol.ProtocolHandler]net.Listener

	// Unified JWT configuration
	jwtConfig *middleware.JWTConfig
	jwtVerify middleware.TokenVerifier
	Registry  *protocol.ProtocolRegistry

	prepareOnce sync.Once
	prepareErr  error
	testOnce    sync.Once
	testLn      *fasthttputil.InmemoryListener
	testErr     error
}

// New returns an App configured by config, with panic recovery and security
// headers already installed. Without a config it uses the zero Config; more
// than one config panics. When config.JWT.Secret is set, unified JWT auth is
// enabled for every protocol; so it is when
// config.JWT.PublicKey, Keys or JWKSURL is set. An app whose config.JWT is set
// without a key, or that marks a route NoAuth without one, does not start.
func New(configs ...Config) *App {
	var config Config
	switch len(configs) {
	case 0:
	case 1:
		config = configs[0]
	default:
		panic("goichi: New takes at most one Config")
	}
	config.Server.SetDefaults()

	if config.Docs.Enable {
		if config.Docs.Path == "" {
			config.Docs.Path = "/docs"
		} else if config.Docs.Path[0] != '/' {
			config.Docs.Path = "/" + config.Docs.Path
		}
		if config.Docs.Title == "" {
			config.Docs.Title = config.Server.AppName + " API Reference"
		}
		config.Docs.checkSpec()
	}
	if config.Docs.PageTitle == "" {
		config.Docs.PageTitle = config.Server.AppName + " API Reference"
	}

	app := &App{
		Router:   NewRouter(config.Routing.StrictSlash, config.Routing.CaseSensitive),
		Config:   config,
		Registry: protocol.NewProtocolRegistry(),
		life:     newLifecycle(),
	}

	if len(config.Server.TrustedProxies) > 0 {
		trust, err := core.NewProxyTrust(config.Server.TrustedProxies, config.Server.ProxyHeader)
		if err != nil {
			panic(err)
		}
		app.Router.Proxies = trust
	}

	if config.JSON.Marshal != nil || config.JSON.Unmarshal != nil || config.JSON.RequireContentType {
		codec := config.JSON
		app.Router.JSONCodec = &codec
	}
	app.Router.Validator = config.Validator

	if app.Config.Server.ShowStartup == nil {
		t := true
		app.Config.Server.ShowStartup = &t
	}

	// Recover first so it wraps every other middleware and the handler: an
	// unrecovered panic in fasthttp tears down the whole process, not just the
	// request. Security headers are on by default.
	app.UseAll(middleware.Recover())
	if !config.Server.DisableSecurityHeaders {
		app.UseAll(middleware.SecurityHeaders())
	}
	app.builtinProtocolMiddlewares = len(app.protocolMiddlewares)
	if config.JWT.Enabled() {
		app.SetJWTAuth(config.JWT)
	}

	return app
}

// SetJWTAuth installs one JWT configuration for every protocol. Routes marked
// with Route.NoAuth are exempt; so are the built-in docs, favicon and health
// endpoints. It panics when cfg holds an invalid key, mixes Secret with public
// keys, or uses public keys with a registered protocol that cannot check them.
func (a *App) SetJWTAuth(cfg middleware.JWTConfig) {
	if cfg.TokenLookup == "" {
		cfg.TokenLookup = "header:Authorization"
	}
	a.jwtConfig = &cfg
	a.jwtVerify = nil
	if v, err := middleware.NewJWTVerifier(cfg); err == nil {
		a.jwtVerify = v.Verify
	}

	// Registered separately from the global chain so NoAuth routes can skip it.
	a.Router.setAuthMiddleware(middleware.JWT(cfg))
	a.Router.tokenLookup = ""
	if cfg.TokenLookup != "header:Authorization" {
		a.Router.tokenLookup = cfg.TokenLookup
	}

	for _, handler := range a.GetProtocols().GetAll() {
		a.applyAuth(handler)
	}
}

func (a *App) applyAuth(handler protocol.ProtocolHandler) {
	if err := protocol.ApplyAuth(handler, a.jwtVerify, a.jwtConfig.Secret, a.jwtConfig.TokenLookup); err != nil {
		panic(err)
	}
}

// SetErrorHandler replaces the default handler for errors returned by routes.
func (a *App) SetErrorHandler(handler core.ErrorHandler) {
	a.Router.ErrorHandler = handler
}

// SetNotFound installs the answer to a request no route matches. The status is
// already 404 when h runs, so h only writes the body. A file missing under
// Static or SendFile keeps its own 404.
func (a *App) SetNotFound(h Handler) {
	a.Router.NotFound = h
}

// SetMethodNotAllowed installs the answer to a request whose path exists only
// for other methods. The status is already 405 and the Allow header set.
func (a *App) SetMethodNotAllowed(h Handler) {
	a.Router.MethodNotAllowed = h
}

// RegisterProtocol adds a protocol server to the app. It inherits the unified
// auth configuration and the middleware registered with UseProtocol.
func (a *App) RegisterProtocol(handler protocol.ProtocolHandler) {
	a.GetProtocols().Register(handler)

	// If unified auth is already set, apply it to the new handler
	if a.jwtConfig != nil {
		a.applyAuth(handler)
	}

	a.registerProtocolHooks(handler)
}

// AddDocs registers an additional documentation page, letting one app expose
// several filtered views of its API.
func (a *App) AddDocs(config DocsConfig) {
	if config.Path == "" {
		config.Path = "/docs"
	} else if config.Path[0] != '/' {
		config.Path = "/" + config.Path
	}
	if config.Title == "" {
		config.Title = a.Config.Server.AppName + " API Reference"
	}
	if config.PageTitle == "" {
		config.PageTitle = a.Config.Server.AppName + " API Reference"
	}
	config.checkSpec()
	a.docsConfigs = append(a.docsConfigs, config)
}

// Use registers middleware for every route, including routes declared earlier.
func (a *App) Use(m ...Middleware) { a.Router.Use(m...) }

// UseAll registers middleware for the router and for the protocols UseProtocol
// covers: WebSocket, GraphQL and MCP over HTTP, and ConnectServer on the shared port.
// It does not run for ConnectServer on a port of its own, gRPC, MQTT, raw MCP
// and the TCP proxy, so authentication in it leaves those open: use SetJWTAuth, which
// covers all of them but the proxy. The app logs their names when it starts.
func (a *App) UseAll(m ...Middleware) {
	a.Use(m...)
	for _, mw := range m {
		a.protocolMiddlewares = append(a.protocolMiddlewares, protocolMiddleware{wrap: asProtocol(mw, a.Router), onRouter: true})
	}
}

// GET registers a handler for GET requests to path.
func (a *App) GET(path string, h Handler, m ...Middleware) *Route {
	return a.Router.GET(path, h, m...)
}

// POST registers a handler for POST requests to path.
func (a *App) POST(path string, h Handler, m ...Middleware) *Route {
	return a.Router.POST(path, h, m...)
}

// PUT registers a handler for PUT requests to path.
func (a *App) PUT(path string, h Handler, m ...Middleware) *Route {
	return a.Router.PUT(path, h, m...)
}

// PATCH registers a handler for PATCH requests to path.
func (a *App) PATCH(path string, h Handler, m ...Middleware) *Route {
	return a.Router.PATCH(path, h, m...)
}

// DELETE registers a handler for DELETE requests to path.
func (a *App) DELETE(path string, h Handler, m ...Middleware) *Route {
	return a.Router.DELETE(path, h, m...)
}

// HEAD registers a handler for HEAD requests to path. Without one the GET route
// of the path answers them, and its body is left out.
func (a *App) HEAD(path string, h Handler, m ...Middleware) *Route {
	return a.Router.HEAD(path, h, m...)
}

// OPTIONS registers a handler for OPTIONS requests to path. Without one the router
// answers them with 204 and the Allow header. A CORS preflight does not reach
// either when middleware.CORS is installed.
func (a *App) OPTIONS(path string, h Handler, m ...Middleware) *Route {
	return a.Router.OPTIONS(path, h, m...)
}

// ANY registers the same handler for every common HTTP method.
func (a *App) ANY(path string, h Handler, m ...Middleware) Routes {
	return a.Router.ANY(path, h, m...)
}

// Group returns a route group sharing a path prefix and middleware.
func (a *App) Group(prefix string, m ...Middleware) *Group {
	if prefix == "" {
		prefix = "/"
	}
	if prefix[0] != '/' {
		prefix = "/" + prefix
	}
	return &Group{prefix: prefix, router: a.Router, middlewares: m}
}

// EnableHealthCheck registers a plain-text liveness endpoint. It is exempt from
// unified JWT auth so probes do not need a token.
func (a *App) EnableHealthCheck(path string) {
	if path == "" {
		path = "/health"
	}
	a.Router.GET(path, func(c Context) error {
		c.RequestCtx.SetStatusCode(core.StatusOK)
		c.RequestCtx.SetBodyString("OK")
		return nil
	}).HideDoc().noAuth()
}

// GetRoutes returns metadata for every registered route.
func (a *App) GetRoutes() []*RouteInfo { return a.Router.Routes }

// IsMaster reports whether this is the parent process, which is always true
// unless multiprocess mode spawned it as a child.
func (a *App) IsMaster() bool {
	return os.Getenv("GOICHI_CHILD") != "1"
}

// OnShutdown registers functions to run once the server has stopped: after
// SIGINT, SIGTERM, Stop or Shutdown, when the running requests have finished or
// run out of time.
func (a *App) OnShutdown(f ...func()) {
	a.onShutdown = append(a.onShutdown, f...)
}

func (a *App) runShutdownHooks() {
	if len(a.onShutdown) == 0 {
		return
	}
	log.Print("🔄 Running shutdown hooks...")
	for _, f := range a.onShutdown {
		f()
	}
	log.Print("✅ All shutdown hooks completed")
}

// Listen binds addr and serves every registered protocol until the process
// receives SIGINT or SIGTERM, or Stop or Shutdown is called. It returns nil when
// the app has stopped, so log.Fatal(app.Listen(addr)) would end a clean stop
// with status 1: look at the error first. A reason not to serve, such as a port
// that is taken, is also logged.
func (a *App) Listen(addr string) error {
	if err := a.prepare(); err != nil {
		return a.notServing(err)
	}

	return a.notServing(a.serveOn(func() (net.Listener, error) { return net.Listen("tcp", addr) }, addr, listenShutdownTimeout))
}

// Serve is Listen on a listener that is open already, such as a Unix socket, one
// that systemd passes on, or a port the system chose for a test. It closes ln when it
// returns, and closing ln stops the app as Stop does. Clients of a Unix socket have no
// address: set ServerConfig.TrustedProxies to "unix" for Context.ClientIP to believe the
// proxy in front, or they share one rate limit. TLS is added as in Listen, so ln itself must not speak it.
func (a *App) Serve(ln net.Listener) error {
	if err := a.prepare(); err != nil {
		_ = ln.Close()
		return a.notServing(err)
	}
	opened := false
	err := a.serveOn(func() (net.Listener, error) {
		opened = true
		return ln, nil
	}, ln.Addr().String(), listenShutdownTimeout)
	if !opened {
		_ = ln.Close()
	}
	return a.notServing(err)
}

// checkMultiprocess rejects the configurations in which the multiprocess model
// cannot work, rather than starting and misbehaving.
func (a *App) checkMultiprocess() error {
	if a.Config.Server.EnablePortMultiplexing {
		return errors.New("server.multiprocess cannot be combined with server.enablePortMultiplexing: each child would demultiplex its own connections and run its own protocol servers, so broker subscriptions and sessions would be split across processes")
	}
	if c := a.Config.Server.TLSConfig; c != nil && slices.Contains(c.NextProtos, acmeALPN) {
		return errors.New("server.multiprocess cannot be combined with a TLSConfig that gets certificates over ACME: every child would request and renew the certificates on its own and spend the CA's rate limits; run a single process")
	}
	if !multiprocessSupported {
		return fmt.Errorf("server.multiprocess requires SO_REUSEPORT, which %s does not provide: run a single process, or put several instances behind a load balancer", runtime.GOOS)
	}
	return nil
}

// superviseChildren runs the master side of the multiprocess model. Each child
// re-executes this binary and binds the same port with SO_REUSEPORT, so the
// kernel balances connections between them. The master owns no listener; it
// replaces children that exit, and on shutdown stops them and waits for them.
func (a *App) superviseChildren() error {
	num := a.Config.Server.NumChildren
	if num <= 0 {
		num = runtime.GOMAXPROCS(0)
	}

	spawn := func() (int, error) {
		cmd := exec.Command(os.Args[0], os.Args[1:]...)
		cmd.Env = append(os.Environ(), "GOICHI_CHILD=1")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			return 0, err
		}
		return cmd.Process.Pid, nil
	}

	children := &childSet{pids: make(map[int]struct{}, num), empty: make(chan struct{})}
	timeout := a.shutdownTimeout(gracefulShutdownTimeout) + masterExtraWait
	if !a.life.enter(timeout) {
		return nil
	}
	for i := 0; i < num; i++ {
		if _, err := children.add(spawn); err != nil {
			err = fmt.Errorf("failed to start child process %d of %d: %w", i+1, num, err)
			children.terminate()
			a.leave(err)
			return err
		}
	}

	startMonitor(func(pid int) {
		if !children.remove(pid) {
			return
		}
		pid, err := children.add(spawn)
		if err != nil {
			log.Printf("⚠️  Failed to restart child process: %v", err)
			return
		}
		if pid != 0 {
			log.Printf("🔄 Restarted child process with PID: %d", pid)
		}
	})

	if *a.Config.Server.ShowStartup {
		log.Printf("👪 %s master supervising %d child processes", a.Config.Server.AppName, num)
	}

	ctx, cancel, err := a.awaitStop(nil, timeout)
	if err != nil {
		a.leave(err)
		return err
	}
	defer cancel()

	children.terminate()
	select {
	case <-children.empty:
	case <-ctx.Done():
		err = ctx.Err()
	}
	a.leave(err)
	return err
}

type childSet struct {
	mu       sync.Mutex
	pids     map[int]struct{}
	stopping bool
	empty    chan struct{}
}

func (cs *childSet) add(spawn func() (int, error)) (int, error) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.stopping {
		return 0, nil
	}
	pid, err := spawn()
	if err == nil {
		cs.pids[pid] = struct{}{}
	}
	return pid, err
}

func (cs *childSet) remove(pid int) (restart bool) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if _, ok := cs.pids[pid]; !ok {
		return false
	}
	delete(cs.pids, pid)
	if cs.stopping && len(cs.pids) == 0 {
		close(cs.empty)
	}
	return !cs.stopping
}

func (cs *childSet) terminate() {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.stopping = true
	if len(cs.pids) == 0 {
		close(cs.empty)
	}
	for pid := range cs.pids {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Signal(syscall.SIGTERM)
		}
	}
}

// ListenGraceful binds addr like Listen, and additionally supports the
// multiprocess model configured by ServerConfig.Multiprocess.
func (a *App) ListenGraceful(addr string) error {
	if a.Config.Server.Multiprocess {
		if err := a.checkMultiprocess(); err != nil {
			return a.notServing(err)
		}
		if os.Getenv("GOICHI_CHILD") != "1" {
			if err := a.ValidateConfig(); err != nil {
				return a.notServing(err)
			}
			return a.notServing(a.superviseChildren())
		}
	}

	if err := a.prepare(); err != nil {
		return a.notServing(err)
	}

	lc := getListenConfig(a.Config.Server.Multiprocess)
	return a.notServing(a.serveOn(func() (net.Listener, error) { return lc.Listen(context.Background(), "tcp", addr) }, addr, gracefulShutdownTimeout))
}

// prepare validates the configuration and finalises the route table. It runs
// before the listener is bound so misconfiguration fails fast, and only once:
// Test and Listen may both call it.
func (a *App) prepare() error {
	a.prepareOnce.Do(func() {
		if err := a.ValidateConfig(); err != nil {
			a.prepareErr = err
			return
		}
		a.registerFavicon()
		if err := a.registerAllDocs(); err != nil {
			a.prepareErr = err
			return
		}
		a.Router.Build()
	})
	return a.prepareErr
}

// newServer builds the fasthttp server for the main listener.
func (a *App) newServer() *fasthttp.Server {
	a.Router.requests = a.life.requests
	return &fasthttp.Server{
		Handler:               panicGuard(a.Router.HandleRequest),
		SecureErrorLogMessage: true,
		MaxRequestBodySize:    a.Config.Server.MaxRequestBodySize,
		Concurrency:           a.Config.Server.Concurrency,
		MaxConnsPerIP:         a.Config.Server.MaxConnsPerIP,
		MaxRequestsPerConn:    a.Config.Server.MaxRequestsPerConn,
		ReadBufferSize:        a.Config.Server.ReadBufferSize,
		ErrorHandler:          netutil.RequestErrorWith(a.Config.Server.RequestError),
		CloseOnShutdown:       true,
		Name:                  a.Config.Server.ServerHeader,
		NoDefaultServerHeader: a.Config.Server.ServerHeader == "",
	}
}

// panicGuard is the last line of defence: fasthttp does not recover panics, so
// one escaping a handler would otherwise terminate the whole process.
func panicGuard(next fasthttp.RequestHandler) fasthttp.RequestHandler {
	return func(ctx *fasthttp.RequestCtx) {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[PANIC] %s %s: %v\n%s", ctx.Method(), logtext.Safe(ctx.Path()), logtext.Value(r), debug.Stack())
				ctx.ResetBody()
				ctx.SetStatusCode(core.StatusInternalServerError)
				_ = core.WriteJSONError(ctx, "internal server error")
			}
		}()
		next(ctx)
	}
}

// displayHost renders addr as a browsable URL for the startup banner.
func displayHost(addr string, tls bool) string {
	scheme := "http://"
	if tls {
		scheme = "https://"
	}
	switch {
	case addr == "":
		return scheme + "localhost"
	case addr[0] == ':':
		return scheme + "localhost" + addr
	default:
		return scheme + addr
	}
}

// serve runs the fasthttp server over ln, using TLS when a cert/key is configured.
func (a *App) serve(server *fasthttp.Server, ln net.Listener) error {
	cfg := &a.Config.Server
	ln = newTimeoutListener(ln, cfg.ReadTimeout, cfg.WriteTimeout, cfg.IdleTimeout, cfg.Concurrency)
	if cfg.TLSEnabled() && cfg.EnablePortMultiplexing {
		return server.Serve(tlsView{ln})
	}
	if cfg.TLSConfig != nil {
		conf, err := a.mainTLS()
		if err != nil {
			return err
		}
		return server.Serve(tls.NewListener(ln, conf))
	}
	if cfg.TLSEnabled() {
		return server.ServeTLS(ln, a.Config.Server.TLSCertFile, a.Config.Server.TLSKeyFile)
	}
	return server.Serve(ln)
}

func (a *App) registerFavicon() {
	for _, r := range a.Router.Routes {
		if r.Method == "GET" && strings.EqualFold(strings.TrimSuffix(r.Path, "/"), "/favicon.ico") {
			return
		}
	}
	const faviconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32">
  <rect width="32" height="32" rx="8" fill="#E24B4A"/>
  <text x="16" y="23" font-family="system-ui,sans-serif" font-size="20" font-weight="700"
        text-anchor="middle" fill="#ffffff">G</text>
</svg>`
	a.Router.GET("/favicon.ico", func(c Context) error {
		c.RequestCtx.SetContentType("image/svg+xml")
		c.RequestCtx.Response.Header.Set("Cache-Control", "public, max-age=86400")
		c.RequestCtx.SetBodyString(faviconSVG)
		return nil
	}).HideDoc().noAuth()
}

func (a *App) registerAllDocs() error {
	if a.Config.Docs.Enable {
		err := a.registerSingleDoc(DocsConfig{
			Path:        a.Config.Docs.Path,
			Title:       a.Config.Docs.Title,
			Desc:        a.Config.Docs.Desc,
			PageTitle:   a.Config.Docs.PageTitle,
			DarkMode:    a.Config.Docs.DarkMode,
			ScalarJSURL: a.Config.Docs.ScalarJSURL,
			SwaggerPath: a.Config.Docs.SwaggerPath,
			Security:    a.Config.Docs.Security,
			Filter:      a.Config.Docs.Filter,
			Spec:        a.Config.Docs.Spec,
			Auto:        a.Config.Docs.Auto,
			Version:     a.Config.Docs.Version,
			Middleware:  a.Config.Docs.Middleware,

			DisableScalar:  a.Config.Docs.DisableScalar,
			SwaggerUIURL:   a.Config.Docs.SwaggerUIURL,
			DescribeFields: a.Config.Docs.DescribeFields,
		})
		if err != nil {
			return err
		}
	}

	for _, config := range a.docsConfigs {
		if err := a.registerSingleDoc(config); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) registerSingleDoc(config DocsConfig) error {
	schema := config.Spec
	switch {
	case config.Auto:
		var err error
		if schema, _, err = a.autoSchema(config); err != nil {
			return fmt.Errorf("goichi: the docs at %q: %w", config.Path, err)
		}
	case schema == nil:
		schema = []byte(a.generateSchema(config))
	}

	jsonPath := config.Path + "/openapi.json"
	err := a.docsRoute("Path", jsonPath, func(c Context) error {
		c.RequestCtx.SetContentType("application/json")
		c.RequestCtx.Response.SetBodyRaw(schema)
		return nil
	}, config.Middleware)

	if err == nil && !config.DisableScalar {
		page := openapi.ScalarHTML(config.PageTitle, jsonPath, config.DarkMode, config.ScalarJSURL)
		err = a.docsRoute("Path", config.Path, docsPage(page, openapi.ScalarCSP(config.ScalarJSURL)), config.Middleware)
	}
	if err == nil && config.SwaggerPath != "" {
		page, csp := openapi.SwaggerHTML(config.PageTitle, jsonPath, config.DarkMode, config.SwaggerUIURL)
		err = a.docsRoute("SwaggerPath", config.swaggerPath(), docsPage(page, csp), config.Middleware)
	}
	return err
}

func (d *DocsConfig) swaggerPath() string {
	return "/" + strings.TrimPrefix(d.SwaggerPath, "/")
}

func docsPage(page, csp string) Handler {
	return func(c Context) error {
		c.RequestCtx.Response.Header.Set("Content-Security-Policy", csp)
		c.RequestCtx.SetContentType("text/html; charset=utf-8")
		c.RequestCtx.SetBodyString(page)
		return nil
	}
}

// docsRoute adds a route of the docs, unless the app or another docs page has that
// path already: the router would let the docs win without a word.
func (a *App) docsRoute(option, path string, h Handler, m []Middleware) error {
	for _, r := range a.Router.Routes {
		if r.Method == "GET" && a.Router.samePath(r.Path, path) {
			return fmt.Errorf("goichi: the docs need GET %s, and the app or another docs page has a route there: change DocsConfig.%s", path, option)
		}
	}
	a.Router.GET(path, h, m...).HideDoc().noAuth()
	return nil
}

// MissingDocs lists what the documents with Auto leave unsaid: each field and
// parameter without a description and each route without a Summary, with the Go
// field to mend. A test that wants an empty list keeps a document complete:
//
//	for _, m := range app.MissingDocs() {
//		t.Error(m)
//	}
//
// Routes that are not in the document, and the Spec it adds to, are not looked
// at. An app that has no document with Auto, or whose document cannot be built,
// gets that as the only entry, so the test does not pass for nothing.
func (a *App) MissingDocs() []string {
	configs := slices.Clone(a.docsConfigs)
	if a.Config.Docs.Enable {
		configs = append([]DocsConfig{a.Config.Docs}, configs...)
	}
	var missing []string
	auto := false
	for _, config := range configs {
		if !config.Auto {
			continue
		}
		auto = true
		_, m, err := a.autoSchema(config)
		if err != nil {
			return []string{fmt.Sprintf("the docs at %q: %v", config.Path, err)}
		}
		for _, s := range m {
			if !slices.Contains(missing, s) {
				missing = append(missing, s)
			}
		}
	}
	if !auto {
		return []string{"the app has no docs with Auto"}
	}
	return missing
}

// checkExample reports why value, in JSON, is no example of field: the field
// cannot hold it, or the app's validation refuses it.
func (a *App) checkExample(field reflect.StructField, value []byte, quoted bool) error {
	opt := ""
	if quoted {
		opt = ",string"
	}
	field = reflect.StructField{Name: "V", Type: field.Type, Tag: reflect.StructTag(`json:"example` + opt + `" validate:` + strconv.Quote(field.Tag.Get("validate")))}
	v := reflect.New(reflect.StructOf([]reflect.StructField{field})).Interface()
	if err := json.Unmarshal(slices.Concat([]byte(`{"example":`), value, []byte(`}`)), v); err != nil {
		return err
	}
	if a.Config.Validator != nil {
		return a.Config.Validator(v)
	}
	return core.Validate(v)
}

func (a *App) autoSchema(config DocsConfig) ([]byte, []string, error) {
	var routes []autodoc.Route
	for _, r := range a.Router.Routes {
		if r.in == nil || r.HideDoc || (config.Filter != nil && !config.Filter(r)) {
			continue
		}
		body := r.out
		reply := isReplyType(body)
		if reply {
			body = body.Field(1).Type
		}
		kind := outKindOf(body)
		contentType := ""
		if r.bodyType != nil {
			contentType = *r.bodyType
		}
		routes = append(routes, autodoc.Route{
			Method:  r.Method,
			Path:    r.Path,
			Summary: r.Summary,
			Desc:    r.Description,
			Tags:    r.Tags,
			NoAuth:  r.NoAuth || r.noAuthDoc,
			In:      r.in,
			Bind:    r.in.NumField() > 0,
			Out:     body,
			Kind:    [...]autodoc.Kind{outJSON: autodoc.JSON, outText: autodoc.Text, outBytes: autodoc.Bytes, outEmpty: autodoc.Empty}[kind],
			Status:  defaultStatus(r.Method, kind),
			Reply:   reply,
			Type:    contentType,
			More:    r.Responses,
		})
	}
	opts := autodoc.Options{Title: config.Title, Desc: config.Desc, Version: config.Version, ErrorBody: a.Router.ErrorHandler == nil, Describe: config.DescribeFields, CheckExample: a.checkExample}
	if config.Spec != nil {
		return autodoc.Merge(config.Spec, opts, routes)
	}
	security := config.Security
	if security == openapi.SecurityNone {
		security = a.Config.Security
	}
	opts.Security = string(security)
	return autodoc.Build(opts, routes)
}

func (a *App) generateSchema(config DocsConfig) string {
	raw := make([]*openapi.RouteInfo, 0, len(a.Router.Routes))
	for _, r := range a.Router.Routes {
		if r.Path == "/favicon.ico" {
			continue
		}

		if r.HideDoc {
			continue
		}

		if config.Filter != nil && !config.Filter(r) {
			continue
		}

		raw = append(raw, &openapi.RouteInfo{
			Method:        r.Method,
			Path:          r.Path,
			Summary:       r.Summary,
			Description:   r.Description,
			Tags:          r.Tags,
			ResponseModel: r.ResponseModel,
			Responses:     r.Responses,
			RequestModel:  r.RequestModel,
			NoAuth:        r.NoAuth || r.noAuthDoc,
			HideDoc:       r.HideDoc,
			ContentType:   r.ContentType,
		})
	}
	security := config.Security
	if security == openapi.SecurityNone {
		security = a.Config.Security
	}
	spec := openapi.GenerateSchema(config.Title, config.Desc, raw, security)
	if v := config.Version; v != "1.0.0" {
		quoted, _ := json.Marshal(v)
		spec = strings.Replace(spec, `,"version":"1.0.0"},`, `,"version":`+string(quoted)+`},`, 1)
	}
	return spec
}
