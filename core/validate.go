package core

import (
	"fmt"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	ruleRequired ruleKind = iota
	ruleOmitEmpty
	ruleEmail
	ruleNumeric
	ruleAlpha
	ruleAlphaNum
	ruleURL
	ruleUUID
	ruleMin
	ruleMax
	ruleLen
	ruleGT
	ruleGTE
	ruleLT
	ruleLTE
	ruleOneOf
)

const (
	maxFailures  = 100
	moreFailures = "and more"
)

var (
	plans     sync.Map
	sizeRules = map[string]ruleKind{"min": ruleMin, "max": ruleMax, "len": ruleLen,
		"gt": ruleGT, "gte": ruleGTE, "lt": ruleLT, "lte": ruleLTE}
	compareOps = map[ruleKind]string{ruleGT: ">", ruleGTE: ">=", ruleLT: "<", ruleLTE: "<="}
)

type ruleKind uint8

type rule struct {
	kind ruleKind
	n    float64
	set  []string
	text string
}

type fieldPlan struct {
	index    int
	name     string
	rules    []rule
	nested   *typePlan
	elem     *typePlan
	embedded bool
}

type typePlan struct {
	fields []fieldPlan
}

// ValidationError reports the fields that failed validation. Err is the error
// of the app's own validator, when it has one and that did not return a
// *ValidationError itself; Fields is then empty.
type ValidationError struct {
	Fields []string
	Err    error
}

func (e *ValidationError) Unwrap() error { return e.Err }

func (e *ValidationError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return "validation failed: " + strings.Join(e.Fields, "; ")
}

// Validate checks v against the validate tags on its fields, returning a
// *ValidationError listing every failure. Nested structs, pointers to structs
// and slices of structs are checked too, reported as "address.city" or
// "items[0].name".
//
// Rules: required, omitempty, email, numeric, alpha, alphanum, url (http and
// https only), uuid, min, max, len, gt, gte, lt, lte and oneof (space-separated
// values). min, max and len count characters (not bytes) on strings and items
// on slices and maps; gt, gte, lt and lte compare numbers. Format rules pass an
// empty string, so pair them with required. A pointer field that is nil passes
// every rule but required.
//
// After 100 failures the check stops and the list ends with "and more", so the
// answer to a long list of bad items stays small.
//
// The tags of a type are parsed once. An unknown rule or a malformed argument
// panics on the first use of the type, so a typo cannot silently disable a
// check.
func Validate(v any) error {
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return nil
	}
	p := planFor(rv.Type())
	if p == nil {
		return nil
	}
	return p.validate(rv)
}

func (p *typePlan) validate(rv reflect.Value) error {
	var errs []string
	p.check(rv, "", &errs)
	if len(errs) == 0 {
		return nil
	}
	if len(errs) > maxFailures {
		errs = append(errs[:maxFailures], moreFailures)
	}
	return &ValidationError{Fields: errs}
}

func planFor(t reflect.Type) *typePlan {
	if p, ok := plans.Load(t); ok {
		return p.(*typePlan)
	}
	p := compilePlan(t, map[reflect.Type]*typePlan{})
	actual, _ := plans.LoadOrStore(t, p)
	return actual.(*typePlan)
}

func compilePlan(t reflect.Type, seen map[reflect.Type]*typePlan) *typePlan {
	if p, ok := seen[t]; ok {
		return p
	}
	p := &typePlan{}
	seen[t] = p
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() && !f.Anonymous {
			continue
		}
		fp := fieldPlan{index: i, name: fieldName(f)}
		if tag := f.Tag.Get("validate"); tag != "" && tag != "-" {
			fp.rules = parseRules(t, f, tag)
		}
		ft := f.Type
		switch {
		case f.Anonymous && structElem(ft) != nil:
			fp.nested = compilePlan(structElem(ft), seen)
			fp.embedded = true
		case ft.Kind() == reflect.Struct:
			fp.nested = compilePlan(ft, seen)
		case ft.Kind() == reflect.Pointer && ft.Elem().Kind() == reflect.Struct:
			fp.nested = compilePlan(ft.Elem(), seen)
		case (ft.Kind() == reflect.Slice || ft.Kind() == reflect.Array) && structElem(ft.Elem()) != nil:
			fp.elem = compilePlan(structElem(ft.Elem()), seen)
		}
		if len(fp.rules) > 0 || fp.nested != nil || fp.elem != nil {
			p.fields = append(p.fields, fp)
		}
	}
	return p
}

func structElem(t reflect.Type) reflect.Type {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() == reflect.Struct {
		return t
	}
	return nil
}

