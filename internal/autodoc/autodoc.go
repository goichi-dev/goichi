// Package autodoc builds an OpenAPI 3.1 document from the Go types of typed
// routes, once, before the app serves.
package autodoc

import (
	"bytes"
	"cmp"
	"encoding"
	"errors"
	"fmt"
	"maps"
	"math"
	"mime/multipart"
	"net/http"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/goichi-dev/goichi/internal/json"
)

const (
	JSON Kind = iota
	Text
	Bytes
	Empty
)

const (
	catOther category = iota
	catString
	catInt
	catUint
	catFloat
	catList
	catMap
)

var (
	timeType        = reflect.TypeFor[time.Time]()
	jsonMarshaler   = reflect.TypeFor[interface{ MarshalJSON() ([]byte, error) }]()
	textMarshaler   = reflect.TypeFor[encoding.TextMarshaler]()
	defaulter       = reflect.TypeFor[interface{ SetDefaults() }]()
	fileHeaderType  = reflect.TypeFor[*multipart.FileHeader]()
	fileHeadersType = reflect.TypeFor[[]*multipart.FileHeader]()
	securitySchemes = map[string]json.RawMessage{
		"bearer": json.RawMessage(`{"type":"http","scheme":"bearer","bearerFormat":"JWT"}`),
		"apikey": json.RawMessage(`{"type":"apiKey","in":"header","name":"X-API-Key"}`),
		"basic":  json.RawMessage(`{"type":"http","scheme":"basic"}`),
	}
	ignoredHeaders = []string{"accept", "content-type", "authorization"}
)

// Kind is how a typed route writes its answer.
type Kind uint8

type category uint8

// Route is one typed route: In is the struct the request is bound into and Out
// the type of the answer's body, Reply already taken off. Type is the content type
// of a text or byte answer that has one of its own.
type Route struct {
	Method  string
	Path    string
	Summary string
	Desc    string
	Tags    []string
	NoAuth  bool
	In      reflect.Type
	Bind    bool
	Out     reflect.Type
	Kind    Kind
	Status  int
	Reply   bool
	Type    string
	More    map[int]any
}

// AnyOf is an answer in Route.More whose body is one of several types.
type AnyOf []any

// Options are the parts of a document that do not come from the routes.
// ErrorBody says that errors are answered with goichi's {"error": "..."} body.
// Describe are asked in turn for the description of a field without a doc tag,
// and CheckExample says whether a value in JSON fits the field and its rules.
type Options struct {
	Title        string
	Desc         string
	Version      string
	Security     string
	ErrorBody    bool
	Describe     []func(owner reflect.Type, field reflect.StructField) string
	CheckExample func(field reflect.StructField, value []byte, quoted bool) error
}

type kv struct {
	k string
	v any
}

type obj []kv

type schema struct {
	Ref                  string            `json:"$ref,omitempty"`
	Type                 any               `json:"type,omitempty"`
	Format               string            `json:"format,omitempty"`
	ContentEncoding      string            `json:"contentEncoding,omitempty"`
	ContentMediaType     string            `json:"contentMediaType,omitempty"`
	Description          string            `json:"description,omitempty"`
	Examples             []json.RawMessage `json:"examples,omitempty"`
	Enum                 []any             `json:"enum,omitempty"`
	Const                json.RawMessage   `json:"const,omitempty"`
	Pattern              string            `json:"pattern,omitempty"`
	MinLength            *uint64           `json:"minLength,omitempty"`
	MaxLength            *uint64           `json:"maxLength,omitempty"`
	MinItems             *uint64           `json:"minItems,omitempty"`
	MaxItems             *uint64           `json:"maxItems,omitempty"`
	MinProperties        *uint64           `json:"minProperties,omitempty"`
	MaxProperties        *uint64           `json:"maxProperties,omitempty"`
	Minimum              *float64          `json:"minimum,omitempty"`
	ExclusiveMinimum     *float64          `json:"exclusiveMinimum,omitempty"`
	Maximum              *float64          `json:"maximum,omitempty"`
	ExclusiveMaximum     *float64          `json:"exclusiveMaximum,omitempty"`
	Items                *schema           `json:"items,omitempty"`
	Properties           obj               `json:"properties,omitempty"`
	AdditionalProperties *schema           `json:"additionalProperties,omitempty"`
	Required             []string          `json:"required,omitempty"`
	AnyOf                []*schema         `json:"anyOf,omitempty"`
	AllOf                []*schema         `json:"allOf,omitempty"`
	Not                  *schema           `json:"not,omitempty"`
}

type jfield struct {
	owner  reflect.Type
	name   string
	tagged bool
	index  []int
	sf     reflect.StructField
	quoted bool
}

type gen struct {
	names map[reflect.Type]string
	used  map[string]bool
	order []reflect.Type
	defs  map[reflect.Type]*schema
	opIDs map[string]bool
	walk  map[reflect.Type]bool

	inline  map[reflect.Type]bool
	filled  map[string]bool
	unknown bool

	opts    Options
	where   string
	missing []string
	err     error
}

func (o obj) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, e := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, err := json.Marshal(e.k)
		if err != nil {
			return nil, err
		}
		v, err := json.Marshal(e.v)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func (o obj) find(k string) int {
	for i, e := range o {
		if e.k == k {
			return i
		}
	}
	return -1
}

