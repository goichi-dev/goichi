package json

import (
	"context"
	"encoding/json"
	"io"
)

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

func Unmarshal(data []byte, v any) error { return json.Unmarshal(data, v) }

func NewEncoder(w io.Writer) *Encoder { return json.NewEncoder(w) }

func NewDecoder(r io.Reader) *Decoder { return json.NewDecoder(r) }
