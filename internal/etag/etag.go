// Package etag compares the entity tag of an answer with those a client holds.
package etag

import "bytes"

// Match reports whether header, the If-None-Match of a request, holds tag. Weak and
// strong tags are the same here, as RFC 9110 asks for it.
func Match(header, tag []byte) bool {
	if len(header) == 0 {
		return false
	}
	tag = bytes.TrimPrefix(tag, []byte("W/"))
	for part := range bytes.SplitSeq(header, []byte(",")) {
		part = bytes.TrimSpace(part)
		if bytes.Equal(part, []byte("*")) || bytes.Equal(bytes.TrimPrefix(part, []byte("W/")), tag) {
			return true
		}
	}
	return false
}
