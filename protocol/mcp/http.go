package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/goccy/go-json"
	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/logtext"
	"github.com/goichi-dev/goichi/internal/netutil"
	"github.com/goichi-dev/goichi/internal/reqctx"
	"github.com/goichi-dev/goichi/middleware"
	"github.com/valyala/fasthttp"
)

var (
	supportedVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26"}
	forwardingHeaders = []string{"Forwarded", "X-Forwarded-For", "X-Real-IP", "CF-Connecting-IP"}
	errTimedOut       = errors.New("timed out")
)

const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternalError  = -32603
	codeNotFound       = -32002

	readTimeout = 30 * time.Second
)

// HTTPConfig configures the Streamable HTTP transport of an MCP server, the
// transport MCP clients such as Claude Code connect to by URL.
type HTTPConfig struct {
	Enabled     bool
	Port        int
	Address     string
	TLSCertFile string
	TLSKeyFile  string

	// Path is the single endpoint clients POST to. Default "/mcp".
	Path string

	// AllowedOrigins lists the browser origins allowed to call the endpoint,
	// such as "https://app.example.com". A request whose Origin header is
	// neither listed nor on this machine (localhost, 127.0.0.1, [::1]) is
	// refused, which stops DNS-rebinding pages from reaching a local server.
	AllowedOrigins []string

	// Timeout is the deadline in seconds for one tool or prompt call. Default 30.
	Timeout int

	// MaxRequestBytes caps the size of one request body. Default 1MB.
	MaxRequestBytes int

	// RequireAuth rejects every request without a valid token. Implied when
	// unified auth is configured.
	RequireAuth bool

	// AllowAnonymous serves clients on other machines when no auth is
	// configured. Without it such a server answers only clients on this
	// machine that did not come through a proxy.
	AllowAnonymous bool

	// ServerName and ServerVersion are reported to clients. Defaults
	// "goichi-mcp" and "1.0.0".
	ServerName    string
	ServerVersion string

	// Instructions, when set, is sent to clients as guidance for the model.
	Instructions string
}

func (c *HTTPConfig) SetDefaults() {
	if c.Address == "" {
		c.Address = "0.0.0.0"
	}
	if c.Port == 0 {
		c.Port = 8093
	}
	if c.Path == "" {
		c.Path = "/mcp"
	} else if c.Path[0] != '/' {
		c.Path = "/" + c.Path
	}
	if c.Timeout <= 0 {
		c.Timeout = 30
	}
	if c.MaxRequestBytes <= 0 {
		c.MaxRequestBytes = 1 << 20
	}
	if c.ServerName == "" {
		c.ServerName = "goichi-mcp"
	}
	if c.ServerVersion == "" {
		c.ServerVersion = "1.0.0"
	}
}

// HTTPServer serves the tools, resources and prompts of an MCPServer over MCP
// Streamable HTTP. It answers each POST with a single JSON response and keeps
// no session state, so every request is authenticated on its own. Register it
// with App.RegisterProtocol: with port multiplexing it is mounted at Path on
// the main router, otherwise it listens on its own port.
type HTTPServer struct {
	mcp    *MCPServer
	config HTTPConfig

	mu         sync.RWMutex
	server     *fasthttp.Server
	listener   net.Listener
	bound      net.Listener
	isRunning  bool
	requests   *reqctx.Server
	serve      fasthttp.RequestHandler
	outerMW    func(fasthttp.RequestHandler) fasthttp.RequestHandler
	authVerify middleware.TokenVerifier
	authLookup string
}

// CallToolResult is the result of a tool call as MCP defines it. A tool
// handler may return one to control the content sent to the client; any other
// value is sent as text, and as structured content when it is a JSON object.
type CallToolResult struct {
	Content           []Content `json:"content"`
	StructuredContent any       `json:"structuredContent,omitempty"`
	IsError           bool      `json:"isError,omitempty"`
}

