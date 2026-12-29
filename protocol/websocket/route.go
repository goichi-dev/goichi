package websocket

import (
	"context"
	"errors"
	"log"
	"maps"
	"net/netip"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/fasthttp/websocket"
	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/detached"
	"github.com/goichi-dev/goichi/internal/json"
	"github.com/goichi-dev/goichi/internal/logtext"
	"github.com/goichi-dev/goichi/internal/origin"
	"github.com/valyala/fasthttp"
)

const (
	// Text and Binary are the two kinds of message.
	Text   = websocket.TextMessage
	Binary = websocket.BinaryMessage

	lingerTimeout = time.Second
)

// Config tunes Handle. The zero value is ready to use.
type Config struct {
	// AllowedOrigins lists the sites whose pages may connect, such as
	// "https://app.example.com". Browsers send cookies along and do not stop
	// other sites from connecting, so empty allows only pages served from the
	// same host, and "*" must be asked for. A client that sends no Origin, which
	// is any program but a browser, is always let through: authenticate it. On an
	// app that trusts its network, put middleware.AllowedHosts in front: a site can
	// give its own name the app's address and so pass for the same host.
	AllowedOrigins []string
	// Subprotocols lists the subprotocols the server speaks, preferred first.
	Subprotocols []string
	// MaxMessageSize is the largest message accepted, in bytes. A larger one
	// closes the connection. Defaults to 1 MiB.
	MaxMessageSize int64
	// MaxConnections caps the connections open on the route at once. Over it
	// the upgrade gets 503; when many arrive at the same moment, a connection
	// over it may instead be closed right after the upgrade with code 1013, try
	// again later. Defaults to 10000.
	MaxConnections int
	// PongWait is how long a client may stay silent, pongs included, while the
	// handler reads. Defaults to 60 seconds.
	PongWait time.Duration
	// PingInterval is how often the client is pinged. Defaults to nine tenths
	// of PongWait.
	PingInterval time.Duration
	// WriteTimeout is how long one write may wait for a client that does not
	// read, after which the connection is closed. Defaults to 10 seconds.
	WriteTimeout time.Duration
}

func (c *Config) setDefaults() {
	if c.MaxMessageSize <= 0 {
		c.MaxMessageSize = defaultMaxMessageSize
	}
	if c.MaxConnections <= 0 {
		c.MaxConnections = 10000
	}
	if c.PongWait <= 0 {
		c.PongWait = time.Minute
	}
	if c.PingInterval <= 0 {
		c.PingInterval = max(c.PongWait*9/10, time.Millisecond)
	}
	if c.WriteTimeout <= 0 {
		c.WriteTimeout = defaultWriteTimeout
	}
}

// Conn is one client of a Handle route. Write, WriteJSON, Close and Context may
// be used from several goroutines at once; Read from one at a time. After the
// handler returns every call fails.
type Conn struct {
	sock        *socket
	ctx         context.Context
	cancel      context.CancelFunc
	cfg         *Config
	params      []core.Param
	query       map[string]string
	locals      map[string]any
	claims      map[string]any
	ip          netip.Addr
	subprotocol string

	readMu     sync.Mutex
	writeMu    sync.Mutex
	closeSent  atomic.Bool
	discarding atomic.Bool
}

