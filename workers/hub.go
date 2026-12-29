//go:build js && wasm

package workers

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/goichi-dev/goichi"
	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/json"
	"github.com/goichi-dev/goichi/internal/origin"
	"github.com/valyala/fasthttp"
)

const (
	maxTags = 10
	maxTag  = 256
)

// Hub is a room of WebSockets: browsers connect to it, and every program of the Worker sends
// to all of them. It is a Durable Object that sleeps while nothing is sent, connections
// included, and lives in the class GoichiHub of worker.mjs:
//
//	[[durable_objects.bindings]]
//	name = "HUB"
//	class_name = "GoichiHub"
//
//	[[migrations]]
//	tag = "v1"
//	new_sqlite_classes = ["GoichiHub"]
//
// What a browser sends is dropped, but for the text "ping", which is answered "pong" without
// waking the room: use requests for the other way.
type Hub struct {
	binding, room string
}

// Connection says how Hub.Connect takes a connection. One without tags is reached by
// Hub.SendAll only.
type Connection struct {
	// Tags are what Hub.Send and Hub.Disconnect find the connection by, such as a role and the
	// ID of a user: up to 10 of 256 characters. Take them from what you know about the
	// user and not from the request.
	Tags []string
	// Until is when it ends, such as the expiry of a token. Nothing is sent on it from then on,
	// and it is closed with the code 4001 when something would be. Zero is never.
	Until time.Time
	// Protocol is the subprotocol the answer names when the browser offers it.
	Protocol string
	// AllowedOrigins lists the sites whose pages may connect, such as
	// "https://app.example.com"; "*" allows every one. When empty only pages of the host the
	// request is for may. Clients that send no Origin, as those outside a browser, are not
	// affected.
	AllowedOrigins []string
}

// NewHub returns the room of a name. binding is the name of the Durable Object in the wrangler
// configuration; one that is missing is an error of every call. Rooms do not know each other, and
// each is one place that all of its messages go through. It may be a package variable.
func NewHub(binding, room string) *Hub {
	if binding == "" {
		panic("workers: NewHub needs a binding")
	}
	return &Hub{binding: binding, room: room}
}

// Connect answers a WebSocket handshake and puts the connection in the room. Check who asks
// before. A request that is none gets an HTTPError with the status 426, one from a page of
// another site 403.
func (h *Hub) Connect(c goichi.Context, connection Connection) error {
	if c.Method() != "GET" || !host.Call("upgrades").Bool() {
		return &core.HTTPError{Status: core.StatusUpgradeRequired, Message: "websocket upgrade required"}
	}
	if !origin.Allowed(c.RequestCtx, connection.AllowedOrigins) {
		return &core.HTTPError{Status: core.StatusForbidden, Message: "origin not allowed"}
	}
	if !valid(h.room, connection.Tags) {
		return errNotUTF8("Connect")
	}
	if len(connection.Tags) > maxTags {
		return errors.New("workers: Hub.Connect: a connection has up to 10 tags")
	}
	for _, tag := range connection.Tags {
		if n := len(utf16.Encode([]rune(tag))); n == 0 || n > maxTag {
			return errors.New("workers: Hub.Connect: a tag has 1 to 256 characters")
		}
	}
	var until any
	if !connection.Until.IsZero() {
		until = float64(connection.Until.UnixMilli())
	}
	done, err := await(host.Call("connect", h.binding, h.room, list(connection.Tags), until))
	if err != nil {
		return fmt.Errorf("workers: Hub.Connect: %w", err)
	}
	if done.IsUndefined() {
		return missing("durable_objects", h.binding)
	}
	if offers(c, connection.Protocol) {
		c.SetHeader("Sec-WebSocket-Protocol", connection.Protocol)
	}
	c.RequestCtx.ResetBody()
	c.RequestCtx.SetStatusCode(fasthttp.StatusSwitchingProtocols)
	return nil
}

// Send sends message as JSON to the connections that have one of the tags, once to each, and
// returns how many there were.
func (h *Hub) Send(tags []string, message any) (int, error) {
	return h.send("Send", false, tags, message)
}

// SendAll sends message as JSON to every connection of the room and returns how many there
// were.
func (h *Hub) SendAll(message any) (int, error) {
	return h.send("SendAll", true, nil, message)
}

// Disconnect closes the connections that have one of the tags with the code 4001, such as those
// of a user who was locked out, and returns how many there were.
func (h *Hub) Disconnect(tags ...string) (int, error) {
	return h.order("Disconnect", false, tags, nil)
}

func (h *Hub) send(call string, all bool, tags []string, message any) (int, error) {
	text, err := json.Marshal(message)
	if err != nil {
		return 0, fmt.Errorf("workers: Hub.%s: %w", call, err)
	}
	return h.order(call, all, tags, string(text))
}

func (h *Hub) order(call string, all bool, tags []string, text any) (int, error) {
	if !valid(h.room, tags) {
		return 0, errNotUTF8(call)
	}
	var some any // null is everybody, an empty list nobody
	if !all {
		some = list(tags)
	}
	count, err := await(host.Call("order", h.binding, h.room, some, text))
	if err != nil {
		return 0, fmt.Errorf("workers: Hub.%s: %w", call, err)
	}
	if count.IsUndefined() {
		return 0, missing("durable_objects", h.binding)
	}
	return count.Int(), nil
}

// valid keeps two names apart that JavaScript would read as one: it puts the same character in
// the place of every byte that is not UTF-8.
func valid(room string, tags []string) bool {
	return utf8.ValidString(room) && !slices.ContainsFunc(tags, func(tag string) bool { return !utf8.ValidString(tag) })
}

func errNotUTF8(call string) error {
	return fmt.Errorf("workers: Hub.%s: the name of a room and a tag have to be UTF-8", call)
}

func list(tags []string) []any {
	all := make([]any, len(tags))
	for i, tag := range tags {
		all[i] = tag
	}
	return all
}

func offers(c goichi.Context, protocol string) bool {
	if protocol == "" {
		return false
	}
	for _, line := range c.RequestCtx.Request.Header.PeekAll("Sec-WebSocket-Protocol") {
		for name := range strings.SplitSeq(string(line), ",") {
			if strings.TrimSpace(name) == protocol {
				return true
			}
		}
	}
	return false
}