// Build returns the OpenAPI 3.1 document of routes, and what in it has no
// description.
func Build(opts Options, routes []Route) ([]byte, []string, error) {
	g := newGen(nil, opts)
	security := ""
	if _, ok := securitySchemes[opts.Security]; ok {
		security = opts.Security
	}
	paths, err := g.paths(routes, security != "", opts.ErrorBody)
	if err != nil {
		return nil, nil, err
	}
	info := obj{{"title", opts.Title}}
	if opts.Desc != "" {
		info = append(info, kv{"description", opts.Desc})
	}
	info = append(info, kv{"version", opts.Version})
	doc := obj{{"openapi", "3.1.0"}, {"info", info}, {"paths", paths}}
	var components obj
	if len(g.order) > 0 {
		components = append(components, kv{"schemas", g.schemas()})
	}
	if security != "" {
		components = append(components, kv{"securitySchemes", obj{{security, securitySchemes[security]}}})
		doc = append(doc, kv{"security", []obj{{{security, []string{}}}}})
	}
	if len(components) > 0 {
		doc = append(doc, kv{"components", components})
	}
	b, err := json.Marshal(doc)
	return b, g.missing, err
}

// Merge adds routes to spec, an OpenAPI 3.1 document in JSON. A path and method
// spec already describes is an error; a schema name spec already uses is left
// to it and the routes' schema takes another. The list is of what the routes
// leave without a description; spec itself is not looked at.
func Merge(spec []byte, opts Options, routes []Route) ([]byte, []string, error) {
	top, err := parseObj(spec)
	if err != nil {
		return nil, nil, fmt.Errorf("the Spec: %w", err)
	}
	var components, schemas obj
	if i := top.find("components"); i >= 0 {
		if components, err = parseObj(top[i].v.(json.RawMessage)); err != nil {
			return nil, nil, fmt.Errorf("the Spec's components: %w", err)
		}
		if j := components.find("schemas"); j >= 0 {
			if schemas, err = parseObj(components[j].v.(json.RawMessage)); err != nil {
				return nil, nil, fmt.Errorf("the Spec's schemas: %w", err)
			}
		}
	}
	reserved := make(map[string]bool, len(schemas))
	for _, e := range schemas {
		reserved[e.k] = true
	}
	g := newGen(reserved, opts)
	var paths obj
	if i := top.find("paths"); i >= 0 {
		if paths, err = parseObj(top[i].v.(json.RawMessage)); err != nil {
			return nil, nil, fmt.Errorf("the Spec's paths: %w", err)
		}
	}
	for _, p := range paths {
		item, err := parseObj(p.v.(json.RawMessage))
		if err != nil {
			return nil, nil, fmt.Errorf("the Spec's path %s: %w", p.k, err)
		}
		for _, op := range item {
			var o struct {
				ID string `json:"operationId"`
			}
			if json.Unmarshal(op.v.(json.RawMessage), &o) == nil && o.ID != "" {
				g.opIDs[o.ID] = true
			}
		}
	}
	auto, err := g.paths(routes, true, opts.ErrorBody)
	if err != nil {
		return nil, nil, err
	}

	shapes := make(map[string]string, len(paths))
	for _, p := range paths {
		shapes[shape(p.k)] = p.k
	}
	for _, p := range auto {
		if other, ok := shapes[shape(p.k)]; ok && other != p.k {
			return nil, nil, fmt.Errorf("the Spec's path %s and the typed route path %s are one path with different parameter names", other, p.k)
		}
		i := paths.find(p.k)
		if i < 0 {
			paths = append(paths, p)
			continue
		}
		item, err := parseObj(paths[i].v.(json.RawMessage))
		if err != nil {
			return nil, nil, fmt.Errorf("the Spec's path %s: %w", p.k, err)
		}
		for _, op := range p.v.(obj) {
			if item.find(op.k) >= 0 {
				return nil, nil, fmt.Errorf("%s %s is both in the Spec and a typed route", strings.ToUpper(op.k), p.k)
			}
			item = append(item, op)
		}
		paths[i].v = item
	}
	top = set(top, "paths", paths)
	if len(g.order) > 0 {
		schemas = append(schemas, g.schemas()...)
		components = set(components, "schemas", schemas)
		top = set(top, "components", components)
	}
	b, err := json.Marshal(top)
	return b, g.missing, err
}

func set(o obj, k string, v any) obj {
	if i := o.find(k); i >= 0 {
		o[i].v = v
		return o
	}
	return append(o, kv{k, v})
}

func parseObj(b []byte) (obj, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if t != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	var o obj
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		k, ok := t.(string)
		if !ok {
			return nil, errors.New("not a JSON object")
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		if o.find(k) >= 0 {
			return nil, fmt.Errorf("the key %q appears twice", k)
		}
		o = append(o, kv{k, raw})
	}
	return o, nil
}

func newGen(reserved map[string]bool, opts Options) *gen {
	used := make(map[string]bool, len(reserved))
	for k := range reserved {
		used[k] = true
	}
	return &gen{names: map[reflect.Type]string{}, used: used, defs: map[reflect.Type]*schema{}, opIDs: map[string]bool{}, walk: map[reflect.Type]bool{}, inline: map[reflect.Type]bool{}, opts: opts}
}

func (g *gen) schemas() obj {
	o := make(obj, 0, len(g.order))
	for _, t := range g.order {
		o = append(o, kv{g.names[t], g.defs[t]})
	}
	return o
}

func (g *gen) paths(routes []Route, security, errorBody bool) (obj, error) {
	var paths obj
	shapes := map[string]string{}
	for _, r := range routes {
		p, keys := convertPath(r.Path)
		if other, ok := shapes[shape(p)]; ok && other != p {
			return nil, fmt.Errorf("%s and %s are one path with different parameter names", other, p)
		}
		shapes[shape(p)] = p
		g.where = r.Method + " " + r.Path
		if r.Summary == "" {
			g.missing = append(g.missing, g.where+" has no summary")
		}
		op := g.operation(r, keys, security, errorBody)
		if g.err != nil {
			return nil, fmt.Errorf("%s: %w", g.where, g.err)
		}
		method := strings.ToLower(r.Method)
		i := paths.find(p)
		if i < 0 {
			paths = append(paths, kv{p, obj{{method, op}}})
			continue
		}
		item := paths[i].v.(obj)
		if item.find(method) >= 0 {
			return nil, fmt.Errorf("%s %s is two typed routes", r.Method, p)
		}
		paths[i].v = append(item, kv{method, op})
	}
	return paths, nil
}

