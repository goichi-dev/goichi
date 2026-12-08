package goichi

import (
	"github.com/goichi-dev/goichi/core"
)

// SSEEvent is one server-sent event for SSEStream.Send; see core.SSEEvent.
type SSEEvent = core.SSEEvent

// SSEStream writes server-sent events to one client; see Context.SSE.
type SSEStream = core.SSEStream