// Handle serves a WebSocket on an ordinary route: the route's middleware runs
// before the upgrade, so authentication, rate limits and Set work as they do
// anywhere else, and fn gets the result.
//
//	app.GET("/ws/:room", websocket.Handle(func(c *websocket.Conn) error {
//		for {
//			kind, msg, err := c.Read()
//			if err != nil {
//				return err
//			}
//			if err := c.Write(kind, msg); err != nil {
//				return err
//			}
//		}
//	}), auth)
//
// fn runs for as long as the connection should live. When it returns nil the
// client gets a normal close; an error other than the client going away is
// logged and closes with 1011, without its text, and so does a panic. On
// shutdown the client gets 1001 and Context is cancelled, but App.Shutdown does
// not wait for fn.
//
// A request that is no WebSocket upgrade gets 426. The token is checked once,
// at the upgrade: an fn that runs for long must check for itself that the user
// may still listen. The Timeout middleware cannot wrap the route.
func Handle(fn func(c *Conn) error, cfg ...Config) core.Handler {
	var conf Config
	if len(cfg) > 0 {
		conf = cfg[0]
	}
	conf.setDefaults()
	conf.AllowedOrigins = slices.Clone(conf.AllowedOrigins)

	var active atomic.Int64
	upgrader := websocket.FastHTTPUpgrader{
		Subprotocols: slices.Clone(conf.Subprotocols),
		CheckOrigin: func(ctx *fasthttp.RequestCtx) bool {
			return origin.Allowed(ctx, conf.AllowedOrigins)
		},
		Error: func(ctx *fasthttp.RequestCtx, status int, _ error) {
			ctx.SetStatusCode(status)
			ctx.Response.Header.Set("Sec-WebSocket-Version", "13")
			_ = core.WriteJSONError(ctx, fasthttp.StatusMessage(status))
		},
	}

	return func(c *core.Context) error {
		ctx := c.RequestCtx
		if !websocket.FastHTTPIsWebSocketUpgrade(ctx) {
			ctx.Response.Header.Set("Upgrade", "websocket")
			return c.Status(core.StatusUpgradeRequired).JSON(map[string]string{"error": "websocket upgrade required"})
		}
		if detached.Is(c.Context()) {
			return errors.New("websocket: the Timeout middleware cannot wrap a WebSocket route")
		}
		if active.Load() >= int64(conf.MaxConnections) {
			return c.Status(core.StatusServiceUnavailable).JSON(map[string]string{"error": "too many connections"})
		}

		conn := &Conn{
			cfg:    &conf,
			params: slices.Clone(c.Params),
			locals: maps.Clone(c.Locals),
			claims: c.JWTClaims,
			ip:     c.ClientIP(),
		}
		if ctx.QueryArgs().Len() > 0 {
			conn.query = c.Queries()
		}
		conn.ctx, conn.cancel = context.WithCancel(context.Background())
		stopping := ctx.Done()

		if err := upgrader.Upgrade(ctx, func(ws *websocket.Conn) {
			defer active.Add(-1)
			over := active.Add(1) > int64(conf.MaxConnections)
			conn.serve(ws, fn, stopping, over)
		}); err != nil {
			conn.cancel()
			return nil
		}
		conn.subprotocol = string(ctx.Response.Header.Peek("Sec-WebSocket-Protocol"))
		return nil
	}
}

func (c *Conn) serve(ws *websocket.Conn, fn func(*Conn) error, stopping <-chan struct{}, over bool) {
	c.sock = &socket{Conn: ws}
	defer c.sock.end()
	defer c.cancel()

	if over {
		c.Close(websocket.CloseTryAgainLater, "")
		return
	}

	ws.SetReadLimit(c.cfg.MaxMessageSize)
	c.sock.readWithin(c.cfg.PongWait)
	ws.SetPongHandler(func(string) error { c.sock.readWithin(c.cfg.PongWait); return nil })
	ws.SetPingHandler(func(data string) error {
		c.sock.readWithin(c.cfg.PongWait)
		_ = ws.WriteControl(websocket.PongMessage, []byte(data), time.Now().Add(c.cfg.WriteTimeout))
		return nil
	})

	if c.sock.use() {
		go c.watch(stopping)
	}

	code := websocket.CloseNormalClosure
	if err := c.run(fn); err != nil && c.ctx.Err() == nil {
		log.Printf("[ERROR] websocket: %v", logtext.Value(err))
		code = websocket.CloseInternalServerErr
	}
	c.Close(code, "")
	c.linger()
}

func (c *Conn) run(fn func(*Conn) error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[PANIC] websocket handler: %v\n%s", logtext.Value(r), debug.Stack())
			c.Close(websocket.CloseInternalServerErr, "")
			err = nil
		}
	}()
	return fn(c)
}

// linger lets the client read the close frame: closing a socket that still
// holds unread data would discard it.
func (c *Conn) linger() {
	if c.ctx.Err() != nil || !c.readMu.TryLock() {
		return
	}
	defer c.readMu.Unlock()
	c.sock.SetPongHandler(nil)
	c.sock.SetPingHandler(nil)
	c.sock.readWithin(lingerTimeout)
	for {
		if _, _, err := c.sock.NextReader(); err != nil {
			return
		}
	}
}