// operationID names an operation after its method and path, such as
// get-users-by-id for GET /users/:id, unique in the document.
func (g *gen) operationID(method, path string) string {
	raw := strings.ToLower(method)
	for seg := range strings.SplitSeq(path, "/") {
		switch {
		case seg == "":
			continue
		case seg[0] == ':':
			raw += "-by-" + seg[1:]
		case seg[0] == '*':
			name := seg[1:]
			if name == "" {
				name = "wildcard"
			}
			raw += "-" + name
		default:
			raw += "-" + seg
		}
	}
	var b strings.Builder
	dash := false
	for _, c := range strings.ToLower(raw) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			b.WriteRune(c)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	base := strings.TrimSuffix(b.String(), "-")
	id := base
	for n := 2; g.opIDs[id]; n++ {
		id = base + "-" + strconv.Itoa(n)
	}
	g.opIDs[id] = true
	return id
}

func shape(p string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(p, '{')
		j := strings.IndexByte(p[i+1:], '}')
		if i < 0 || j < 0 {
			b.WriteString(p)
			return b.String()
		}
		b.WriteString(p[:i+1])
		p = p[i+1+j:]
	}
}

// pathName is the name the document gives the parameter key: "wildcard" for
// the unnamed catch-all, whose key is "*".
func pathName(key string) string {
	if key == "*" {
		return "wildcard"
	}
	return key
}

func convertPath(p string) (string, []string) {
	var b strings.Builder
	var keys []string
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case ':', '*':
			end := len(p)
			if p[i] == ':' {
				if j := strings.IndexByte(p[i:], '/'); j >= 0 {
					end = i + j
				}
			}
			key := p[i+1 : end]
			if key == "" {
				key = "*"
			}
			keys = append(keys, key)
			b.WriteString("{" + pathName(key) + "}")
			i = end - 1
		default:
			b.WriteByte(p[i])
		}
	}
	return b.String(), keys
}

func (g *gen) operation(r Route, keys []string, security, errorBody bool) obj {
	op := obj{{"operationId", g.operationID(r.Method, r.Path)}}
	if r.Summary != "" {
		op = append(op, kv{"summary", r.Summary})
	}
	if r.Desc != "" {
		op = append(op, kv{"description", r.Desc})
	}
	if len(r.Tags) > 0 {
		op = append(op, kv{"tags", r.Tags})
	}
	g.filled, g.unknown = defaulted(r.In)
	params, form := g.inputs(r.In, keys)
	body := g.requestBody(r.In, form)
	g.filled, g.unknown = nil, false
	if len(params) > 0 {
		op = append(op, kv{"parameters", params})
	}
	if body != nil {
		op = append(op, kv{"requestBody", body})
	}
	op = append(op, kv{"responses", g.responses(r, errorBody)})
	if r.NoAuth && security {
		op = append(op, kv{"security", []obj{}})
	}
	return op
}

func (g *gen) inputs(in reflect.Type, keys []string) ([]obj, []formField) {
	var query, header []obj
	var form []formField
	pathFields := map[string]ownedField{}
	seen := map[string]bool{}
	open := map[reflect.Type]bool{}
	var walk func(t reflect.Type, optional bool)
	walk = func(t reflect.Type, optional bool) {
		if open[t] {
			return
		}
		open[t] = true
		defer delete(open, t)
		for i := 0; i < t.NumField(); i++ {
			sf := t.Field(i)
			if et := embeddedStruct(sf); et != nil {
				walk(et, optional || sf.Type.Kind() == reflect.Pointer)
				continue
			}
			if !sf.IsExported() {
				continue
			}
			if sf.Tag.Get("form") != "" {
				form = append(form, formField{t, sf, optional})
			}
			if key := sf.Tag.Get("query"); key != "" {
				if !seen["q"+key] {
					seen["q"+key] = true
					query = append(query, g.optionalIf(g.param(t, sf, key, "query"), optional))
				}
			} else if key := sf.Tag.Get("param"); key != "" {
				if _, ok := pathFields[key]; !ok {
					pathFields[key] = ownedField{t, sf}
				}
			} else if key := sf.Tag.Get("header"); key != "" {
				if !seen["h"+strings.ToLower(key)] && !slices.Contains(ignoredHeaders, strings.ToLower(key)) {
					seen["h"+strings.ToLower(key)] = true
					header = append(header, g.optionalIf(g.param(t, sf, key, "header"), optional))
				}
			}
		}
	}
	walk(in, false)
	params := make([]obj, 0, len(keys)+len(query)+len(header))
	for _, key := range keys {
		if f, ok := pathFields[key]; ok {
			p := g.param(f.owner, f.sf, pathName(key), "path")
			p[2].v = true
			params = append(params, p)
			continue
		}
		g.lacks("path "+pathName(key), "")
		params = append(params, obj{{"name", pathName(key)}, {"in", "path"}, {"required", true}, {"schema", &schema{Type: "string"}}})
	}
	params = append(params, query...)
	return append(params, header...), form
}

// ownedField is a field with the struct it is declared in, which an embedded
// field does not have in common with the struct it is found through.
type ownedField struct {
	owner reflect.Type
	sf    reflect.StructField
}

