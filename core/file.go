package core

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/valyala/fasthttp"
)

const (
	headerRange       = "Range"
	headerIfRange     = "If-Range"
	headerAcceptRange = "Accept-Ranges"
	headerContentDisp = "Content-Disposition"
	headerContentRng  = "Content-Range"
	octetStream       = "application/octet-stream"
	upperHex          = "0123456789ABCDEF"
)

// SendFile responds with the file name inside the directory root. name is a
// slash-separated path relative to root, such as a "*filepath" route
// parameter; a leading slash is ignored.
//
// The file is opened through os.Root, so name cannot reach outside root: ".."
// elements, absolute paths and symbolic links that lead out of root are
// refused, as are names the operating system treats specially (such as "CON"
// on Windows). A name that is refused, missing, a directory or not a regular
// file gets the same 404 response, so a client cannot tell them apart. An error
// opening root itself is returned.
//
// The Content-Type comes from the file's extension. Serve files that users
// uploaded with Download instead: served inline, an uploaded HTML or SVG file
// runs as a page of your site. SendFile answers conditional (If-Modified-Since)
// and single-range requests.
func (c *Context) SendFile(root, name string) error {
	return c.sendRoot(root, name, "")
}

// Download responds with the file name inside the directory root, as SendFile
// does, and tells the browser to save it rather than display it, under
// filename. filename may hold any characters, including Thai: it is sent in
// both an ASCII form and an RFC 5987 UTF-8 form. An empty filename uses the base
// name of name.
func (c *Context) Download(root, name, filename string) error {
	if filename == "" {
		filename = path.Base("/" + name)
	}
	return c.sendRoot(root, name, attachment(filename))
}

// SendFS responds with the file name from fsys, such as an embed.FS, as
// SendFile does. fsys decides what name can reach: an os.DirFS follows
// symbolic links out of its directory, so prefer SendFile for directories on
// disk.
func (c *Context) SendFS(fsys fs.FS, name string) error {
	return c.sendFS(fsys, name, "")
}

// DownloadFS responds with the file name from fsys as Download does.
func (c *Context) DownloadFS(fsys fs.FS, name, filename string) error {
	if filename == "" {
		filename = path.Base("/" + name)
	}
	return c.sendFS(fsys, name, attachment(filename))
}

func (c *Context) sendRoot(root, name, disposition string) error {
	name = strings.TrimLeft(name, "/")
	if !fs.ValidPath(name) || name == "." {
		return c.fileNotFound()
	}
	if _, err := filepath.Localize(name); err != nil {
		return c.fileNotFound()
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("goichi: opening file root: %w", err)
	}
	defer r.Close()
	return c.sendFS(r.FS(), name, disposition)
}

func (c *Context) sendFS(fsys fs.FS, name, disposition string) error {
	name = strings.TrimLeft(name, "/")
	if !fs.ValidPath(name) || name == "." {
		return c.fileNotFound()
	}
	f, err := fsys.Open(name)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("[WARN] %s %s: %v", c.RequestCtx.Method(), c.RequestCtx.Path(), err)
		}
		return c.fileNotFound()
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()
		if err != nil {
			return err
		}
		return c.fileNotFound()
	}

	ctx := c.RequestCtx
	h := &ctx.Response.Header
	modified := info.ModTime().UTC().Truncate(time.Second)
	if !modified.IsZero() && modified.Unix() > 0 {
		h.SetLastModified(modified)
		if len(ctx.Request.Header.Peek(headerRange)) == 0 && !ctx.IfModifiedSince(modified) {
			f.Close()
			ctx.NotModified()
			return nil
		}
	}
	ctype := mime.TypeByExtension(path.Ext(name))
	if ctype == "" {
		ctype = octetStream
	}
	h.SetContentType(ctype)
	if disposition != "" {
		h.Set(headerContentDisp, disposition)
	}

	size := info.Size()
	ra, seekable := f.(io.ReaderAt)
	if !seekable {
		ctx.SetBodyStream(f, int(size))
		return nil
	}
	h.Set(headerAcceptRange, "bytes")

	rng := string(ctx.Request.Header.Peek(headerRange))
	if rng == "" || !ifRangeMatches(string(ctx.Request.Header.Peek(headerIfRange)), modified) {
		ctx.SetBodyStream(f, int(size))
		return nil
	}
	start, end, ok := parseRange(rng, size)
	switch {
	case !ok:
		ctx.SetBodyStream(f, int(size))
	case start < 0:
		f.Close()
		h.Set(headerContentRng, "bytes */"+strconv.FormatInt(size, 10))
		ctx.SetStatusCode(StatusRequestedRangeNotSatisfiable)
	default:
		h.Set(headerContentRng, "bytes "+strconv.FormatInt(start, 10)+"-"+strconv.FormatInt(end, 10)+"/"+strconv.FormatInt(size, 10))
		ctx.SetStatusCode(StatusPartialContent)
		ctx.SetBodyStream(sectionCloser{io.NewSectionReader(ra, start, end-start+1), f}, int(end-start+1))
	}
	return nil
}

