package goichi

import (
	"github.com/goichi-dev/goichi/core"
)

type Handler = core.Handler
type Middleware = core.Middleware

// JSONCodec replaces the JSON functions used by Context.JSON and Context.Bind.
type JSONCodec = core.JSONCodec
