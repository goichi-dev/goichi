package goichi

import (
	"github.com/goichi-dev/goichi/core"
)

// Context is what a handler gets for one request: func(c goichi.Context) error.
// It is a pointer, so a copy of it is the same context. core.Context is the
// struct it points to: a test that builds a context itself writes
// &core.Context{RequestCtx: ctx}.
type Context = *core.Context

// Map is shorthand for a JSON object built by hand.
type Map = core.Map
