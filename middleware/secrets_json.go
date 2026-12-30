//go:build goexperiment.jsonv2

package middleware

import (
	"bytes"
	"encoding/json/jsontext"
	"io"
	"slices"
	"sync"
)

const maxPooledMasker = 16 << 10

var (
	maskerOptions = jsontext.AllowDuplicateNames(true)
	maskerUTF8    = jsontext.AllowInvalidUTF8(true)
	maskers       = sync.Pool{New: func() any { return new(masker) }}
)

// masker is what json uses again for the next body.
type masker struct {
	in   bytes.Buffer
	dec  jsontext.Decoder
	out  []byte
	name []byte
}

// free lets go of the body, which belongs to the request, before m is used again.
func (m *masker) free() {
	m.in = bytes.Buffer{}
	m.dec.Reset(&m.in)
	if cap(m.out) <= maxPooledMasker && cap(m.name) <= maxPooledMasker {
		maskers.Put(m)
	}
}

// json masks before it cuts, and writes only what it has read as JSON, so that
// no secret is left where the text ends.
func (s secretNames) json(body []byte, limit int) keptText {
	m := maskers.Get().(*masker)
	defer m.free()
	m.in = *bytes.NewBuffer(body)
	m.dec.Reset(&m.in, maskerOptions, maskerUTF8)
	return s.mask(m, limit)
}

func (s secretNames) mask(m *masker, limit int) keptText {
	dec, out := &m.dec, slices.Grow(m.out[:0], min(m.in.Len(), limit)+16)
	defer func() { m.out = out }()
	for len(out) <= limit {
		kind := dec.PeekKind()
		if kind == 0 {
			_, err := dec.ReadToken()
			return cutText(out, limit, err != io.EOF)
		}
		in, n := dec.StackIndex(dec.StackDepth())
		isName := in == '{' && n%2 == 0
		if kind != '}' && kind != ']' {
			switch {
			case in == '{' && !isName:
				out = append(out, ':')
			case n > 0 && in != 0:
				out = append(out, ',')
			case n > 0:
				out = append(out, '\n')
			}
		}
		switch kind {
		case '{', '}', '[', ']':
			if _, err := dec.ReadToken(); err != nil {
				return cutText(out, limit, true)
			}
			out = append(out, byte(kind))
			continue
		}
		v, err := dec.ReadValue()
		if err != nil {
			return cutText(out, limit, true)
		}
		out = append(out, v[:min(len(v), limit+1-len(out))]...)
		if !isName {
			continue
		}
		if m.name, err = jsontext.AppendUnquote(m.name[:0], v); err == nil && !s.has(m.name) {
			continue
		}
		if dec.SkipValue() != nil {
			return cutText(out, limit, true)
		}
		out = append(out, `:"`+secretMask+`"`...)
	}
	return cutText(out, limit, true)
}
