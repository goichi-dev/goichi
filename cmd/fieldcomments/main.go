// Command fieldcomments writes the comments beside struct fields into a Go
// file, where goichi's API reference finds them: a compiled program no longer
// has its comments. Run it from the module it is for:
//
//	go run github.com/goichi-dev/goichi/cmd/fieldcomments -o apidocs/fields.go
//
// and give the function it writes to the docs:
//
//	goichi.DocsConfig{Auto: true, DescribeFields: []func(reflect.Type, reflect.StructField) string{
//		apidocs.FieldComments,
//	}}
//
// It reads every folder of the module, or those named after the flags, except
// tests, vendor, testdata, other modules and generated files. With -check it writes
// nothing and fails when the file is not what it would write, for CI.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// notes are the words that open a comment for the team, which no reader of an
// API reference is meant to see.
var notes = []string{"TODO", "FIXME", "XXX", "HACK", "BUG", "nolint"}

type reader struct {
	module string
	root   string
	texts  map[string]string
	unsure map[string]bool
}

func main() {
	log.SetFlags(0)
	log.SetPrefix("fieldcomments: ")
	out := flag.String("o", "", "the Go file to write")
	check := flag.Bool("check", false, "write nothing, and fail when the file is out of date")
	flag.Parse()
	if *out == "" {
		log.Fatal("-o names the Go file to write, such as -o apidocs/fields.go")
	}
	src, err := generate(*out, flag.Args())
	if err != nil {
		log.Fatal(err)
	}
	if *check {
		have, err := os.ReadFile(*out)
		if err != nil {
			log.Fatal(err)
		}
		if !bytes.Equal(bytes.ReplaceAll(have, []byte("\r\n"), []byte("\n")), src) {
			log.Fatalf("%s is out of date: run this command without -check", *out)
		}
		return
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(*out, src, 0o644); err != nil {
		log.Fatal(err)
	}
}

func generate(out string, dirs []string) ([]byte, error) {
	r := &reader{texts: map[string]string{}, unsure: map[string]bool{}}
	if err := r.findModule(); err != nil {
		return nil, err
	}
	if len(dirs) == 0 {
		dirs = []string{r.root}
	}
	for _, dir := range dirs {
		dir = strings.TrimSuffix(strings.TrimSuffix(filepath.ToSlash(dir), "..."), "/")
		if dir == "" {
			dir = "."
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return nil, err
		}
		if err := r.walk(abs); err != nil {
			return nil, err
		}
	}
	name, err := packageName(out)
	if err != nil {
		return nil, err
	}
	return r.source(name)
}

func (r *reader) findModule() error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	for {
		b, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil {
			for line := range strings.Lines(string(b)) {
				f := strings.Fields(line)
				if len(f) >= 2 && f[0] == "module" {
					r.root = dir
					if r.module, err = strconv.Unquote(f[1]); err != nil {
						r.module = f[1]
					}
					return nil
				}
			}
			return fmt.Errorf("%s names no module", filepath.Join(dir, "go.mod"))
		}
		up := filepath.Dir(dir)
		if up == dir {
			return errors.New("run it inside a Go module")
		}
		dir = up
	}
}

func (r *reader) walk(dir string) error {
	rel, err := filepath.Rel(r.root, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%s is outside of the module in %s", dir, r.root)
	}
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil && dir != r.root {
		return fmt.Errorf("%s is another module: run the command there", dir)
	}
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			if strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") {
				return r.file(p)
			}
			return nil
		}
		if p == r.root {
			return nil
		}
		name := d.Name()
		if p != dir && (name == "vendor" || name == "testdata" || name[0] == '.' || name[0] == '_') {
			return filepath.SkipDir
		}
		if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
			return filepath.SkipDir
		}
		return nil
	})
}

func (r *reader) file(name string) error {
	f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return err
	}
	if ast.IsGenerated(f) {
		return nil
	}
	rel, err := filepath.Rel(r.root, filepath.Dir(name))
	if err != nil {
		return err
	}
	r.types(f, path.Join(r.module, filepath.ToSlash(rel)))
	if f.Name.Name == "main" {
		r.types(f, "main")
	}
	return nil
}

