package middleware

import (
	"bytes"
	"hash/crc32"
	"strconv"

	"github.com/goichi-dev/goichi/core"
)

var etagTable = crc32.MakeTable(crc32.Castagnoli)

// ETag adds a weak ETag, the body's length and CRC-32C, to successful GET and HEAD
// responses that have none, and answers 304 Not Modified with an empty body
// when the request's If-None-Match already holds it. The tag is weak because
// Compress may change the bytes on the wire without changing the content.
// Streamed bodies are left alone, and so is an answer to HEAD written without the
// body, whose tag would not be the one GET gets.
func ETag() core.Middleware {
	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			if err := next(c); err != nil {
				return err
			}
			switch string(c.RequestCtx.Method()) {
			case "GET", "HEAD":
			default:
				return nil
			}
			res := &c.RequestCtx.Response
			if res.StatusCode() != core.StatusOK || res.IsBodyStream() {
				return nil
			}
			tag := res.Header.PeekCanonical(keyETag)
			if len(tag) == 0 {
				body := res.Body()
				if len(body) == 0 && c.RequestCtx.IsHead() {
					return nil
				}
				var arr [32]byte
				buf := append(arr[:0], `W/"`...)
				buf = strconv.AppendInt(buf, int64(len(body)), 36)
				buf = append(buf, '-')
				buf = strconv.AppendUint(buf, uint64(crc32.Checksum(body, etagTable)), 36)
				buf = append(buf, '"')
				res.Header.SetBytesV("ETag", buf)
				tag = buf
			}
			if etagMatch(c.RequestCtx.Request.Header.PeekCanonical(keyIfNoneMatch), tag) {
				res.SetStatusCode(core.StatusNotModified)
				res.ResetBody()
			}
			return nil
		}
	}
}

func etagMatch(header, tag []byte) bool {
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