// describe is the description of a field: its doc tag, or the first that one of
// the app's own sources has. Without one the field is noted as missing.
func (g *gen) describe(owner reflect.Type, sf reflect.StructField, what string) string {
	if d := sf.Tag.Get("doc"); d != "" {
		return d
	}
	for _, ask := range g.opts.Describe {
		if d := strings.TrimSpace(ask(owner, sf)); d != "" {
			return d
		}
	}
	g.lacks(what, " ("+owner.String()+"."+sf.Name+")")
	return ""
}

// lacks notes a gap once, also for a field both a JSON body and a form have.
func (g *gen) lacks(what, field string) {
	place, end := g.where+": ", field+" has no description"
	if field == "" {
		place += what + end
	}
	if !slices.ContainsFunc(g.missing, func(m string) bool { return strings.HasPrefix(m, place) && strings.HasSuffix(m, end) }) {
		g.missing = append(g.missing, g.where+": "+what+end)
	}
}

// example is the value of the example tag in JSON, as it stands in the tag for
// a type JSON writes without quotes and as a string for the others. A value the
// field cannot hold, or its validate rules refuse, is an error.
func (g *gen) example(owner reflect.Type, sf reflect.StructField, quoted bool) json.RawMessage {
	text, ok := sf.Tag.Lookup("example")
	if !ok || g.err != nil {
		return nil
	}
	fail := func(err error) json.RawMessage {
		g.err = fmt.Errorf("the example %q of %s.%s: %w", text, owner, sf.Name, err)
		return nil
	}
	if sf.Type == fileHeaderType || sf.Type == fileHeadersType {
		return fail(errors.New("a file has no example"))
	}
	base := sf.Type
	for base.Kind() == reflect.Pointer && base.Name() == "" {
		base = base.Elem()
	}
	str, err := json.Marshal(text)
	if err != nil {
		return fail(err)
	}
	tries := [][]byte{str}
	if !quoted && base.Kind() != reflect.String && json.Valid([]byte(text)) {
		tries = [][]byte{[]byte(text), str}
	}
	var first error
	for _, v := range tries {
		err := g.opts.CheckExample(sf, v, quoted)
		if err == nil {
			return v
		}
		if first == nil {
			first = err
		}
	}
	return fail(first)
}

// formField is a field tagged form, optional when it is in an embedded struct
// pointer, which stays nil when the request has none of its fields.
type formField struct {
	owner    reflect.Type
	sf       reflect.StructField
	optional bool
}

// optionalIf marks parameter p not required when optional: its field is in an
// embedded struct pointer, which stays nil when the request has none of them.
func (g *gen) optionalIf(p obj, optional bool) obj {
	if optional {
		p[2].v = false
	}
	return p
}

func (g *gen) param(owner reflect.Type, sf reflect.StructField, name, in string) obj {
	s, required := g.fieldSchema(sf, false, false)
	if g.optional(sf) {
		required = false
	}
	p := obj{{"name", name}, {"in", in}, {"required", required}}
	if d := g.describe(owner, sf, in+" "+name); d != "" {
		p = append(p, kv{"description", d})
	}
	if v := g.example(owner, sf, false); v != nil {
		p = append(p, kv{"example", v})
	}
	return append(p, kv{"schema", s})
}

func (g *gen) requestBody(in reflect.Type, form []formField) obj {
	var content obj
	required := false
	body := g.structSchema(in, isSourceField)
	if g.unknown {
		body.Required = nil
	} else if len(g.filled) > 0 {
		for _, f := range jsonFields(in, isSourceField) {
			if g.filled[f.sf.Name] {
				body.Required = slices.DeleteFunc(body.Required, func(n string) bool { return n == f.name })
			}
		}
	}
	if len(body.Properties) > 0 {
		content = append(content, kv{"application/json", obj{{"schema", body}}})
		required = len(body.Required) > 0
	}
	if len(form) > 0 {
		urlencoded := &schema{Type: "object"}
		multi := &schema{Type: "object"}
		hasFile, needsFile := false, false
		for _, ff := range form {
			sf := ff.sf
			name := sf.Tag.Get("form")
			if multi.Properties.find(name) >= 0 {
				continue
			}
			var s *schema
			tag := sf.Tag.Get("validate")
			req, file := rulesFailZero(sf.Type, tag), true
			switch sf.Type {
			case fileHeaderType:
				s = &schema{Type: "string", ContentMediaType: "application/octet-stream"}
			case fileHeadersType:
				s = &schema{Type: "array", Items: &schema{Type: "string", ContentMediaType: "application/octet-stream"}}
				applyRules(s, catList, tag, false)
			default:
				s, req = g.fieldSchema(sf, false, false)
				file = false
			}
			s.Description = g.describe(ff.owner, sf, "form "+name)
			if v := g.example(ff.owner, sf, false); v != nil {
				s.Examples = []json.RawMessage{v}
			}
			multi.Properties = append(multi.Properties, kv{name, s})
			if ff.optional || g.optional(sf) {
				req = false
			}
			if req {
				multi.Required = append(multi.Required, name)
				required = true
			}
			if file {
				hasFile, needsFile = true, needsFile || req
			} else {
				urlencoded.Properties = append(urlencoded.Properties, kv{name, s})
				if req {
					urlencoded.Required = append(urlencoded.Required, name)
				}
			}
		}
		if len(urlencoded.Properties) > 0 {
			content = append(content, kv{"application/x-www-form-urlencoded", obj{{"schema", urlencoded}}})
		}
		// Only multipart/form-data carries a file, and a page offers the first type.
		part := kv{"multipart/form-data", obj{{"schema", multi}}}
		switch {
		case needsFile:
			content = obj{part}
		case hasFile:
			content = append(obj{part}, content...)
		default:
			content = append(content, part)
		}
	}
	if len(content) == 0 {
		return nil
	}
	return obj{{"required", required}, {"content", content}}
}