// Content is one item of a tool result.
type Content struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// TextContent returns a text content item.
func TextContent(text string) Content {
	return Content{Type: "text", Text: text}
}

type claimsCtxKey struct{}

// GetClaims returns the JWT claims of the request that called a tool or
// prompt over HTTP, or nil when the request carried no verified token.
func GetClaims(ctx context.Context) middleware.JWTClaims {
	c, _ := ctx.Value(claimsCtxKey{}).(middleware.JWTClaims)
	return c
}

// NewHTTPServer returns a Streamable HTTP transport for the tools, resources
// and prompts registered on srv.
func NewHTTPServer(srv *MCPServer, config HTTPConfig) *HTTPServer {
	config.SetDefaults()
	hs := &HTTPServer{mcp: srv, config: config, requests: reqctx.NewServer()}
	hs.serve = reqctx.Give(hs.answer, hs.serving)
	return hs
}

func (hs *HTTPServer) GetName() string { return "mcp-http" }

func (hs *HTTPServer) GetInfo() string {
	return fmt.Sprintf("MCP Streamable HTTP: %s (Port %d)", hs.config.Path, hs.config.Port)
}

func (hs *HTTPServer) GetPaths() []string { return []string{hs.config.Path} }

func (hs *HTTPServer) SetAuthSecret(secret string) {
	hs.SetAuthVerifier(middleware.SecretVerifier(secret))
}

// SetAuthVerifier sets the check for tokens. Nil disables token checks.
func (hs *HTTPServer) SetAuthVerifier(v middleware.TokenVerifier) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	hs.authVerify = v
}

func (hs *HTTPServer) SetAuthLookup(lookup string) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	hs.authLookup = lookup
}

func (hs *HTTPServer) SetListener(ln net.Listener) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	hs.listener = ln
}

// SetFastHTTPOuterMiddleware wraps the endpoint with App-level protocol middleware.
func (hs *HTTPServer) SetFastHTTPOuterMiddleware(wrap func(next fasthttp.RequestHandler) fasthttp.RequestHandler) {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	if hs.outerMW = nil; wrap != nil {
		hs.outerMW = func(next fasthttp.RequestHandler) fasthttp.RequestHandler {
			return reqctx.Give(wrap(next), hs.serving)
		}
	}
}

// serving returns what ends the contexts of requests at Stop, or nil when the
// server has no port of its own or is stopping.
func (hs *HTTPServer) serving() *reqctx.Server {
	hs.mu.RLock()
	defer hs.mu.RUnlock()
	if !hs.isRunning {
		return nil
	}
	return hs.requests
}

// Handler returns the endpoint handler, wrapped in the protocol middleware.
func (hs *HTTPServer) Handler() func(ctx *fasthttp.RequestCtx) {
	h := hs.serve
	hs.mu.RLock()
	outer := hs.outerMW
	hs.mu.RUnlock()
	if outer != nil {
		h = outer(h)
	}
	return h
}