// types reads the structs of a file under the path reflection has for its
// package. A package main has two: its own in a test, and "main" in a program.
func (r *reader) types(f *ast.File, pkg string) {
	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok {
			r.local(pkg, fn)
			continue
		}
		for _, spec := range decl.(*ast.GenDecl).Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}
			if st, ok := ts.Type.(*ast.StructType); ok {
				r.fields(pkg+"."+ts.Name.Name, st)
			}
		}
	}
}

// local keeps the types declared inside a function out: reflection gives them
// the name a type of the package may have too.
func (r *reader) local(pkg string, fn *ast.FuncDecl) {
	ast.Inspect(fn, func(n ast.Node) bool {
		if ts, ok := n.(*ast.TypeSpec); ok {
			if st, ok := ts.Type.(*ast.StructType); ok {
				for _, f := range st.Fields.List {
					for _, name := range f.Names {
						r.unsure[pkg+"."+ts.Name.Name+"."+name.Name] = true
					}
				}
			}
		}
		return true
	})
}

func (r *reader) fields(owner string, st *ast.StructType) {
	for _, f := range st.Fields.List {
		text := comment(f)
		names := make([]string, 0, len(f.Names))
		for _, n := range f.Names {
			names = append(names, n.Name)
		}
		if len(names) == 0 {
			names = append(names, embedded(f.Type))
		}
		if f.Tag != nil {
			if tag, err := strconv.Unquote(f.Tag.Value); err == nil && hidden(reflect.StructTag(tag)) {
				continue
			}
		}
		for _, name := range names {
			if !ast.IsExported(name) {
				continue
			}
			key := owner + "." + name
			if have, ok := r.texts[key]; ok && have != text {
				r.unsure[key] = true
			}
			r.texts[key] = text
		}
	}
}

// hidden reports whether no request and no answer shows a field with tag.
func hidden(tag reflect.StructTag) bool {
	if tag.Get("json") != "-" {
		return false
	}
	for _, k := range [...]string{"query", "param", "header", "form"} {
		if tag.Get(k) != "" {
			return false
		}
	}
	return true
}

func embedded(t ast.Expr) string {
	for {
		switch e := t.(type) {
		case *ast.StarExpr:
			t = e.X
		case *ast.SelectorExpr:
			return e.Sel.Name
		case *ast.IndexExpr:
			t = e.X
		case *ast.IndexListExpr:
			t = e.X
		case *ast.Ident:
			return e.Name
		default:
			return ""
		}
	}
}

// comment is the text above a field, or else the text after it on its line.
func comment(f *ast.Field) string {
	for _, c := range [...]*ast.CommentGroup{f.Doc, f.Comment} {
		text := strings.TrimSpace(c.Text())
		if text == "" || slices.ContainsFunc(notes, func(n string) bool { return strings.HasPrefix(text, n) }) {
			continue
		}
		return text
	}
	return ""
}

func packageName(out string) (string, error) {
	abs, err := filepath.Abs(out)
	if err != nil {
		return "", err
	}
	files, err := filepath.Glob(filepath.Join(filepath.Dir(abs), "*.go"))
	if err != nil {
		return "", err
	}
	for _, p := range files {
		if strings.HasSuffix(p, "_test.go") || p == abs {
			continue
		}
		if f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.PackageClauseOnly); err == nil {
			return f.Name.Name, nil
		}
	}
	name := filepath.Base(filepath.Dir(abs))
	if !token.IsIdentifier(name) {
		return "", fmt.Errorf("the folder %q is no package name: put the file in another one", name)
	}
	return name, nil
}

func (r *reader) source(pkg string) ([]byte, error) {
	var b bytes.Buffer
	fmt.Fprintf(&b, `// Code generated by fieldcomments; DO NOT EDIT.

package %s

import (
	"reflect"
	"strings"
)

var fieldComments = map[string]string{
`, pkg)
	keys := make([]string, 0, len(r.texts))
	for k, text := range r.texts {
		if text != "" && !r.unsure[k] {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "\t%q: %s,\n", k, strconv.Quote(r.texts[k]))
	}
	b.WriteString(`}

// FieldComments is the comment beside field in the source, for DescribeFields of
// goichi's DocsConfig.
func FieldComments(owner reflect.Type, field reflect.StructField) string {
	name, _, _ := strings.Cut(owner.Name(), "[")
	return fieldComments[owner.PkgPath()+"."+name+"."+field.Name]
}
`)
	return format.Source(b.Bytes())
}
