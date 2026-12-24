// Package private lets a middleware say late that an answer is for one client:
// Context.Private asks the func() bool stored under Key.
package private

// Key is the name of the value in a Context.
const Key = "goichi.private"
