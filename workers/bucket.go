//go:build js && wasm

package workers

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/goichi-dev/goichi"
	"github.com/goichi-dev/goichi/core"
	"github.com/goichi-dev/goichi/internal/etag"
)

const (
	maxObjectRead = 32 << 20
	maxObjectKey  = 1024
	maxDelete     = 1000
	pdf           = "application/pdf"
)

// ErrNoObject is the error of Bucket.Get for a key without an object.
var ErrNoObject = errors.New("workers: no such object")

// Bucket is a bucket of Cloudflare R2, which stores files under keys. It may be a
// package variable. What it leaves out, such as lists and parts of an object, can be
// called on Env.
type Bucket struct {
	binding string
}

// NewBucket returns the bucket of an entry under r2_buckets in the wrangler
// configuration, by the name of its binding. A binding that is missing is an error of
// every call.
func NewBucket(binding string) *Bucket {
	if binding == "" {
		panic("workers: NewBucket needs a binding")
	}
	return &Bucket{binding: binding}
}

// Put stores data under key, in the place of what is there. contentType is what Send
// tells a browser later, so check one that a client sent against the types you take.
func (b *Bucket) Put(key string, data []byte, contentType string) error {
	if !possibleKey(key) {
		return errors.New("workers: Bucket.Put: a key is 1 to 1024 bytes of UTF-8")
	}
	if contentType == "" || strings.ContainsFunc(contentType, func(r rune) bool { return r < ' ' || r > '~' }) {
		return errors.New("workers: Bucket.Put needs a valid content type")
	}
	done, err := await(host.Call("put", b.binding, key, bytesOf(data), contentType))
	return b.failed("Put", done.IsUndefined(), err)
}

// Get reads an object into memory. Without one the error is ErrNoObject. One over 32 MiB is
// an error, as a Worker has 128 MB for all its requests: Send has no such limit.
func (b *Bucket) Get(key string) ([]byte, error) {
	if !possibleKey(key) {
		return nil, ErrNoObject
	}
	got, err := await(host.Call("read", b.binding, key, maxObjectRead))
	if err := b.failed("Get", got.IsUndefined(), err); err != nil {
		return nil, err
	}
	if got.IsNull() {
		return nil, ErrNoObject
	}
	return fromJS(got), nil
}

// Delete deletes objects. A key without one is no error. Over 1,000 keys go in several
// requests to R2, of which the first can succeed when a later one fails.
func (b *Bucket) Delete(keys ...string) error {
	some := make([]any, 0, min(len(keys), maxDelete))
	for i, key := range keys {
		if possibleKey(key) {
			some = append(some, key)
		}
		if len(some) == maxDelete || i == len(keys)-1 && len(some) > 0 {
			done, err := await(host.Call("remove", b.binding, some))
			if err := b.failed("Delete", done.IsUndefined(), err); err != nil {
				return err
			}
			some = some[:0]
		}
	}
	return nil
}

// Send answers with an object as it is stored, without reading it into memory, and
// with 304 when the client has it already. When there is none it returns an HTTPError
// with the status 404.
//
// The answer has the content type and the other headers the object was stored with.
// Anything but a PDF gets Content-Security-Policy: sandbox, so that HTML or SVG somebody
// uploaded cannot run scripts as a page of your site; an <img> is not affected. Set
// headers of your own after Send. Parts of an object (Range) are not sent.
func (b *Bucket) Send(c goichi.Context, key string) error {
	notFound := &core.HTTPError{Status: core.StatusNotFound, Message: "not found"}
	if !possibleKey(key) {
		return notFound
	}
	object, err := await(host.Call("object", b.binding, key, c.Method() == "HEAD"))
	if err := b.failed("Send", object.IsUndefined(), err); err != nil {
		return err
	}
	if object.IsNull() {
		return notFound
	}
	fill(c, object)
	res := &c.RequestCtx.Response
	if !strings.EqualFold(string(res.Header.ContentType()), pdf) {
		res.Header.Set("Content-Security-Policy", "sandbox")
	}
	if etag.Match(c.RequestCtx.Request.Header.Peek("If-None-Match"), res.Header.Peek("ETag")) {
		res.ResetBody()
		c.Status(core.StatusNotModified)
	}
	return nil
}

func (b *Bucket) failed(call string, noBinding bool, err error) error {
	switch {
	case err != nil:
		return fmt.Errorf("workers: Bucket.%s: %w", call, err)
	case noBinding:
		return missing("r2_buckets", b.binding)
	}
	return nil
}

// possibleKey reports whether R2 can have an object of this key. It refuses others with
// an error, which a client could cause. What is not UTF-8 would become another key.
func possibleKey(key string) bool {
	return key != "" && len(key) <= maxObjectKey && utf8.ValidString(key)
}
