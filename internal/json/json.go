//go:build !js

// Package json is the JSON library of goichi: go-json, and encoding/json in a
// WebAssembly build, where go-json is a quarter of the size of a small app.
package json

import (
	"io"

	"github.com/goccy/go-json"
)

type (
	RawMessage         = json.RawMessage
	Unmarshaler        = json.Unmarshaler
	UnmarshalerContext = json.UnmarshalerContext
	Encoder            = json.Encoder
	Decoder            = json.Decoder
	Delim              = json.Delim
)

func Marshal(v any) ([]byte, error) { return json.Marshal(v) }

func Unmarshal(data []byte, v any) error { return json.Unmarshal(data, v) }

func NewEncoder(w io.Writer) *Encoder { return json.NewEncoder(w) }

func NewDecoder(r io.Reader) *Decoder { return json.NewDecoder(r) }