func hasRequired(tag string) bool {
	for _, r := range strings.Split(tag, ",") {
		switch strings.TrimSpace(r) {
		case "required":
			return true
		case "omitempty":
			return false
		}
	}
	return false
}

func isSourceField(sf reflect.StructField) bool {
	if !sf.IsExported() {
		return false
	}
	if sf.Type == fileHeaderType || sf.Type == fileHeadersType {
		return true
	}
	if _, ok := sf.Tag.Lookup("json"); ok {
		return false
	}
	return sf.Tag.Get("query") != "" || sf.Tag.Get("param") != "" || sf.Tag.Get("header") != ""
}

func (g *gen) responses(r Route, errorBody bool) obj {
	status := strconv.Itoa(r.Status)
	ok := obj{{"description", http.StatusText(r.Status)}}
	switch r.Kind {
	case Text:
		ok = append(ok, kv{"content", obj{{cmp.Or(r.Type, "text/plain"), obj{{"schema", &schema{Type: "string"}}}}}})
	case Bytes:
		ok = append(ok, kv{"content", obj{{cmp.Or(r.Type, "application/octet-stream"), obj{}}}})
	case JSON:
		ok = append(ok, kv{"content", obj{{"application/json", obj{{"schema", g.valueOf(r.Out)}}}}})
	}
	res := obj{{status, ok}}
	if r.Reply && ownSuccess(r.More) {
		res = nil
	}
	if r.Bind {
		res = append(res, bindErrors(errorBody)...)
	}
	for _, code := range slices.Sorted(maps.Keys(r.More)) {
		e := obj{{"description", http.StatusText(code)}}
		if model := r.More[code]; model != nil {
			e = append(e, kv{"content", obj{{"application/json", obj{{"schema", g.answerOf(model)}}}}})
		}
		key := strconv.Itoa(code)
		if i := slices.IndexFunc(res, func(have kv) bool { return have.k == key }); i >= 0 {
			res[i].v = e
			continue
		}
		res = append(res, kv{key, e})
	}
	return res
}

// ownSuccess says whether the app has named the success answers of a Reply itself.
func ownSuccess(more map[int]any) bool {
	for code := range more {
		if code >= 200 && code <= 299 {
			return true
		}
	}
	return false
}

func (g *gen) answerOf(model any) *schema {
	models, ok := model.(AnyOf)
	if !ok {
		return g.valueOf(reflect.TypeOf(model))
	}
	s := &schema{}
	for _, m := range models {
		s.AnyOf = append(s.AnyOf, g.valueOf(reflect.TypeOf(m)))
	}
	return s
}

func bindErrors(errorBody bool) obj {
	var res obj
	for _, code := range [...]int{http.StatusBadRequest, http.StatusUnprocessableEntity} {
		e := obj{{"description", http.StatusText(code)}}
		if errorBody {
			e = append(e, kv{"content", obj{{"application/json", obj{{"schema", errorSchema()}}}}})
		}
		res = append(res, kv{strconv.Itoa(code), e})
	}
	return res
}

func errorSchema() *schema {
	return &schema{Type: "object", Properties: obj{{"error", &schema{Type: "string"}}}, Required: []string{"error"}}
}

func (g *gen) schemaOf(t reflect.Type) *schema {
	if t.Name() != "" && t.Kind() != reflect.Struct {
		if g.walk[t] {
			return &schema{}
		}
		g.walk[t] = true
		defer delete(g.walk, t)
	}
	if t.Kind() == reflect.Pointer {
		return nullable(g.schemaOf(t.Elem()))
	}
	if s := special(t); s != nil {
		return s
	}
	switch t.Kind() {
	case reflect.Bool:
		return &schema{Type: "boolean"}
	case reflect.Int8, reflect.Int16, reflect.Int32:
		return &schema{Type: "integer", Format: "int32"}
	case reflect.Int, reflect.Int64:
		return &schema{Type: "integer", Format: "int64"}
	case reflect.Uint8, reflect.Uint16:
		return &schema{Type: "integer", Format: "int32", Minimum: ptr(0.0)}
	case reflect.Uint, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return &schema{Type: "integer", Format: "int64", Minimum: ptr(0.0)}
	case reflect.Float32:
		return &schema{Type: "number", Format: "float"}
	case reflect.Float64:
		return &schema{Type: "number", Format: "double"}
	case reflect.String:
		return &schema{Type: "string"}
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 && !marshals(t.Elem()) {
			return &schema{Type: "string", ContentEncoding: "base64"}
		}
		return &schema{Type: "array", Items: g.valueOf(t.Elem())}
	case reflect.Array:
		return &schema{Type: "array", Items: g.valueOf(t.Elem())}
	case reflect.Map:
		return &schema{Type: "object", AdditionalProperties: g.valueOf(t.Elem())}
	case reflect.Struct:
		if t.Name() == "" {
			return g.structSchema(t, nil)
		}
		return g.ref(t)
	}
	return &schema{}
}

func (g *gen) valueOf(t reflect.Type) *schema {
	s := g.schemaOf(t)
	if t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
		return nullable(s)
	}
	return s
}

func special(t reflect.Type) *schema {
	switch {
	case t == timeType:
		return &schema{Type: "string", Format: "date-time"}
	case t.Name() == "UUID" && path.Base(t.PkgPath()) == "uuid":
		return &schema{Type: "string", Format: "uuid"}
	case t.Kind() == reflect.Interface:
		return nil
	case t.Implements(jsonMarshaler) || reflect.PointerTo(t).Implements(jsonMarshaler):
		return &schema{}
	case t.Implements(textMarshaler) || reflect.PointerTo(t).Implements(textMarshaler):
		return &schema{Type: "string"}
	}
	return nil
}