func (hs *HTTPServer) Start(ctx context.Context) error {
	hs.mu.Lock()
	defer hs.mu.Unlock()
	if hs.isRunning {
		return nil
	}
	if !hs.config.Enabled {
		log.Printf("[MCP-HTTP] Disabled, skipping start")
		return nil
	}

	addr := net.JoinHostPort(hs.config.Address, strconv.Itoa(hs.config.Port))
	ln, err := netutil.OpenHTTP(hs.listener, addr, hs.config.TLSCertFile, hs.config.TLSKeyFile, readTimeout)
	if err != nil {
		return fmt.Errorf("mcp-http: %w", err)
	}
	hs.bound = ln

	path := hs.config.Path
	endpoint := hs.serve
	if hs.outerMW != nil {
		endpoint = hs.outerMW(endpoint)
	}
	hs.server = &fasthttp.Server{
		Handler: func(ctx *fasthttp.RequestCtx) {
			if string(ctx.Path()) != path {
				ctx.Error("Not Found", fasthttp.StatusNotFound)
				return
			}
			endpoint(ctx)
		},
		MaxRequestBodySize:    hs.config.MaxRequestBytes,
		ErrorHandler:          netutil.RequestError,
		ReadTimeout:           readTimeout,
		WriteTimeout:          time.Duration(hs.config.Timeout+30) * time.Second,
		IdleTimeout:           120 * time.Second,
		SecureErrorLogMessage: true,
		NoDefaultServerHeader: true,
	}
	hs.isRunning = true

	srv := hs.server
	go func() {
		if err := srv.Serve(ln); err != nil {
			log.Printf("[MCP-HTTP] Server error: %v", err)
		}
	}()

	log.Printf("[MCP-HTTP] Server started on %s%s", ln.Addr(), path)
	if hs.authVerify == nil && !hs.config.RequireAuth {
		if hs.config.AllowAnonymous {
			log.Printf("[MCP-HTTP] No auth configured and AllowAnonymous set: any client may call tools")
		} else {
			log.Printf("[MCP-HTTP] No auth configured: only clients on this machine are served (set AllowAnonymous to serve others)")
		}
	}
	return nil
}

func (hs *HTTPServer) Stop(ctx context.Context) error {
	hs.mu.Lock()
	srv := hs.server
	ln := hs.bound
	running := hs.isRunning
	requests := hs.requests
	hs.isRunning = false
	hs.server = nil
	if running {
		hs.listener = nil
		hs.requests = reqctx.NewServer()
	}
	hs.mu.Unlock()

	if !running || srv == nil {
		return nil
	}
	requests.Close()
	err := srv.ShutdownWithContext(ctx)
	requests.Expire()
	if ln != nil {
		_ = ln.Close()
	}
	log.Printf("[MCP-HTTP] Server stopped")
	return err
}

// IsEnabled reports whether Enabled is set in the configuration.
func (hs *HTTPServer) IsEnabled() bool { return hs.config.Enabled }

