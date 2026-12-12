// Package detached marks a request whose handler runs on a copy of it, as under
// the Timeout middleware: taking over the connection there has no effect.
package detached

import "context"

type key struct{}

// With marks ctx.
func With(ctx context.Context) context.Context {
	return context.WithValue(ctx, key{}, true)
}

// Is reports whether ctx is marked.
func Is(ctx context.Context) bool {
	return ctx.Value(key{}) != nil
}