func marshals(t reflect.Type) bool {
	p := reflect.PointerTo(t)
	return t.Implements(jsonMarshaler) || p.Implements(jsonMarshaler) ||
		t.Implements(textMarshaler) || p.Implements(textMarshaler)
}

func nullable(s *schema) *schema {
	switch v := s.Type.(type) {
	case string:
		if s.Ref == "" {
			s.Type = []string{v, "null"}
			if s.Enum != nil {
				s.Enum = append(s.Enum, nil)
			}
			return s
		}
	case nil:
		if s.Ref == "" && s.AnyOf == nil {
			return s
		}
	default:
		return s
	}
	return &schema{AnyOf: []*schema{s, {Type: "null"}}}
}

func (g *gen) ref(t reflect.Type) *schema {
	name, ok := g.names[t]
	if !ok {
		name = g.name(t)
		g.names[t] = name
		g.order = append(g.order, t)
		where := g.where
		g.where = "schema " + name
		g.defs[t] = g.structSchema(t, nil)
		g.where = where
	}
	return &schema{Ref: "#/components/schemas/" + name}
}

func (g *gen) name(t reflect.Type) string {
	base := clean(t.Name())
	n := base
	if g.used[n] {
		if p := clean(path.Base(t.PkgPath())); p != "" && p != "_" {
			n = p + "." + base
		}
		for i := 2; g.used[n]; i++ {
			n = base + "_" + strconv.Itoa(i)
		}
	}
	g.used[n] = true
	return n
}

func clean(name string) string {
	var b strings.Builder
	start := 0
	flush := func(end int) {
		seg := name[start:end]
		if i := strings.LastIndexByte(seg, '/'); i >= 0 {
			seg = seg[i+1:]
		}
		b.WriteString(seg)
	}
	for i := 0; i < len(name); i++ {
		switch name[i] {
		case '[', ']', ',', ' ', '*':
			flush(i)
			b.WriteByte(name[i])
			start = i + 1
		}
	}
	flush(len(name))
	out := []byte(b.String())
	for i, c := range out {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_') {
			out[i] = '_'
		}
	}
	s := strings.TrimRight(string(out), "_")
	if s == "" {
		return "Model"
	}
	return s
}

func (g *gen) structSchema(t reflect.Type, skip func(reflect.StructField) bool) *schema {
	s := &schema{Type: "object"}
	for _, f := range jsonFields(t, skip) {
		fs, required := g.fieldSchema(f.sf, f.quoted, true)
		if et := embeddedStruct(f.sf); skip != nil && et != nil && !g.inline[et] && !marshals(et) && hasField(et, skip) {
			g.inline[et] = true
			in := g.structSchema(et, skip)
			delete(g.inline, et)
			if fs.AnyOf != nil {
				in = nullable(in)
			}
			fs = in
		}
		fs.Description = g.describe(f.owner, f.sf, f.name)
		if v := g.example(f.owner, f.sf, f.quoted); v != nil {
			fs.Examples = []json.RawMessage{v}
		}
		s.Properties = append(s.Properties, kv{f.name, fs})
		if required {
			s.Required = append(s.Required, f.name)
		}
	}
	return s
}

// embeddedStruct returns the struct type of an embedded field, or nil.
func embeddedStruct(sf reflect.StructField) reflect.Type {
	if !sf.Anonymous {
		return nil
	}
	t := sf.Type
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	return t
}

// hasField reports whether t, or a struct embedded in it, has a field match
// accepts.
func hasField(t reflect.Type, match func(reflect.StructField) bool) bool {
	seen := map[reflect.Type]bool{}
	var walk func(t reflect.Type) bool
	walk = func(t reflect.Type) bool {
		if seen[t] {
			return false
		}
		seen[t] = true
		for i := 0; i < t.NumField(); i++ {
			sf := t.Field(i)
			if et := embeddedStruct(sf); et != nil {
				if walk(et) {
					return true
				}
				continue
			}
			if match(sf) {
				return true
			}
		}
		return false
	}
	return walk(t)
}

func (g *gen) fieldSchema(sf reflect.StructField, quoted, null bool) (*schema, bool) {
	base, isPtr := sf.Type, false
	for seen := map[reflect.Type]bool{}; base.Kind() == reflect.Pointer && !seen[base]; {
		seen[base] = true
		base, isPtr = base.Elem(), true
	}
	var s *schema
	if quoted && categoryOf(base) != catString {
		s = &schema{Type: "string"}
	} else {
		s = g.schemaOf(base)
	}
	cat := categoryOf(base)
	if quoted || special(base) != nil || !matches(s, cat) {
		cat = catOther
	}
	tag := sf.Tag.Get("validate")
	required := applyRules(s, cat, tag, isPtr)
	if !isPtr && zeroFails(base, tag) {
		required = true
	}
	if !isPtr && hasRequired(tag) && s.Ref == "" && s.AnyOf == nil {
		switch base.Kind() {
		case reflect.Bool:
			if !quoted {
				s.Const = json.RawMessage(`true`)
			}
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
			reflect.Float32, reflect.Float64:
			if quoted {
				s.Not = &schema{Const: json.RawMessage(`"0"`)}
			} else {
				s.Not = &schema{Const: json.RawMessage(`0`)}
			}
		}
	}
	if bothSources(sf) {
		required = false
	}
	if null && !required && (isPtr || base.Kind() == reflect.Slice || base.Kind() == reflect.Map) {
		s = nullable(s)
	}
	return s, required
}