func (hs *HTTPServer) IsRunning() bool {
	hs.mu.RLock()
	defer hs.mu.RUnlock()
	return hs.isRunning
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcReply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func (hs *HTTPServer) answer(ctx *fasthttp.RequestCtx) {
	if !ctx.IsPost() {
		ctx.Response.Header.Set("Allow", "POST")
		httpError(ctx, fasthttp.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if origin := ctx.Request.Header.Peek("Origin"); len(origin) > 0 && !hs.originAllowed(string(origin)) {
		httpError(ctx, fasthttp.StatusForbidden, "origin not allowed")
		return
	}

	hs.mu.RLock()
	verify := hs.authVerify
	lookup := hs.authLookup
	hs.mu.RUnlock()

	var claims middleware.JWTClaims
	switch {
	case verify != nil:
		raw := middleware.ExtractToken(&core.Context{RequestCtx: ctx}, lookup)
		c, errMsg := verify(raw)
		if errMsg != "" {
			ctx.Response.Header.Set("WWW-Authenticate", "Bearer")
			httpError(ctx, fasthttp.StatusUnauthorized, "unauthorized")
			return
		}
		claims = c
		defer netutil.KeepPrivate(ctx)
	case hs.config.RequireAuth:
		httpError(ctx, fasthttp.StatusInternalServerError, "auth not configured")
		return
	case !hs.config.AllowAnonymous && !isDirectLocal(ctx):
		httpError(ctx, fasthttp.StatusForbidden, "forbidden")
		return
	}

	if !hasMediaType(ctx.Request.Header.ContentType(), "application/json") {
		httpError(ctx, fasthttp.StatusUnsupportedMediaType, "content type must be application/json")
		return
	}
	if !acceptsJSON(ctx.Request.Header.Peek("Accept")) {
		httpError(ctx, fasthttp.StatusNotAcceptable, "client must accept application/json")
		return
	}
	if v := ctx.Request.Header.Peek("MCP-Protocol-Version"); len(v) > 0 && !slices.Contains(supportedVersions, string(v)) {
		httpError(ctx, fasthttp.StatusBadRequest, "unsupported protocol version")
		return
	}

	body := ctx.PostBody()
	if len(body) > hs.config.MaxRequestBytes {
		httpError(ctx, fasthttp.StatusRequestEntityTooLarge, "request too large")
		return
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		writeReply(ctx, fasthttp.StatusBadRequest, rpcReply{JSONRPC: "2.0", ID: json.RawMessage("null"),
			Error: &rpcError{Code: codeInvalidRequest, Message: "batch requests are not supported"}})
		return
	}

	var msg rpcMessage
	if err := json.Unmarshal(trimmed, &msg); err != nil {
		writeReply(ctx, fasthttp.StatusBadRequest, rpcReply{JSONRPC: "2.0", ID: json.RawMessage("null"),
			Error: &rpcError{Code: codeParseError, Message: "parse error"}})
		return
	}
	isRequest := len(msg.ID) > 0 && string(msg.ID) != "null"
	if msg.JSONRPC != "2.0" || (msg.Method == "" && !isRequest) {
		writeReply(ctx, fasthttp.StatusBadRequest, rpcReply{JSONRPC: "2.0", ID: json.RawMessage("null"),
			Error: &rpcError{Code: codeInvalidRequest, Message: "invalid request"}})
		return
	}
	if !isRequest || msg.Method == "" {
		ctx.SetStatusCode(fasthttp.StatusAccepted)
		return
	}

	reqCtx := reqctx.Handed(ctx)
	if claims != nil {
		reqCtx = context.WithValue(reqCtx, claimsCtxKey{}, claims)
	}
	result, rerr := hs.dispatch(reqCtx, msg.Method, msg.Params)
	writeReply(ctx, fasthttp.StatusOK, rpcReply{JSONRPC: "2.0", ID: msg.ID, Result: result, Error: rerr})
}

func (hs *HTTPServer) dispatch(ctx context.Context, method string, params json.RawMessage) (any, *rpcError) {
	switch method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(params, &p)
		version := supportedVersions[0]
		if slices.Contains(supportedVersions, p.ProtocolVersion) {
			version = p.ProtocolVersion
		}
		result := map[string]any{
			"protocolVersion": version,
			"capabilities": map[string]any{
				"tools":     map[string]any{},
				"resources": map[string]any{},
				"prompts":   map[string]any{},
			},
			"serverInfo": map[string]string{
				"name":    hs.config.ServerName,
				"version": hs.config.ServerVersion,
			},
		}
		if hs.config.Instructions != "" {
			result["instructions"] = hs.config.Instructions
		}
		return result, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": hs.listTools()}, nil
	case "tools/call":
		return hs.callTool(ctx, params)
	case "resources/list":
		return map[string]any{"resources": hs.listResources()}, nil
	case "resources/read":
		return hs.readResource(params)
	case "prompts/list":
		return map[string]any{"prompts": hs.listPrompts()}, nil
	case "prompts/get":
		return hs.getPrompt(ctx, params)
	default:
		return nil, &rpcError{Code: codeMethodNotFound, Message: "method not found"}
	}
}

func (hs *HTTPServer) listTools() []map[string]any {
	ms := hs.mcp
	ms.mu.RLock()
	out := make([]map[string]any, 0, len(ms.tools))
	for _, t := range ms.tools {
		schema := t.InputSchema
		if schema == nil {
			schema = map[string]any{"type": "object"}
		}
		out = append(out, map[string]any{"name": t.Name, "description": t.Description, "inputSchema": schema})
	}
	ms.mu.RUnlock()
	slices.SortFunc(out, func(a, b map[string]any) int { return strings.Compare(a["name"].(string), b["name"].(string)) })
	return out
}

func (hs *HTTPServer) listResources() []map[string]any {
	ms := hs.mcp
	ms.mu.RLock()
	out := make([]map[string]any, 0, len(ms.resources))
	for _, r := range ms.resources {
		item := map[string]any{"uri": r.URI, "name": r.Name}
		if r.Description != "" {
			item["description"] = r.Description
		}
		if r.MimeType != "" {
			item["mimeType"] = r.MimeType
		}
		out = append(out, item)
	}
	ms.mu.RUnlock()
	slices.SortFunc(out, func(a, b map[string]any) int { return strings.Compare(a["uri"].(string), b["uri"].(string)) })
	return out
}

func (hs *HTTPServer) listPrompts() []map[string]any {
	ms := hs.mcp
	ms.mu.RLock()
	out := make([]map[string]any, 0, len(ms.prompts))
	for _, p := range ms.prompts {
		args := p.Arguments
		if args == nil {
			args = []PromptArgument{}
		}
		out = append(out, map[string]any{"name": p.Name, "description": p.Description, "arguments": args})
	}
	ms.mu.RUnlock()
	slices.SortFunc(out, func(a, b map[string]any) int { return strings.Compare(a["name"].(string), b["name"].(string)) })
	return out
}

func (hs *HTTPServer) callTool(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	var p struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.Name == "" {
		return nil, &rpcError{Code: codeInvalidParams, Message: "invalid params"}
	}
	hs.mcp.mu.RLock()
	tool, ok := hs.mcp.tools[p.Name]
	hs.mcp.mu.RUnlock()
	if !ok || tool.Handler == nil {
		return nil, &rpcError{Code: codeInvalidParams, Message: "unknown tool: " + p.Name}
	}
	if p.Arguments == nil {
		p.Arguments = map[string]any{}
	}

	result, err := runWithTimeout(ctx, hs.config.Timeout, func(c context.Context) (any, error) {
		return tool.Handler(c, p.Arguments)
	})
	if err != nil {
		return CallToolResult{Content: []Content{TextContent(err.Error())}, IsError: true}, nil
	}
	return toToolResult(result), nil
}

func toToolResult(v any) CallToolResult {
	switch r := v.(type) {
	case CallToolResult:
		if r.Content == nil {
			r.Content = []Content{}
		}
		return r
	case *CallToolResult:
		if r == nil {
			return CallToolResult{Content: []Content{}}
		}
		return toToolResult(*r)
	case nil:
		return CallToolResult{Content: []Content{}}
	case string:
		return CallToolResult{Content: []Content{TextContent(r)}}
	}
	b, err := json.Marshal(v)
	if err != nil {
		return CallToolResult{Content: []Content{TextContent("tool result could not be encoded")}, IsError: true}
	}
	res := CallToolResult{Content: []Content{TextContent(string(b))}}
	if len(b) > 0 && b[0] == '{' {
		res.StructuredContent = json.RawMessage(b)
	}
	return res
}

func (hs *HTTPServer) readResource(params json.RawMessage) (any, *rpcError) {
	var p struct {
		URI string `json:"uri"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.URI == "" {
		return nil, &rpcError{Code: codeInvalidParams, Message: "invalid params"}
	}
	hs.mcp.mu.RLock()
	r, ok := hs.mcp.resources[p.URI]
	var res Resource
	if ok {
		res = *r
	}
	hs.mcp.mu.RUnlock()
	if !ok {
		return nil, &rpcError{Code: codeNotFound, Message: "resource not found"}
	}

	item := map[string]any{"uri": res.URI}
	if res.MimeType != "" {
		item["mimeType"] = res.MimeType
	}
	switch c := res.Content.(type) {
	case string:
		item["text"] = c
	case []byte:
		item["blob"] = base64.StdEncoding.EncodeToString(c)
	case nil:
		item["text"] = ""
	default:
		b, err := json.Marshal(c)
		if err != nil {
			return nil, &rpcError{Code: codeInternalError, Message: "internal error"}
		}
		item["text"] = string(b)
	}
	return map[string]any{"contents": []any{item}}, nil
}

func (hs *HTTPServer) getPrompt(ctx context.Context, params json.RawMessage) (any, *rpcError) {
	var p struct {
		Name      string            `json:"name"`
		Arguments map[string]string `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.Name == "" {
		return nil, &rpcError{Code: codeInvalidParams, Message: "invalid params"}
	}
	hs.mcp.mu.RLock()
	prompt, ok := hs.mcp.prompts[p.Name]
	hs.mcp.mu.RUnlock()
	if !ok || prompt.Handler == nil {
		return nil, &rpcError{Code: codeInvalidParams, Message: "unknown prompt: " + p.Name}
	}
	args := make(map[string]any, len(p.Arguments))
	for k, v := range p.Arguments {
		args[k] = v
	}
	for _, a := range prompt.Arguments {
		if _, ok := p.Arguments[a.Name]; a.Required && !ok {
			return nil, &rpcError{Code: codeInvalidParams, Message: "missing required argument: " + a.Name}
		}
	}

	out, err := runWithTimeout(ctx, hs.config.Timeout, func(c context.Context) (any, error) {
		return prompt.Handler(c, args)
	})
	if err != nil {
		return nil, &rpcError{Code: codeInternalError, Message: err.Error()}
	}
	text, _ := out.(string)
	result := map[string]any{
		"messages": []any{map[string]any{
			"role":    "user",
			"content": TextContent(text),
		}},
	}
	if prompt.Description != "" {
		result["description"] = prompt.Description
	}
	return result, nil
}

// runWithTimeout runs fn for as long as it may take. A database driver given the
// context gives up at the same moment as the time is over: what fn returns then
// is late, whoever is first.
func runWithTimeout(ctx context.Context, seconds int, fn func(context.Context) (any, error)) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()

	type outcome struct {
		v   any
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		o := outcome{err: errors.New("internal error")}
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[MCP-HTTP] handler panic: %v", logtext.Value(r))
			}
			if !time.Now().Before(deadline) {
				o = outcome{err: errTimedOut}
			}
			done <- o
		}()
		o.v, o.err = fn(ctx)
	}()

	select {
	case o := <-done:
		return o.v, o.err
	case <-ctx.Done():
		return nil, errTimedOut
	}
}