func (c *Context) fileNotFound() error {
	c.RequestCtx.Response.Header.Del(headerContentDisp)
	return c.NotFound("not found")
}

type sectionCloser struct {
	*io.SectionReader
	io.Closer
}

// ifRangeMatches reports whether a Range request may be honoured: there is no
// If-Range, or it names the file's current Last-Modified date. An entity tag
// never matches, as SendFile sends none.
func ifRangeMatches(ifRange string, modified time.Time) bool {
	if ifRange == "" {
		return true
	}
	t, err := fasthttp.ParseHTTPDate([]byte(ifRange))
	return err == nil && !modified.IsZero() && t.Equal(modified)
}

// parseRange reads a single "bytes=" range against a file of size bytes. ok is
// false when the header should be ignored: it is malformed, is not in bytes, or
// asks for several ranges. start is -1 when the range cannot be satisfied.
func parseRange(v string, size int64) (start, end int64, ok bool) {
	spec, found := strings.CutPrefix(v, "bytes=")
	if !found || strings.Contains(spec, ",") {
		return 0, 0, false
	}
	first, last, found := strings.Cut(strings.TrimSpace(spec), "-")
	if !found {
		return 0, 0, false
	}
	if first == "" {
		n, err := strconv.ParseInt(last, 10, 64)
		if err != nil || n < 0 {
			return 0, 0, false
		}
		if n == 0 || size == 0 {
			return -1, 0, true
		}
		if n > size {
			n = size
		}
		return size - n, size - 1, true
	}
	s, err := strconv.ParseInt(first, 10, 64)
	if err != nil || s < 0 {
		return 0, 0, false
	}
	e := size - 1
	if last != "" {
		e, err = strconv.ParseInt(last, 10, 64)
		if err != nil || e < s {
			return 0, 0, false
		}
		if e >= size {
			e = size - 1
		}
	}
	if s >= size {
		return -1, 0, true
	}
	return s, e, true
}

// attachment builds a Content-Disposition value that makes the browser save
// the response as filename. Only the last element of a path in filename is
// kept, control characters are dropped, the quoted form keeps only printable
// ASCII, and the filename* form carries the full name percent-encoded as UTF-8.
func attachment(filename string) string {
	if i := strings.LastIndexAny(filename, `/\`); i >= 0 {
		filename = filename[i+1:]
	}
	filename = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, filename)
	if filename == "" || filename == "." || filename == ".." {
		filename = "download"
	}
	var ascii, encoded strings.Builder
	for i := 0; i < len(filename); i++ {
		b := filename[i]
		if b >= 0x20 && b < 0x7f && b != '"' && b != '\\' && b != '%' {
			ascii.WriteByte(b)
		} else if b < 0x80 || b >= 0xc0 {
			ascii.WriteByte('_')
		}
		if isAttrChar(b) {
			encoded.WriteByte(b)
		} else {
			encoded.WriteByte('%')
			encoded.WriteByte(upperHex[b>>4])
			encoded.WriteByte(upperHex[b&0x0f])
		}
	}
	return `attachment; filename="` + ascii.String() + `"; filename*=UTF-8''` + encoded.String()
}

// isAttrChar reports whether b is an RFC 8187 attr-char, which filename* may
// carry without percent-encoding.
func isAttrChar(b byte) bool {
	if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' {
		return true
	}
	switch b {
	case '!', '#', '$', '&', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}