func defaulted(t reflect.Type) (filled map[string]bool, unknown bool) {
	if !t.Implements(defaulter) && !reflect.PointerTo(t).Implements(defaulter) {
		return nil, false
	}
	v := reflect.New(t)
	defer func() {
		if recover() != nil {
			filled, unknown = nil, true
		}
	}()
	v.Interface().(interface{ SetDefaults() }).SetDefaults()
	filled = map[string]bool{}
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		for i := 0; i < v.NumField(); i++ {
			sf := v.Type().Field(i)
			if sf.Anonymous && sf.Type.Kind() == reflect.Struct {
				walk(v.Field(i))
				continue
			}
			if !v.Field(i).IsZero() {
				filled[sf.Name] = true
			}
		}
	}
	walk(v.Elem())
	return filled, false
}

func (g *gen) optional(sf reflect.StructField) bool {
	return g.unknown || g.filled[sf.Name]
}

func bothSources(sf reflect.StructField) bool {
	name, _, _ := strings.Cut(sf.Tag.Get("json"), ",")
	if name == "-" {
		return false
	}
	_, hasJSON := sf.Tag.Lookup("json")
	return hasJSON && (sf.Tag.Get("query") != "" || sf.Tag.Get("header") != "" || sf.Tag.Get("form") != "")
}

func categoryOf(t reflect.Type) category {
	switch t.Kind() {
	case reflect.String:
		return catString
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return catInt
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return catUint
	case reflect.Float32, reflect.Float64:
		return catFloat
	case reflect.Slice, reflect.Array:
		return catList
	case reflect.Map:
		return catMap
	}
	return catOther
}

func matches(s *schema, cat category) bool {
	switch cat {
	case catString:
		return s.Type == "string"
	case catInt, catUint:
		return s.Type == "integer"
	case catFloat:
		return s.Type == "number"
	case catList:
		return s.Type == "array"
	case catMap:
		return s.Type == "object"
	}
	return true
}

func applyRules(s *schema, cat category, tag string, isPtr bool) bool {
	if tag == "" || tag == "-" {
		return false
	}
	required := false
	target := s
	var after *schema
	for _, raw := range strings.Split(tag, ",") {
		name, arg, _ := strings.Cut(strings.TrimSpace(raw), "=")
		switch name {
		case "required":
			if after == nil {
				required = true
				if cat == catString && !isPtr {
					s.MinLength = raiseU(s.MinLength, 1)
				}
			}
		case "omitempty":
			if after == nil && !isPtr && (cat == catString || cat == catInt || cat == catUint || cat == catFloat) {
				after = &schema{}
				target = after
			}
		case "email", "url", "uuid":
			if cat == catString {
				s.Format = map[string]string{"email": "email", "url": "uri", "uuid": "uuid"}[name]
			}
		case "numeric", "alpha", "alphanum":
			if cat == catString {
				addPattern(s, map[string]string{"numeric": "^[0-9]*$", "alpha": "^[A-Za-z]*$", "alphanum": "^[A-Za-z0-9]*$"}[name])
			}
		case "min", "max", "len":
			n, err := strconv.ParseFloat(arg, 64)
			if err != nil || math.IsNaN(n) || math.IsInf(n, 0) {
				continue
			}
			size(target, cat, name, n)
		case "gt", "gte", "lt", "lte":
			n, err := strconv.ParseFloat(arg, 64)
			if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || (cat != catInt && cat != catUint && cat != catFloat) {
				continue
			}
			switch name {
			case "gt":
				target.ExclusiveMinimum = raiseF(target.ExclusiveMinimum, n)
			case "gte":
				target.Minimum = raiseF(target.Minimum, n)
			case "lt":
				target.ExclusiveMaximum = lowerF(target.ExclusiveMaximum, n)
			case "lte":
				target.Maximum = lowerF(target.Maximum, n)
			}
		case "oneof":
			if e := enum(cat, strings.Fields(arg)); e != nil {
				target.Enum = e
			}
		}
	}
	if after != nil && !reflect.ValueOf(*after).IsZero() {
		zero := json.RawMessage(`0`)
		if cat == catString {
			zero = json.RawMessage(`""`)
		}
		s.AnyOf = []*schema{{Const: zero}, after}
	}
	return required
}

func zeroFails(t reflect.Type, tag string) bool {
	if rulesFailZero(t, tag) {
		return true
	}
	if t.Kind() == reflect.Array && t.Len() > 0 && t.Elem().Kind() == reflect.Struct {
		return zeroFails(t.Elem(), "")
	}
	if t.Kind() != reflect.Struct {
		return false
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() && !f.Anonymous {
			continue
		}
		if f.Type.Kind() == reflect.Pointer {
			if !f.Anonymous && rulesFailZero(f.Type, f.Tag.Get("validate")) {
				return true
			}
			continue
		}
		if zeroFails(f.Type, f.Tag.Get("validate")) {
			return true
		}
	}
	return false
}

func rulesFailZero(t reflect.Type, tag string) bool {
	if tag == "-" {
		return false
	}
	cat := categoryOf(t)
	length := 0.0
	if t.Kind() == reflect.Array {
		length = float64(t.Len())
	}
	for _, raw := range strings.Split(tag, ",") {
		name, arg, _ := strings.Cut(strings.TrimSpace(raw), "=")
		if name == "omitempty" {
			return false
		}
		n, err := strconv.ParseFloat(arg, 64)
		switch name {
		case "required":
			return true
		case "min", "max", "len":
			if err != nil || cat == catOther {
				continue
			}
			v := length
			if cat == catInt || cat == catUint || cat == catFloat {
				v = 0
			}
			if name == "min" && v < n || name == "max" && v > n || name == "len" && v != n {
				return true
			}
		case "gt", "gte", "lt", "lte":
			if err != nil || (cat != catInt && cat != catUint && cat != catFloat) {
				continue
			}
			if name == "gt" && n >= 0 || name == "gte" && n > 0 || name == "lt" && n <= 0 || name == "lte" && n < 0 {
				return true
			}
		case "oneof":
			zero := "0"
			switch cat {
			case catString:
				zero = ""
			case catInt, catUint:
			default:
				continue
			}
			if !slices.Contains(strings.Fields(arg), zero) {
				return true
			}
		}
	}
	return false
}

