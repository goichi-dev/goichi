//go:build goexperiment.jsonv2

package middleware

import (
	"bytes"
	"encoding/json/jsontext"
	"io"
)

// json masks before it cuts, and writes only what it has read as JSON, so that
// no secret is left where the text ends.
func (s secretNames) json(body []byte, limit int) keptText {
	out := make([]byte, 0, min(len(body), limit)+16)
	dec := jsontext.NewDecoder(bytes.NewBuffer(body), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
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
		if name, err := jsontext.AppendUnquote(nil, v); err == nil && !s.has(string(name)) {
			continue
		}
		if dec.SkipValue() != nil {
			return cutText(out, limit, true)
		}
		out = append(out, `:"`+secretMask+`"`...)
	}
	return cutText(out, limit, true)
}
