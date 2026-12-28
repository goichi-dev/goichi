package middleware

import (
	"bytes"
	"strconv"

	"github.com/goichi-dev/goichi/core"
	"github.com/valyala/fasthttp"
)

var (
	compressSkipTypes = [][]byte{
		[]byte("image/"), []byte("video/"), []byte("audio/"), []byte("font/woff"),
		[]byte("application/zip"), []byte("application/gzip"), []byte("application/x-gzip"),
		[]byte("application/zstd"), []byte("application/x-7z-compressed"), []byte("application/x-rar-compressed"),
	}
	imageSVG       = []byte("image/svg+xml")
	acceptEncoding = []byte("Accept-Encoding")
)

// CompressConfig configures Compress.
type CompressConfig struct {
	// MinSize is the smallest body to compress, in bytes. Defaults to 1024: a
	// smaller one gains little and may even grow.
	MinSize int
	// Level is from 1, the fastest, to 9, the smallest. Defaults to 6.
	Level int
}

// Compress gzips (or deflates) response bodies of 1 KiB and more when the
// client accepts it. It leaves alone streamed bodies, bodies that already have
// a Content-Encoding, parts of a file (206), and types that are compressed already, such as images
// other than SVG, video, audio and archives. A coding the client lists with
// q=0 is never used. CompressConfig sets the smallest body and the level; Compress
// panics when the level is not between 1 and 9.
func Compress(cfg ...CompressConfig) core.Middleware {
	var conf CompressConfig
	if len(cfg) > 0 {
		conf = cfg[0]
	}
	if conf.MinSize <= 0 {
		conf.MinSize = 1024
	}
	if conf.Level == 0 {
		conf.Level = fasthttp.CompressDefaultCompression
	}
	if conf.Level < 1 || conf.Level > 9 {
		panic("middleware: Compress Level must be between 1 and 9")
	}
	return func(next core.Handler) core.Handler {
		return func(c *core.Context) error {
			if err := next(c); err != nil {
				return err
			}
			res := &c.RequestCtx.Response
			if res.IsBodyStream() || len(res.Body()) < conf.MinSize || res.StatusCode() == fasthttp.StatusPartialContent ||
				len(res.Header.PeekCanonical(keyContentEncoding)) > 0 ||
				precompressed(res.Header.ContentType()) {
				return nil
			}

			ae := c.RequestCtx.Request.Header.PeekCanonical(keyAcceptEncoding)
			var coding string
			switch {
			case acceptsCoding(ae, "gzip"):
				coding = "gzip"
				res.SetBody(fasthttp.AppendGzipBytesLevel(nil, res.Body(), conf.Level))
			case acceptsCoding(ae, "deflate"):
				coding = "deflate"
				res.SetBody(fasthttp.AppendDeflateBytesLevel(nil, res.Body(), conf.Level))
			default:
				addVary(&res.Header)
				return nil
			}
			res.Header.Set("Content-Encoding", coding)
			if tag := res.Header.PeekCanonical(keyETag); len(tag) > 0 && tag[0] == '"' {
				res.Header.Set("ETag", "W/"+string(tag))
			}
			addVary(&res.Header)
			return nil
		}
	}
}

func precompressed(ct []byte) bool {
	if len(ct) == 0 {
		return false
	}
	if hasPrefixFold(ct, imageSVG) {
		return false
	}
	for _, p := range compressSkipTypes {
		if hasPrefixFold(ct, p) {
			return true
		}
	}
	return false
}

func hasPrefixFold(s, prefix []byte) bool {
	return len(s) >= len(prefix) && bytes.EqualFold(s[:len(prefix)], prefix)
}

func addVary(h *fasthttp.ResponseHeader) {
	for _, v := range h.PeekAll("Vary") {
		for f := range bytes.SplitSeq(v, []byte(",")) {
			f = bytes.TrimSpace(f)
			if bytes.EqualFold(f, acceptEncoding) || bytes.Equal(f, []byte("*")) {
				return
			}
		}
	}
	h.Add("Vary", "Accept-Encoding")
}

func acceptsCoding(header []byte, coding string) bool {
	for part := range bytes.SplitSeq(header, []byte(",")) {
		name, params, _ := bytes.Cut(part, []byte(";"))
		name = bytes.TrimSpace(name)
		if !bytes.EqualFold(name, []byte(coding)) && !bytes.Equal(name, []byte("*")) {
			continue
		}
		q := 1.0
		for p := range bytes.SplitSeq(params, []byte(";")) {
			k, v, ok := bytes.Cut(bytes.TrimSpace(p), []byte("="))
			if ok && bytes.EqualFold(bytes.TrimSpace(k), []byte("q")) {
				if f, err := strconv.ParseFloat(string(bytes.TrimSpace(v)), 64); err == nil {
					q = f
				}
			}
		}
		if bytes.Equal(name, []byte("*")) {
			if q > 0 && !explicitlyListed(header, coding) {
				return true
			}
			continue
		}
		return q > 0
	}
	return false
}

func explicitlyListed(header []byte, coding string) bool {
	for part := range bytes.SplitSeq(header, []byte(",")) {
		name, _, _ := bytes.Cut(part, []byte(";"))
		if bytes.EqualFold(bytes.TrimSpace(name), []byte(coding)) {
			return true
		}
	}
	return false
}
