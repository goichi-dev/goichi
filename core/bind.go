package core

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/goichi-dev/goichi/internal/json"
	"github.com/valyala/fasthttp"
	"math"
	"mime/multipart"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"unsafe"
)

var (
	fileHeaderType  = reflect.TypeFor[*multipart.FileHeader]()
	fileHeadersType = reflect.TypeFor[[]*multipart.FileHeader]()
	bindPlans       sync.Map

	errContentType = errors.New("the Content-Type of the body is neither JSON nor a form")
	errNoBody      = errors.New("the body is empty")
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
// A slice field takes every value of a repeated form field or query parameter,
// and every element of a header's comma-separated list, whether the elements
// come on one line or on several. A pointer field is allocated only when its
// value is present. A field of type *multipart.FileHeader or
// []*multipart.FileHeader tagged form receives the uploaded files of that name.
// If v implements SetDefaults() it is called next, and the result is validated
// against the struct's validate tags, or by the app's own validator when it has
// one.
//
// JSONCodec.RequireContentType makes Bind refuse a body of another type instead.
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
	plan := bindPlanOf(rv.Type())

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
		if c.Codec != nil && c.Codec.RequireContentType {
			switch isJSON := isJSONType(ct); {
			case !isJSON && len(body) > 0:
				return &BindError{Err: errContentType}
			case isJSON && len(body) == 0:
				return &BindError{Err: errNoBody}
			}
		}
		if len(body) == 0 {
			break
		}
		unmarshal := json.Unmarshal
		if c.Codec != nil && c.Codec.Unmarshal != nil {
			unmarshal = c.Codec.Unmarshal
		}
		keep := keepSourceFields(rv, plan.source)
		if err := unmarshal(body, v); err != nil {
			return &BindError{Err: fmt.Errorf("invalid JSON: %w", err)}
		}
		restoreSourceFields(rv, plan.source, keep)
	}

	if _, err := c.bindRecursive(rv, plan.fields, form); err != nil {
		return err
	}

	if p, ok := v.(interface{ SetDefaults() }); ok {
		p.SetDefaults()
	}

	if c.Validator == nil {
		vp := plan.validation(rv.Type())
		if vp == nil {
			return nil
		}
		return vp.validate(rv)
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

// bindPlan is what Bind needs from a struct type's tags, read once per type:
// the fields to fill from the request, and the fields a JSON body may not fill.
type bindPlan struct {
	fields   []bindField
	source   [][]int
	validate atomic.Pointer[validationRef]
}

type validationRef struct{ plan *typePlan }

func (p *bindPlan) validation(t reflect.Type) *typePlan {
	if r := p.validate.Load(); r != nil {
		return r.plan
	}
	r := &validationRef{plan: planFor(t)}
	p.validate.Store(r)
	return r.plan
}

type bindField struct {
	index                      int
	form, query, param, header string
	key                        string
	file                       reflect.Type
	multi                      bool
	embedded                   []bindField
	pointer                    reflect.Type
}

func bindPlanOf(t reflect.Type) *bindPlan {
	if v, ok := bindPlans.Load(t); ok {
		return v.(*bindPlan)
	}
	v, _ := bindPlans.LoadOrStore(t, &bindPlan{fields: bindFieldsOf(t), source: sourceFieldsOf(t)})
	return v.(*bindPlan)
}

// bindFieldsOf lists the settable fields of t that carry a form, query, param
// or header tag, and the embedded structs and struct pointers, exported or not,
// whose fields are filled the same way.
func bindFieldsOf(t reflect.Type) []bindField {
	return bindFieldsIn(t, map[reflect.Type]bool{})
}

func bindFieldsIn(t reflect.Type, open map[reflect.Type]bool) []bindField {
	if open[t] {
		return nil
	}
	open[t] = true
	defer delete(open, t)
	var list []bindField
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Anonymous && f.Type.Kind() == reflect.Struct {
			list = append(list, bindField{index: i, embedded: bindFieldsIn(f.Type, open)})
			continue
		}
		if f.Anonymous && f.Type.Kind() == reflect.Pointer && f.Type.Elem().Kind() == reflect.Struct {
			if inner := bindFieldsIn(f.Type.Elem(), open); inner != nil {
				list = append(list, bindField{index: i, embedded: inner, pointer: f.Type.Elem()})
			}
			continue
		}
		if !f.IsExported() {
			continue
		}
		bf := bindField{
			index:  i,
			form:   f.Tag.Get("form"),
			query:  f.Tag.Get("query"),
			param:  f.Tag.Get("param"),
			header: f.Tag.Get("header"),
			key:    bindKey(f),
			multi:  f.Type.Kind() == reflect.Slice && f.Type.Elem().Kind() != reflect.Uint8,
		}
		if bf.form == "" && bf.query == "" && bf.param == "" && bf.header == "" {
			continue
		}
		if f.Type == fileHeaderType || f.Type == fileHeadersType {
			bf.file = f.Type
		}
		list = append(list, bf)
	}
	return list
}

// sourceFieldsOf lists the fields of t, embedded structs included, that never
// take a value from a JSON body: those tagged query, param or header without a
// json tag, which take it only from where their tag says, and uploaded files,
// which only a multipart form carries.
func sourceFieldsOf(t reflect.Type) [][]int {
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
	return list
}

