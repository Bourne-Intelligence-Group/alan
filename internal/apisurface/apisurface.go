// Package apisurface records the public shape of a package's exported types,
// resolved through aliases of internal types. apidiff and go doc stop at an
// alias, so a field or method changed behind one is invisible to them. The
// tests of runtime and author render that shape and compare it with a
// reviewed golden file.
package apisurface

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
)

// Render lists each named type as "pkg.Name = type", then the exported fields
// and methods of every type of this module reachable from them, recursively.
func Render(pkg string, types map[string]reflect.Type) string {
	var out strings.Builder
	seen := map[reflect.Type]bool{}
	var queue []reflect.Type
	visit := func(typ reflect.Type) {
		// Reach named types of this module through pointers and containers.
		for typ.Name() == "" {
			switch typ.Kind() {
			case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Chan:
				typ = typ.Elem()
			case reflect.Map:
				if key := typ.Key(); strings.Contains(key.PkgPath(), "Bourne-Intelligence-Group/alan") && !seen[key] {
					seen[key] = true
					queue = append(queue, key)
				}
				typ = typ.Elem()
			default:
				return
			}
		}
		if strings.Contains(typ.PkgPath(), "Bourne-Intelligence-Group/alan") && !seen[typ] {
			seen[typ] = true
			queue = append(queue, typ)
		}
	}
	names := make([]string, 0, len(types))
	for name := range types {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Fprintf(&out, "%s.%s = %s\n", pkg, name, types[name])
		visit(types[name])
	}
	out.WriteString("\n")
	var blocks []string
	for len(queue) > 0 {
		typ := queue[0]
		queue = queue[1:]
		var b strings.Builder
		fmt.Fprintf(&b, "%s: %s\n", typ, typ.Kind())
		switch typ.Kind() {
		case reflect.Struct:
			for i := range typ.NumField() {
				f := typ.Field(i)
				if !f.IsExported() {
					continue
				}
				tag := ""
				if f.Tag != "" {
					tag = " `" + string(f.Tag) + "`"
				}
				embedded := ""
				if f.Anonymous {
					embedded = " (embedded)"
				}
				fmt.Fprintf(&b, "\tfield %s %s%s%s\n", f.Name, f.Type, tag, embedded)
				visit(f.Type)
			}
		case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map, reflect.Chan:
			visit(typ.Elem())
			if typ.Kind() == reflect.Map {
				visit(typ.Key())
			}
			fmt.Fprintf(&b, "\tunderlying %s\n", typ.Kind())
		case reflect.Interface:
			// Methods are listed below.
		}
		methods := func(typ reflect.Type, receiver string) {
			for i := range typ.NumMethod() {
				m := typ.Method(i)
				signature := m.Type.String()
				if typ.Kind() != reflect.Interface {
					// Drop the receiver, which reflect reports as the first input.
					in := make([]string, 0, m.Type.NumIn())
					for j := 1; j < m.Type.NumIn(); j++ {
						in = append(in, m.Type.In(j).String())
					}
					outs := make([]string, 0, m.Type.NumOut())
					for j := range m.Type.NumOut() {
						outs = append(outs, m.Type.Out(j).String())
					}
					signature = "func(" + strings.Join(in, ", ") + ") (" + strings.Join(outs, ", ") + ")"
				}
				fmt.Fprintf(&b, "\tmethod %s%s %s\n", receiver, m.Name, signature)
				for j := range m.Type.NumIn() {
					visit(m.Type.In(j))
				}
				for j := range m.Type.NumOut() {
					visit(m.Type.Out(j))
				}
			}
		}
		if typ.Kind() == reflect.Interface {
			methods(typ, "")
		} else {
			methods(reflect.PointerTo(typ), "(*) ")
		}
		blocks = append(blocks, b.String())
	}
	sort.Strings(blocks)
	out.WriteString(strings.Join(blocks, "\n"))
	return out.String()
}

// Diff reports the first line where got differs from want.
func Diff(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(w) || i < len(g); i++ {
		var a, b string
		if i < len(w) {
			a = w[i]
		}
		if i < len(g) {
			b = g[i]
		}
		if a != b {
			return fmt.Sprintf("first difference at line %d:\n- %s\n+ %s", i+1, a, b)
		}
	}
	return ""
}

// Declared lists the exported type names declared in the non-test Go files of
// dir, so a new one cannot be added without registering it. With aliasesOnly it
// lists only alias declarations (type T = U).
func Declared(dir string, aliasesOnly bool) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, err
	}
	var names []string
	fset := token.NewFileSet()
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, decl := range parsed.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				spec := spec.(*ast.TypeSpec)
				if aliasesOnly && !spec.Assign.IsValid() {
					continue
				}
				if name := spec.Name; name.IsExported() {
					names = append(names, name.Name)
				}
			}
		}
	}
	sort.Strings(names)
	return names, nil
}
