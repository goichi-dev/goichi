package core

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/goccy/go-json"
	"github.com/valyala/fasthttp"
	"mime/multipart"
	"reflect"
	"strconv"
	"sync"
	"unsafe"
)

var (
	fileHeaderType  = reflect.TypeFor[*multipart.FileHeader]()
	fileHeadersType = reflect.TypeFor[[]*multipart.FileHeader]()
	sourceFields    sync.Map
)

// BindError reports a request Bind could not read: a malformed body, or a
// value that does not fit its field. The router answers it with 400 and a
// message that names the field but not the parser's error.
type BindError struct {
	Field string
	Err   error
}

func (e *BindError) Error() string {
	if e.Field != "" {
		return "bind: field " + e.Field + ": " + e.Err.Error()
	}
	return "bind: " + e.Err.Error()
}

func (e *BindError) Unwrap() error { return e.Err }

type formValues struct {
	args *fasthttp.Args
	mf   *multipart.Form
}

func (f *formValues) first(key string) string {
	if f.mf != nil {
		if v := f.mf.Value[key]; len(v) > 0 {
			return v[0]
		}
		return ""
	}
	return string(f.args.Peek(key))
}

func (f *formValues) all(key string) []string {
	if f.mf != nil {
		return f.mf.Value[key]
	}
	return toStrings(f.args.PeekMulti(key))
}

func (f *formValues) files(key string) []*multipart.FileHeader {
	if f.mf == nil {
		return nil
	}
	return f.mf.File[key]
}

// Bind fills v from the request. The body is read according to its
// Content-Type: application/x-www-form-urlencoded and multipart/form-data fill
// the fields tagged form, and any other non-empty body is decoded as JSON. Then
// the fields tagged query, param or header are filled. Such a field without a
// json tag is never filled from the body, so a client cannot supply in the body
// a header or query parameter the request did not carry.
//
// A slice field takes every value of a repeated form field, query parameter or
// header, and a pointer field is allocated only when its value is present. A
// field of type *multipart.FileHeader or []*multipart.FileHeader tagged form
// receives the uploaded files of that name. If v implements SetDefaults() it is
// called next, and the result is validated against the struct's validate tags,
// or by the app's own validator when it has one.
//
// A body or value that cannot be read is a *BindError and a failed check a
// *ValidationError; returned from a handler they become 400 and 422.
func (c *Context) Bind(v any) error {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Ptr || rv.IsNil() {
		return fmt.Errorf("bind: v must be a non-nil pointer")
	}
	rv = rv.Elem()
	if rv.Kind() != reflect.Struct {
		return fmt.Errorf("bind: v must be a pointer to struct")
	}

	var form *formValues
	ct := c.RequestCtx.Request.Header.ContentType()
	switch {
	case hasMediaType(ct, "application/x-www-form-urlencoded"):
		args := fasthttp.AcquireArgs()
		defer fasthttp.ReleaseArgs(args)
		args.ParseBytes(c.RequestCtx.PostBody())
		form = &formValues{args: args}
	case hasMediaType(ct, "multipart/form-data"):
		mf, err := c.RequestCtx.MultipartForm()
		if err != nil {
			return &BindError{Err: fmt.Errorf("invalid multipart form: %w", err)}
		}
		form = &formValues{mf: mf}
	default:
		body := c.RequestCtx.PostBody()
		if len(body) == 0 {
			break
		}
		unmarshal := json.Unmarshal
		if c.Codec != nil && c.Codec.Unmarshal != nil {
			unmarshal = c.Codec.Unmarshal
		}
		fields := sourceFieldsOf(rv.Type())
		keep := keepSourceFields(rv, fields)
		if err := unmarshal(body, v); err != nil {
			return &BindError{Err: fmt.Errorf("invalid JSON: %w", err)}
		}
		restoreSourceFields(rv, fields, keep)
	}

	if err := c.bindRecursive(rv, form); err != nil {
		return err
	}

	if p, ok := v.(interface{ SetDefaults() }); ok {
		p.SetDefaults()
	} else if p, ok := rv.Addr().Interface().(interface{ SetDefaults() }); ok {
		p.SetDefaults()
	}

	if c.Validator == nil {
		return Validate(v)
	}
	err := c.Validator(v)
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*ValidationError](err); ok {
		return err
	}
	return &ValidationError{Err: err}
}

// sourceFieldsOf lists the fields of t, embedded structs included, that never
// take a value from a JSON body: those tagged query, param or header without a
// json tag, which take it only from where their tag says, and uploaded files,
// which only a multipart form carries.
func sourceFieldsOf(t reflect.Type) [][]int {
	if v, ok := sourceFields.Load(t); ok {
		return v.([][]int)
	}
	var list [][]int
	seen := map[reflect.Type]bool{}
	var walk func(t reflect.Type, prefix []int)
	walk = func(t reflect.Type, prefix []int) {
		if seen[t] {
			return
		}
		seen[t] = true
		defer delete(seen, t)
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			index := append(append([]int(nil), prefix...), i)
			if f.Anonymous {
				ft := f.Type
				if ft.Kind() == reflect.Pointer {
					ft = ft.Elem()
				}
				if ft.Kind() == reflect.Struct {
					walk(ft, index)
					continue
				}
			}
			if !f.IsExported() {
				continue
			}
			if f.Type == fileHeaderType || f.Type == fileHeadersType {
				list = append(list, index)
				continue
			}
			if _, ok := f.Tag.Lookup("json"); ok {
				continue
			}
			if f.Tag.Get("query") != "" || f.Tag.Get("param") != "" || f.Tag.Get("header") != "" {
				list = append(list, index)
			}
		}
	}
	walk(t, nil)
	v, _ := sourceFields.LoadOrStore(t, list)
	return v.([][]int)
}

