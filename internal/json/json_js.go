package json

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// maxDepth is how deep arrays and objects may nest. Reading one inside another
// takes stack, and in a browser engine that ends the program at a few thousand.
const maxDepth = 1000

var errDepth = errors.New("json: nested too deep")

type (
	RawMessage  = json.RawMessage
	Unmarshaler = json.Unmarshaler
	Encoder     = json.Encoder
	Decoder     = json.Decoder
	Delim       = json.Delim
)

// UnmarshalerContext is go-json's; encoding/json does not call it.
type UnmarshalerContext interface {
	UnmarshalJSON(context.Context, []byte) error
}

func Marshal(v any) ([]byte, error) { return json.Marshal(v) }

func Unmarshal(data []byte, v any) error {
	if tooDeep(data) {
		return errDepth
	}
	return json.Unmarshal(data, v)
}

func tooDeep(data []byte) bool {
	depth, quoted := 0, false
	for i := 0; i < len(data); i++ {
		switch c := data[i]; {
		case quoted && c == '\\':
			i++
		case c == '"':
			quoted = !quoted
		case quoted:
		case c == '[' || c == '{':
			if depth++; depth > maxDepth {
				return true
			}
		case c == ']' || c == '}':
			depth--
		}
	}
	return false
}

// DeepToken reports whether a JWT nests deeper than its reader can follow. The library that
// reads one calls encoding/json itself, before it checks the signature.
func DeepToken(raw string) bool {
	for range 2 {
		part, rest, _ := strings.Cut(raw, ".")
		b, _ := base64.RawURLEncoding.DecodeString(strings.TrimRight(part, "="))
		if tooDeep(b) {
			return true
		}
		raw = rest
	}
	return false
}

func Valid(data []byte) bool { return json.Valid(data) }

func NewEncoder(w io.Writer) *Encoder { return json.NewEncoder(w) }

func NewDecoder(r io.Reader) *Decoder { return json.NewDecoder(r) }
