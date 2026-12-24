package goichi

import (
	"fmt"
	"strings"

	"github.com/goichi-dev/goichi/core"
)

type nodeType uint8

const (
	static nodeType = iota
	param
	catchAll
)

// matchOrder is the priority in which children are tried: an exact literal
// beats a parameter, and a parameter beats a catch-all.
var matchOrder = [...]nodeType{static, param, catchAll}

// node is a radix-tree node. A tree holds the routes of exactly one HTTP method.
type node struct {
	path     string
	nType    nodeType
	children []*node
	handler  Handler
	keys     []string
}

// insert adds handler at path. keys names the route's parameters in order.
// When ci is true, literal segments are matched case-insensitively, so
// "/Users" and "/users" collapse into one node.
func (n *node) insert(path string, handler Handler, keys []string, ci bool) {
	if path == "" {
		n.handler, n.keys = handler, keys
		return
	}

	if path[0] == ':' {
		rest := ""
		if end := strings.IndexByte(path[1:], '/'); end != -1 {
			rest = path[end+1:]
		}

		for _, c := range n.children {
			if c.nType == param {
				c.insert(rest, handler, keys, ci)
				return
			}
		}

		child := &node{nType: param}
		n.children = append(n.children, child)
		child.insert(rest, handler, keys, ci)
		return
	}

	if path[0] == '*' {
		for _, c := range n.children {
			if c.nType == catchAll {
				// Last registration wins rather than being silently dropped.
				c.handler, c.keys = handler, keys
				return
			}
		}
		n.children = append(n.children, &node{
			nType:   catchAll,
			handler: handler,
			keys:    keys,
		})
		return
	}

	// Only the leading literal run belongs to a static node. A ':' or '*' that
	// appears mid-path (e.g. "/hello/:name") starts a param/catchAll child and
	// must not be absorbed into the static path.
	staticPart, rest := path, ""
	if i := strings.IndexAny(path, ":*"); i > 0 {
		staticPart, rest = path[:i], path[i:]
	}

	for _, c := range n.children {
		if c.nType != static {
			continue
		}
		lcp := commonPrefix(c.path, staticPart, ci)
		if lcp == 0 {
			continue
		}

		if lcp == len(c.path) {
			c.insert(staticPart[lcp:]+rest, handler, keys, ci)
			return
		}

		split := &node{
			path:     c.path[lcp:],
			nType:    static,
			children: c.children,
			handler:  c.handler,
			keys:     c.keys,
		}
		c.path = c.path[:lcp]
		c.children = []*node{split}
		c.handler, c.keys = nil, nil
		c.insert(staticPart[lcp:]+rest, handler, keys, ci)
		return
	}

	child := &node{path: staticPart, nType: static}
	n.children = append(n.children, child)
	if rest == "" {
		child.handler, child.keys = handler, keys
		return
	}
	child.insert(rest, handler, keys, ci)
}

// capture is one parameter value bound during a walk.
type capture = core.Param

// search walks the tree for path and returns the handler along with the
// parameters it bound, appended to buf. Parameter values keep their original
// casing even when ci is true. The returned slice is nil for routes that take
// no parameters.
func (n *node) search(path string, ci, loose bool, buf []capture) (Handler, []capture) {
	handler, caps := n.match(path, buf[:0], ci, loose)
	if handler == nil || len(caps) == 0 {
		return handler, nil
	}
	return handler, caps
}