func fieldName(f reflect.StructField) string {
	for _, key := range [...]string{"json", "form", "query", "param", "header"} {
		if name, _, _ := strings.Cut(f.Tag.Get(key), ","); name != "" && name != "-" {
			return name
		}
	}
	return f.Name
}

func parseRules(t reflect.Type, f reflect.StructField, tag string) []rule {
	var rules []rule
	for _, raw := range strings.Split(tag, ",") {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		name, arg, hasArg := strings.Cut(raw, "=")
		r := rule{text: arg}
		switch name {
		case "required":
			r.kind = ruleRequired
		case "omitempty":
			r.kind = ruleOmitEmpty
		case "email":
			r.kind = ruleEmail
		case "numeric":
			r.kind = ruleNumeric
		case "alpha":
			r.kind = ruleAlpha
		case "alphanum":
			r.kind = ruleAlphaNum
		case "url":
			r.kind = ruleURL
		case "uuid":
			r.kind = ruleUUID
		case "min", "max", "len", "gt", "gte", "lt", "lte":
			r.kind = sizeRules[name]
			n, err := strconv.ParseFloat(arg, 64)
			if !hasArg || err != nil {
				panic(fmt.Sprintf("goichi: validate rule %q on %s.%s needs a number", raw, t.Name(), f.Name))
			}
			r.n = n
		case "oneof":
			r.kind = ruleOneOf
			r.set = strings.Fields(arg)
			if len(r.set) == 0 {
				panic(fmt.Sprintf("goichi: validate rule %q on %s.%s needs values", raw, t.Name(), f.Name))
			}
		default:
			panic(fmt.Sprintf("goichi: unknown validate rule %q on %s.%s", raw, t.Name(), f.Name))
		}
		if hasArg && r.kind < ruleMin {
			panic(fmt.Sprintf("goichi: validate rule %q on %s.%s takes no argument", raw, t.Name(), f.Name))
		}
		rules = append(rules, r)
	}
	return rules
}

func (p *typePlan) check(rv reflect.Value, prefix string, errs *[]string) {
	for i := range p.fields {
		if len(*errs) > maxFailures {
			return
		}
		fp := &p.fields[i]
		fv := rv.Field(fp.index)
		if fp.embedded {
			if fv.Kind() == reflect.Pointer {
				if fv.IsNil() {
					continue
				}
				fv = fv.Elem()
			}
			fp.nested.check(fv, prefix, errs)
			continue
		}
		if len(fp.rules) > 0 && !checkRules(fp.rules, fv, prefix, fp.name, errs) {
			continue
		}
		switch {
		case fp.nested != nil:
			if fv.Kind() == reflect.Pointer {
				if fv.IsNil() {
					continue
				}
				fv = fv.Elem()
			}
			fp.nested.check(fv, joinPath(prefix, fp.name), errs)
		case fp.elem != nil:
			base := joinPath(prefix, fp.name)
			for j := 0; j < fv.Len() && len(*errs) <= maxFailures; j++ {
				ev := fv.Index(j)
				if ev.Kind() == reflect.Pointer {
					if ev.IsNil() {
						continue
					}
					ev = ev.Elem()
				}
				fp.elem.check(ev, base+"["+strconv.Itoa(j)+"]", errs)
			}
		}
	}
}

func joinPath(prefix, name string) string {
	if prefix == "" {
		return name
	}
	return prefix + "." + name
}

func checkRules(rules []rule, fv reflect.Value, prefix, name string, errs *[]string) bool {
	ok := true
	fail := func(format string, args ...any) {
		ok = false
		*errs = append(*errs, joinPath(prefix, name)+" "+fmt.Sprintf(format, args...))
	}
	for _, r := range rules {
		switch r.kind {
		case ruleRequired:
			if fv.IsZero() {
				fail("is required")
				return false
			}
			continue
		case ruleOmitEmpty:
			if fv.IsZero() {
				return ok
			}
			continue
		}
		v := fv
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				continue
			}
			v = v.Elem()
		}
		switch r.kind {
		case ruleEmail:
			if v.Kind() == reflect.String && !isEmail(v.String()) {
				fail("must be a valid email")
			}
		case ruleNumeric:
			if v.Kind() == reflect.String && !allBytes(v.String(), isDigit) {
				fail("must be numeric")
			}
		case ruleAlpha:
			if v.Kind() == reflect.String && !allBytes(v.String(), isLetter) {
				fail("must contain only letters")
			}
		case ruleAlphaNum:
			if v.Kind() == reflect.String && !allBytes(v.String(), func(b byte) bool { return isLetter(b) || isDigit(b) }) {
				fail("must contain only letters and digits")
			}
		case ruleURL:
			if v.Kind() == reflect.String && !isHTTPURL(v.String()) {
				fail("must be a valid http or https URL")
			}
		case ruleUUID:
			if v.Kind() == reflect.String && !isUUID(v.String()) {
				fail("must be a valid UUID")
			}
		case ruleMin, ruleMax, ruleLen:
			checkSize(r, v, fail)
		case ruleGT, ruleGTE, ruleLT, ruleLTE:
			if n, isNum := number(v); isNum && !compare(r.kind, n, r.n) {
				fail("must be %s %s", compareOps[r.kind], r.text)
			}
		case ruleOneOf:
			if !oneOf(v, r.set) {
				fail("must be one of [%s]", strings.Join(r.set, " "))
			}
		}
	}
	return ok
}