// keepSourceFields copies the fields sourceFieldsOf lists before a JSON body is
// decoded into rv, so that restoreSourceFields can undo what the body set.
func keepSourceFields(rv reflect.Value, fields [][]int) []reflect.Value {
	if len(fields) == 0 {
		return nil
	}
	var kept []reflect.Value
	for i, index := range fields {
		f, err := rv.FieldByIndexErr(index)
		if err != nil {
			continue
		}
		f = settable(f)
		if f.IsZero() {
			continue
		}
		if kept == nil {
			kept = make([]reflect.Value, len(fields))
		}
		kept[i] = reflect.New(f.Type()).Elem()
		kept[i].Set(f)
	}
	return kept
}

// restoreSourceFields puts back what keepSourceFields copied and zeroes every
// other such field, the ones that were zero and those in an embedded struct
// the body's decoding allocated.
func restoreSourceFields(rv reflect.Value, fields [][]int, kept []reflect.Value) {
	for i, index := range fields {
		f, err := rv.FieldByIndexErr(index)
		if err != nil {
			continue
		}
		f = settable(f)
		if i < len(kept) && kept[i].IsValid() {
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

// bindRecursive fills fields of rv and reports whether the request had a value
// for any of them. An embedded struct pointer that is nil is allocated only
// when it does.
func (c *Context) bindRecursive(rv reflect.Value, fields []bindField, form *formValues) (bool, error) {
	found := false
	for i := range fields {
		bf := &fields[i]
		fv := rv.Field(bf.index)

		if bf.pointer != nil {
			fv = settable(fv)
			target := fv
			if fv.IsNil() {
				target = reflect.New(bf.pointer)
			}
			set, err := c.bindRecursive(target.Elem(), bf.embedded, form)
			if err != nil {
				return found, err
			}
			if set && fv.IsNil() {
				fv.Set(target)
			}
			found = found || set
			continue
		}
		if bf.embedded != nil {
			set, err := c.bindRecursive(settable(fv), bf.embedded, form)
			if err != nil {
				return found, err
			}
			found = found || set
			continue
		}

		var raw string
		var vals []string

		if bf.form != "" && form != nil {
			switch bf.file {
			case fileHeaderType:
				if files := form.files(bf.form); len(files) > 0 {
					fv.Set(reflect.ValueOf(files[0]))
					found = true
				}
				continue
			case fileHeadersType:
				if files := form.files(bf.form); len(files) > 0 {
					fv.Set(reflect.ValueOf(files))
					found = true
				}
				continue
			}
			if bf.multi {
				vals = form.all(bf.form)
			} else {
				raw = form.first(bf.form)
			}
		} else if bf.query != "" {
			if bf.multi {
				vals = toStrings(c.RequestCtx.QueryArgs().PeekMulti(bf.query))
			} else {
				raw = c.Query(bf.query)
			}
		} else if bf.param != "" {
			raw = c.Param(bf.param)
		} else if bf.header != "" {
			if bf.multi {
				vals = headerList(c.RequestCtx.Request.Header.PeekAll(bf.header))
			} else {
				raw = c.Header(bf.header)
			}
		} else {
			continue
		}

		var err error
		switch {
		case bf.multi && len(vals) > 0:
			s := reflect.MakeSlice(fv.Type(), len(vals), len(vals))
			for j, val := range vals {
				if err = setField(s.Index(j), val); err != nil {
					break
				}
			}
			if err == nil {
				fv.Set(s)
				found = true
			}
		case !bf.multi && raw != "":
			err = setField(fv, raw)
			found = true
		}
		if err != nil {
			return found, &BindError{Field: bf.key, Err: err}
		}
	}
	return found, nil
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
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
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

// isJSONType reports whether ct is application/json or application/<name>+json.
func isJSONType(ct []byte) bool {
	if i := bytes.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	ct = bytes.Trim(ct, " \t")
	const app, suffix = "application/", "+json"
	if len(ct) < len(app) || !bytes.EqualFold(ct[:len(app)], []byte(app)) {
		return false
	}
	name := ct[len(app):]
	return bytes.EqualFold(name, []byte("json")) || len(name) > len(suffix) && bytes.EqualFold(name[len(name)-len(suffix):], []byte(suffix))
}

// headerList reads the lines of a header as one comma-separated list, as RFC
// 9110 section 5.3 makes "a, b" and two lines "a" and "b" the same: elements
// are split at commas outside double quotes, spaces and tabs around them are
// dropped, and so are empty elements.
func headerList(lines [][]byte) []string {
	var out []string
	for _, line := range lines {
		start, quoted, escaped := 0, false, false
		for i := 0; i <= len(line); i++ {
			if i < len(line) {
				ch := line[i]
				switch {
				case escaped:
					escaped = false
					continue
				case quoted && ch == '\\':
					escaped = true
					continue
				case ch == '"':
					quoted = !quoted
					continue
				case quoted || ch != ',':
					continue
				}
			}
			if v := bytes.Trim(line[start:i], " \t"); len(v) > 0 {
				out = append(out, string(v))
			}
			start = i + 1
		}
	}
	return out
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