// match is the recursive half of search. Bound parameters are appended to caps
// and a failed branch is undone by truncating back to the length recorded
// before it was tried, so no per-branch copy is needed. With loose, a path
// that ends where a catch-all's slash would start, such as "files" for
// "files/*rest", reaches the catch-all with an empty value.
func (n *node) match(path string, caps []capture, ci, loose bool) (Handler, []capture) {
	switch n.nType {
	case static:
		if !hasPrefix(path, n.path, ci) {
			if loose && len(n.path) == len(path)+1 && n.path[len(path)] == '/' && hasPrefix(n.path, path, ci) {
				return n.emptyCatchAll(caps)
			}
			return nil, caps
		}
		path = path[len(n.path):]

	case param:
		end := strings.IndexByte(path, '/')
		var value string
		if end == -1 {
			value = path
			path = ""
		} else {
			value = path[:end]
			path = path[end:]
		}
		if value == "" {
			return nil, caps
		}
		caps = append(caps, capture{Value: value})

	case catchAll:
		return n.handler, n.name(append(caps, capture{Value: path}))
	}

	if path == "" {
		if n.handler != nil {
			return n.handler, n.name(caps)
		}
		// A bare catch-all child still matches an empty remainder.
		if h, c := n.emptyCatchAll(caps); h != nil || !loose {
			return h, c
		}
		for _, child := range n.children {
			if child.nType == static && child.path == "/" {
				if h, c := child.emptyCatchAll(caps); h != nil {
					return h, c
				}
			}
		}
		return nil, caps
	}

	mark := len(caps)
	for _, want := range matchOrder {
		for _, child := range n.children {
			if child.nType != want {
				continue
			}
			if h, c := child.match(path, caps[:mark], ci, loose); h != nil {
				return h, c
			}
		}
	}

	return nil, caps
}

// emptyCatchAll matches the catch-all child of n, if any, with an empty value.
func (n *node) emptyCatchAll(caps []capture) (Handler, []capture) {
	for _, child := range n.children {
		if child.nType == catchAll && child.handler != nil {
			return child.handler, child.name(append(caps, capture{}))
		}
	}
	return nil, caps
}

func (n *node) name(caps []capture) []capture {
	for i := range min(len(caps), len(n.keys)) {
		caps[i].Key = n.keys[i]
	}
	return caps
}

func routeKeys(path string) ([]string, error) {
	var keys []string
	for i := 0; i < len(path); i++ {
		switch path[i] {
		case ':':
			end := strings.IndexByte(path[i:], '/')
			if end == -1 {
				end = len(path) - i
			}
			name := path[i+1 : i+end]
			if err := checkParamName(path, name); err != nil {
				return nil, err
			}
			keys = append(keys, name)
			i += end - 1
		case '*':
			if strings.IndexByte(path[i:], '/') != -1 {
				return nil, fmt.Errorf("goichi: the catch-all in route %q must be its last segment", path)
			}
			if path[i+1:] == "" {
				return append(keys, "*"), nil
			}
			return append(keys, path[i+1:]), nil
		}
	}
	return keys, nil
}

// checkParamName refuses the route syntax of other routers in a parameter:
// taken as part of the name, it would leave Param("id") empty for ":id?" and
// the check in ":id<int>" undone.
func checkParamName(path, name string) error {
	i := strings.IndexAny(name, "?+*:<>(){}")
	if i < 0 {
		return nil
	}
	var hint string
	switch name[i] {
	case '?':
		hint = "there are no optional parameters: register one route with the parameter and one without"
	case ':':
		hint = "a parameter takes its whole segment: use one, and split its value in the handler"
	case '+', '*':
		hint = "a parameter takes one segment: for the rest of the path, end the route with a catch-all such as \"*rest\""
	default:
		hint = "a parameter has no type or pattern: use the name alone, and check the value in the handler"
	}
	return fmt.Errorf("goichi: the parameter %q in route %q has a %q in its name; %s", ":"+name, path, name[i], hint)
}

// hasPrefix reports whether s starts with prefix, folding ASCII case when ci.
func hasPrefix(s, prefix string, ci bool) bool {
	if len(s) < len(prefix) {
		return false
	}
	if !ci {
		return s[:len(prefix)] == prefix
	}
	for i := 0; i < len(prefix); i++ {
		if lowerASCII(s[i]) != lowerASCII(prefix[i]) {
			return false
		}
	}
	return true
}

func lowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

// commonPrefix returns the length of the shared leading run of a and b.
func commonPrefix(a, b string, ci bool) int {
	n := min(len(a), len(b))
	for i := 0; i < n; i++ {
		x, y := a[i], b[i]
		if ci {
			x, y = lowerASCII(x), lowerASCII(y)
		}
		if x != y {
			return i
		}
	}
	return n
}