func checkSize(r rule, v reflect.Value, fail func(string, ...any)) {
	var size float64
	unit := ""
	switch v.Kind() {
	case reflect.String:
		size, unit = float64(utf8.RuneCountInString(v.String())), "characters"
	case reflect.Slice, reflect.Array, reflect.Map:
		size, unit = float64(v.Len()), "items"
	default:
		n, isNum := number(v)
		if !isNum {
			return
		}
		switch {
		case r.kind == ruleMin && !(n >= r.n):
			fail("must be >= %s", r.text)
		case r.kind == ruleMax && !(n <= r.n):
			fail("must be <= %s", r.text)
		case r.kind == ruleLen && n != r.n:
			fail("must be %s", r.text)
		}
		return
	}
	switch {
	case r.kind == ruleMin && size < r.n:
		if unit == "items" {
			fail("must have at least %s items", r.text)
		} else {
			fail("must be at least %s characters", r.text)
		}
	case r.kind == ruleMax && size > r.n:
		if unit == "items" {
			fail("must have at most %s items", r.text)
		} else {
			fail("must be at most %s characters", r.text)
		}
	case r.kind == ruleLen && size != r.n:
		fail("must be exactly %s %s", r.text, unit)
	}
}

func number(v reflect.Value) (float64, bool) {
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(v.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return float64(v.Uint()), true
	case reflect.Float32:
		// The digits as they are written: float64(float32(0.1)) is above 0.1.
		n, err := strconv.ParseFloat(strconv.FormatFloat(v.Float(), 'g', -1, 32), 64)
		return n, err == nil
	case reflect.Float64:
		return v.Float(), true
	}
	return 0, false
}

func compare(k ruleKind, a, b float64) bool {
	switch k {
	case ruleGT:
		return a > b
	case ruleGTE:
		return a >= b
	case ruleLT:
		return a < b
	default:
		return a <= b
	}
}

func oneOf(v reflect.Value, set []string) bool {
	var s string
	switch v.Kind() {
	case reflect.String:
		s = v.String()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		s = strconv.FormatInt(v.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		s = strconv.FormatUint(v.Uint(), 10)
	default:
		return true
	}
	for _, x := range set {
		if s == x {
			return true
		}
	}
	return false
}

func isEmail(s string) bool {
	if s == "" {
		return true
	}
	if len(s) > 254 {
		return false
	}
	local, domain, ok := strings.Cut(s, "@")
	if !ok || local == "" || !allBytes(local, isEmailLocal) {
		return false
	}
	labels := 0
	for label := range strings.SplitSeq(domain, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' || !allBytes(label, isDomainByte) {
			return false
		}
		labels++
	}
	return labels > 1
}

func isEmailLocal(c byte) bool {
	return isLetter(c) || isDigit(c) || strings.IndexByte(".!#$%&'*+/=?^_`{|}~-", c) >= 0
}

func isDomainByte(c byte) bool { return isLetter(c) || isDigit(c) || c == '-' }

func isHTTPURL(s string) bool {
	if s == "" {
		return true
	}
	if strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func isUUID(s string) bool {
	if s == "" {
		return true
	}
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !isDigit(c) && (c|0x20 < 'a' || c|0x20 > 'f') {
			return false
		}
	}
	return true
}

func allBytes(s string, ok func(byte) bool) bool {
	for i := 0; i < len(s); i++ {
		if !ok(s[i]) {
			return false
		}
	}
	return true
}

func isDigit(b byte) bool  { return b >= '0' && b <= '9' }
func isLetter(b byte) bool { return b|0x20 >= 'a' && b|0x20 <= 'z' }