func (hs *HTTPServer) originAllowed(origin string) bool {
	if slices.Contains(hs.config.AllowedOrigins, origin) {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

func isDirectLocal(ctx *fasthttp.RequestCtx) bool {
	if !isLoopback(ctx.RemoteAddr().String()) {
		return false
	}
	for _, h := range forwardingHeaders {
		if len(ctx.Request.Header.Peek(h)) > 0 {
			return false
		}
	}
	return true
}

func hasMediaType(header []byte, want string) bool {
	mt, _, _ := strings.Cut(string(header), ";")
	return strings.EqualFold(strings.TrimSpace(mt), want)
}

func acceptsJSON(accept []byte) bool {
	if len(accept) == 0 {
		return true
	}
	for part := range strings.SplitSeq(string(accept), ",") {
		mt, _, _ := strings.Cut(part, ";")
		switch strings.ToLower(strings.TrimSpace(mt)) {
		case "application/json", "application/*", "*/*":
			return true
		}
	}
	return false
}

func httpError(ctx *fasthttp.RequestCtx, status int, msg string) {
	ctx.SetStatusCode(status)
	_ = core.WriteJSONError(ctx, msg)
}

func writeReply(ctx *fasthttp.RequestCtx, status int, reply rpcReply) {
	b, err := json.Marshal(reply)
	if err != nil {
		httpError(ctx, fasthttp.StatusInternalServerError, "internal error")
		return
	}
	ctx.SetStatusCode(status)
	ctx.SetContentType("application/json")
	ctx.SetBody(b)
}