func (c *Conn) watch(stopping <-chan struct{}) {
	defer c.sock.release()
	ticker := time.NewTicker(c.cfg.PingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if c.closeSent.Load() {
				continue
			}
			if c.sock.WriteControl(websocket.PingMessage, nil, time.Now().Add(c.cfg.WriteTimeout)) != nil && !c.closeSent.Load() {
				c.drop()
				return
			}
		case <-stopping:
			c.Close(websocket.CloseGoingAway, "")
			c.drop()
			return
		case <-c.ctx.Done():
			return
		}
	}
}

func (c *Conn) drop() {
	c.cancel()
	c.sock.kill()
}

// Read returns the next message and its kind, Text or Binary. It fails once the
// client has left, sent too large a message or stayed silent for PongWait;
// return that error from the handler.
func (c *Conn) Read() (kind int, data []byte, err error) {
	if !c.sock.use() {
		return 0, nil, errGone
	}
	defer c.sock.release()
	c.readMu.Lock()
	defer c.readMu.Unlock()
	if c.ctx.Err() != nil {
		return 0, nil, errGone
	}
	kind, data, err = c.sock.ReadMessage()
	if err != nil {
		c.cancel()
		return 0, nil, err
	}
	c.sock.readWithin(c.cfg.PongWait)
	return kind, data, nil
}

// ReadJSON reads the next message into v.
func (c *Conn) ReadJSON(v any) error {
	_, data, err := c.Read()
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

// DiscardReads is for a handler that only sends. It reads in the background and
// throws the messages away, so that Context is cancelled as soon as the client
// leaves instead of when a ping fails. Do not call Read afterwards.
func (c *Conn) DiscardReads() {
	if c.discarding.Swap(true) || !c.sock.use() {
		return
	}
	go func() {
		defer c.sock.release()
		defer c.drop()
		c.readMu.Lock()
		defer c.readMu.Unlock()
		for {
			if _, _, err := c.sock.NextReader(); err != nil {
				return
			}
			c.sock.readWithin(c.cfg.PongWait)
		}
	}()
}

// Write sends one message of the given kind, Text or Binary. When it fails the
// connection is over.
func (c *Conn) Write(kind int, data []byte) error {
	if kind != Text && kind != Binary {
		return errors.New("websocket: the kind of a message is Text or Binary")
	}
	if !c.sock.use() {
		return errGone
	}
	defer c.sock.release()
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closeSent.Load() || c.ctx.Err() != nil {
		return errGone
	}
	_ = c.sock.SetWriteDeadline(time.Now().Add(c.cfg.WriteTimeout))
	if err := c.sock.WriteMessage(kind, data); err != nil {
		c.drop()
		return err
	}
	return nil
}

// WriteJSON sends v as a text message.
func (c *Conn) WriteJSON(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.Write(Text, data)
}

// Close ends the connection with a code of your own, 4000 to 4999, or one of
// the standard ones, and a reason of at most 123 bytes the client can read.
// Return from the handler afterwards.
func (c *Conn) Close(code int, reason string) {
	if !c.sock.use() {
		return
	}
	defer c.sock.release()
	if c.closeSent.Swap(true) {
		return
	}
	if len(reason) > 123 {
		reason = strings.ToValidUTF8(reason[:123], "")
	}
	_ = c.sock.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(lingerTimeout))
}

// Context is cancelled when the connection ends or the server stops.
func (c *Conn) Context() context.Context { return c.ctx }

// Param returns a path parameter of the route.
func (c *Conn) Param(key string) string {
	for i := len(c.params) - 1; i >= 0; i-- {
		if c.params[i].Key == key {
			return c.params[i].Value
		}
	}
	return ""
}

// Query returns a parameter of the URL the client connected to.
func (c *Conn) Query(key string) string { return c.query[key] }

// Get returns a value the middleware stored with Context.Set, or nil.
func (c *Conn) Get(key string) any { return c.locals[key] }

// JWT returns the verified claims of the client's token, or nil.
func (c *Conn) JWT() map[string]any { return c.claims }

// ClientIP returns the client's address, as Context.ClientIP does.
func (c *Conn) ClientIP() netip.Addr { return c.ip }

// Subprotocol returns the subprotocol agreed on, or "".
func (c *Conn) Subprotocol() string { return c.subprotocol }