// keepSourceFields copies the fields sourceFieldsOf lists before a JSON body is
// decoded into rv, so that restoreSourceFields can undo what the body set.
func keepSourceFields(rv reflect.Value, fields [][]int) []reflect.Value {
	if len(fields) == 0 {
		return nil
	}
	kept := make([]reflect.Value, len(fields))
	for i, index := range fields {
		f, err := rv.FieldByIndexErr(index)
		if err != nil {
			continue
		}
		f = settable(f)
		kept[i] = reflect.New(f.Type()).Elem()
		kept[i].Set(f)
	}
	return kept
}

// restoreSourceFields puts back what keepSourceFields copied, and zeroes such a
// field in an embedded struct the body's decoding allocated.
func restoreSourceFields(rv reflect.Value, fields [][]int, kept []reflect.Value) {
	for i, index := range fields {
		if i >= len(kept) {
			return
		}
		f, err := rv.FieldByIndexErr(index)
		if err != nil {
			continue
		}
		f = settable(f)
		if kept[i].IsValid() {
			f.Set(kept[i])
		} else {
			f.SetZero()
		}
	}
}

// settable returns f itself, or, for an exported field reached through an
// unexported embedded struct, which a JSON decoder fills all the same, a
// settable view of it.
func settable(f reflect.Value) reflect.Value {
	if f.CanSet() {
		return f
	}
	return reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem()
}

func (c *Context) bindRecursive(rv reflect.Value, form *formValues) error {
	rt := rv.Type()
	for i := 0; i < rt.NumField(); i++ {
		field := rt.Field(i)
		fv := rv.Field(i)

		if !fv.CanSet() {
			continue
		}

		if field.Anonymous && fv.Kind() == reflect.Struct {
			if err := c.bindRecursive(fv, form); err != nil {
				return err
			}
			continue
		}

		multi := fv.Kind() == reflect.Slice && fv.Type().Elem().Kind() != reflect.Uint8
		var raw string
		var vals []string

		if key := field.Tag.Get("form"); key != "" && form != nil {
			switch fv.Type() {
			case fileHeaderType:
				if files := form.files(key); len(files) > 0 {
					fv.Set(reflect.ValueOf(files[0]))
				}
				continue
			case fileHeadersType:
				if files := form.files(key); len(files) > 0 {
					fv.Set(reflect.ValueOf(files))
				}
				continue
			}
			if multi {
				vals = form.all(key)
			} else {
				raw = form.first(key)
			}
		} else if key := field.Tag.Get("query"); key != "" {
			if multi {
				vals = toStrings(c.RequestCtx.QueryArgs().PeekMulti(key))
			} else {
				raw = c.Query(key)
			}
		} else if key := field.Tag.Get("param"); key != "" {
			raw = c.Param(key)
		} else if key := field.Tag.Get("header"); key != "" {
			if multi {
				vals = toStrings(c.RequestCtx.Request.Header.PeekAll(key))
			} else {
				raw = c.Header(key)
			}
		} else {
			continue
		}

		var err error
		switch {
		case multi && len(vals) > 0:
			s := reflect.MakeSlice(fv.Type(), len(vals), len(vals))
			for j, val := range vals {
				if err = setField(s.Index(j), val); err != nil {
					break
				}
			}
			if err == nil {
				fv.Set(s)
			}
		case !multi && raw != "":
			err = setField(fv, raw)
		}
		if err != nil {
			return &BindError{Field: bindKey(field), Err: err}
		}
	}
	return nil
}

func bindKey(field reflect.StructField) string {
	for _, tag := range [...]string{"form", "query", "param", "header"} {
		if key := field.Tag.Get(tag); key != "" {
			return key
		}
	}
	return field.Name
}

func setField(fv reflect.Value, raw string) error {
	switch fv.Kind() {
	case reflect.Pointer:
		nv := reflect.New(fv.Type().Elem())
		if err := setField(nv.Elem(), raw); err != nil {
			return err
		}
		fv.Set(nv)

	case reflect.String:
		fv.SetString(raw)

	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(raw, 10, fv.Type().Bits())
		if err != nil {
			return fmt.Errorf("expected integer, got %q", raw)
		}
		fv.SetInt(n)

	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, err := strconv.ParseUint(raw, 10, fv.Type().Bits())
		if err != nil {
			return fmt.Errorf("expected unsigned integer, got %q", raw)
		}
		fv.SetUint(n)

	case reflect.Float32, reflect.Float64:
		n, err := strconv.ParseFloat(raw, fv.Type().Bits())
		if err != nil {
			return fmt.Errorf("expected number, got %q", raw)
		}
		fv.SetFloat(n)

	case reflect.Bool:
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return fmt.Errorf("expected boolean, got %q", raw)
		}
		fv.SetBool(b)
	}
	return nil
}

func hasMediaType(ct []byte, mt string) bool {
	if len(ct) < len(mt) || !bytes.EqualFold(ct[:len(mt)], []byte(mt)) {
		return false
	}
	return len(ct) == len(mt) || ct[len(mt)] == ';' || ct[len(mt)] == ' '
}

func toStrings(b [][]byte) []string {
	if len(b) == 0 {
		return nil
	}
	s := make([]string, len(b))
	for i, v := range b {
		s[i] = string(v)
	}
	return s
}