func size(s *schema, cat category, rule string, n float64) {
	switch cat {
	case catInt, catUint, catFloat:
		if rule != "max" {
			s.Minimum = raiseF(s.Minimum, n)
		}
		if rule != "min" {
			s.Maximum = lowerF(s.Maximum, n)
		}
		return
	}
	var lo, hi **uint64
	switch cat {
	case catString:
		lo, hi = &s.MinLength, &s.MaxLength
	case catList:
		lo, hi = &s.MinItems, &s.MaxItems
	case catMap:
		lo, hi = &s.MinProperties, &s.MaxProperties
	default:
		return
	}
	if rule == "len" && (n < 0 || n != math.Trunc(n)) {
		return
	}
	if rule != "max" && n > 0 {
		*lo = raiseU(*lo, uint64(math.Min(math.Ceil(n), math.MaxInt64)))
	}
	if rule != "min" && n >= 0 {
		*hi = lowerU(*hi, uint64(math.Min(math.Floor(n), math.MaxInt64)))
	}
}

func enum(cat category, set []string) []any {
	var out []any
	for _, v := range set {
		switch cat {
		case catString:
			out = append(out, v)
		case catInt:
			if n, err := strconv.ParseInt(v, 10, 64); err == nil && strconv.FormatInt(n, 10) == v {
				out = append(out, n)
			}
		case catUint:
			if n, err := strconv.ParseUint(v, 10, 64); err == nil && strconv.FormatUint(n, 10) == v {
				out = append(out, n)
			}
		default:
			return nil
		}
	}
	return out
}

func addPattern(s *schema, p string) {
	if s.Pattern == "" {
		s.Pattern = p
		return
	}
	s.AllOf = append(s.AllOf, &schema{Pattern: p})
}

func ptr[T any](v T) *T { return &v }

func raiseF(p *float64, n float64) *float64 {
	if p == nil || n > *p {
		return &n
	}
	return p
}

func lowerF(p *float64, n float64) *float64 {
	if p == nil || n < *p {
		return &n
	}
	return p
}

func raiseU(p *uint64, n uint64) *uint64 {
	if p == nil || n > *p {
		return &n
	}
	return p
}

func lowerU(p *uint64, n uint64) *uint64 {
	if p == nil || n < *p {
		return &n
	}
	return p
}

func jsonFields(t reflect.Type, skip func(reflect.StructField) bool) []jfield {
	type item struct {
		typ   reflect.Type
		index []int
	}
	var current []item
	next := []item{{typ: t}}
	var count map[reflect.Type]int
	nextCount := map[reflect.Type]int{}
	visited := map[reflect.Type]bool{}
	var fields []jfield
	for len(next) > 0 {
		current, next = next, nil
		count, nextCount = nextCount, map[reflect.Type]int{}
		for _, it := range current {
			if visited[it.typ] {
				continue
			}
			visited[it.typ] = true
			for i := 0; i < it.typ.NumField(); i++ {
				sf := it.typ.Field(i)
				if sf.Anonymous {
					ft := sf.Type
					if ft.Kind() == reflect.Pointer {
						ft = ft.Elem()
					}
					if !sf.IsExported() && ft.Kind() != reflect.Struct {
						continue
					}
				} else if !sf.IsExported() {
					continue
				}
				tag := sf.Tag.Get("json")
				if tag == "-" {
					continue
				}
				if skip != nil && skip(sf) {
					continue
				}
				name, opts, _ := strings.Cut(tag, ",")
				if !validTag(name) {
					name = ""
				}
				index := append(slices.Clone(it.index), i)
				ft := sf.Type
				if ft.Name() == "" && ft.Kind() == reflect.Pointer {
					ft = ft.Elem()
				}
				quoted := false
				if slices.Contains(strings.Split(opts, ","), "string") {
					switch ft.Kind() {
					case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
						reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
						reflect.Float32, reflect.Float64, reflect.String:
						quoted = true
					}
				}
				if name != "" || !sf.Anonymous || ft.Kind() != reflect.Struct {
					f := jfield{owner: it.typ, name: name, tagged: name != "", index: index, sf: sf, quoted: quoted}
					if f.name == "" {
						f.name = sf.Name
					}
					fields = append(fields, f)
					if count[it.typ] > 1 {
						fields = append(fields, f)
					}
					continue
				}
				nextCount[ft]++
				if nextCount[ft] == 1 {
					next = append(next, item{typ: ft, index: index})
				}
			}
		}
	}
	slices.SortStableFunc(fields, func(a, b jfield) int {
		if c := strings.Compare(a.name, b.name); c != 0 {
			return c
		}
		if c := len(a.index) - len(b.index); c != 0 {
			return c
		}
		if a.tagged != b.tagged {
			if a.tagged {
				return -1
			}
			return 1
		}
		return slices.Compare(a.index, b.index)
	})
	out := make([]jfield, 0, len(fields))
	for i := 0; i < len(fields); {
		j := i + 1
		for j < len(fields) && fields[j].name == fields[i].name {
			j++
		}
		g := fields[i:j]
		if len(g) == 1 || len(g[0].index) != len(g[1].index) || g[0].tagged != g[1].tagged {
			out = append(out, g[0])
		}
		i = j
	}
	slices.SortFunc(out, func(a, b jfield) int { return slices.Compare(a.index, b.index) })
	return out
}

func validTag(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		switch {
		case strings.ContainsRune("!#$%&()*+-./:;<=>?@[]^_{|}~ ", c):
		case !unicode.IsLetter(c) && !unicode.IsDigit(c):
			return false
		}
	}
	return true
}
