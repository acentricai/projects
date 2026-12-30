// Command types writes web/src/api/generated.ts from core/api. A test fails when
// the file is out of date.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/acentricai/projects/core/api"
)

const target = "web/src/api/generated.ts"

func main() {
	text, err := generate("core/api", api.Routes)
	if err == nil {
		err = os.WriteFile(target, []byte(text), 0644)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "types:", err)
		os.Exit(1)
	}
}

type generator struct {
	fset   *token.FileSet
	types  []*ast.TypeSpec
	docs   map[*ast.TypeSpec]string
	values map[string][]string // The constants of each string type.
	known  map[string]bool
	out    strings.Builder
}

// generate describes the browser routes and the exported types in dir, except those
// in route.go and those that only other routes use. It refuses what it cannot
// describe exactly.
func generate(dir string, routes []api.Route) (string, error) {
	g := &generator{fset: token.NewFileSet(), docs: map[*ast.TypeSpec]string{}, values: map[string][]string{}, known: map[string]bool{}}
	if err := g.read(dir); err != nil {
		return "", err
	}
	g.out.WriteString("// Made by `make types` from core/api. Do not edit.\n")
	browser, others := map[string]bool{}, map[string]bool{}
	for _, r := range routes {
		into := others
		if r.For == api.Browser {
			into = browser
		}
		for _, v := range []any{r.Request, r.Response, r.Events} {
			if v != nil {
				g.reach(strings.TrimSuffix(nameOf(reflect.TypeOf(v)), "[]"), into)
			}
		}
	}
	for _, t := range g.types {
		if others[t.Name.Name] && !browser[t.Name.Name] {
			continue
		}
		if err := g.declare(t); err != nil {
			return "", fmt.Errorf("%s: %s: %w", g.fset.Position(t.Pos()), t.Name.Name, err)
		}
	}
	g.routes(routes)
	return g.out.String(), nil
}

func (g *generator) read(dir string) error {
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return err
	}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") || filepath.Base(name) == "route.go" {
			continue
		}
		f, err := parser.ParseFile(g.fset, name, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, d := range f.Decls {
			d, ok := d.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					if s.Name.IsExported() {
						g.types = append(g.types, s)
						g.known[s.Name.Name] = true
						g.docs[s] = d.Doc.Text()
					}
				case *ast.ValueSpec:
					if t, ok := s.Type.(*ast.Ident); ok && d.Tok == token.CONST {
						for _, v := range s.Values {
							if v, ok := v.(*ast.BasicLit); ok && v.Kind == token.STRING {
								text, _ := strconv.Unquote(v.Value)
								g.values[t.Name] = append(g.values[t.Name], strconv.Quote(text))
							}
						}
					}
				}
			}
		}
	}
	slices.SortFunc(g.types, func(a, b *ast.TypeSpec) int { return strings.Compare(a.Name.Name, b.Name.Name) })
	return nil
}

// reach adds the type and every type that it is made of.
func (g *generator) reach(name string, into map[string]bool) {
	i := slices.IndexFunc(g.types, func(t *ast.TypeSpec) bool { return t.Name.Name == name })
	if i < 0 || into[name] {
		return
	}
	into[name] = true
	var visit func(ast.Node) bool
	visit = func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Field: // Its name is not a type.
			if n.Tag == nil || !strings.Contains(n.Tag.Value, `json:"-"`) {
				ast.Inspect(n.Type, visit)
			}
			return false
		case *ast.SelectorExpr: // Of another package.
			return false
		case *ast.Ident:
			g.reach(n.Name, into)
		}
		return true
	}
	ast.Inspect(g.types[i].Type, visit)
}

func (g *generator) comment(indent, text string) {
	if text = strings.TrimSpace(text); text == "" {
		return
	}
	lines := strings.Split(text, "\n")
	if len(lines) == 1 {
		fmt.Fprintf(&g.out, "%s/** %s */\n", indent, text)
		return
	}
	fmt.Fprintf(&g.out, "%s/**\n", indent)
	for _, l := range lines {
		fmt.Fprintln(&g.out, strings.TrimRight(indent+" * "+l, " "))
	}
	fmt.Fprintf(&g.out, "%s */\n", indent)
}

func (g *generator) declare(t *ast.TypeSpec) error {
	name := t.Name.Name
	g.out.WriteByte('\n')
	g.comment("", g.docs[t])
	if name == "Upload" {
		g.out.WriteString("export type Upload = Blob;\n")
		return nil
	}
	s, ok := t.Type.(*ast.StructType)
	if !ok {
		ts, err := g.typeOf(t.Type)
		if err != nil {
			return err
		}
		if values := g.values[name]; len(values) > 0 {
			ts = strings.Join(values, " | ")
		}
		fmt.Fprintf(&g.out, "export type %s = %s;\n", name, ts)
		return nil
	}
	fmt.Fprintf(&g.out, "export interface %s {\n", name)
	for _, f := range s.Fields.List {
		if len(f.Names) != 1 || f.Tag == nil {
			return fmt.Errorf("every field needs a name and a JSON name of its own")
		}
		tag, _ := strconv.Unquote(f.Tag.Value)
		field, options, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
		if field == "" {
			return fmt.Errorf("%s has no JSON name", f.Names[0].Name)
		}
		if field == "-" {
			continue
		}
		optional := ""
		if strings.Contains(options, "omitempty") || strings.Contains(options, "omitzero") {
			optional = "?"
		}
		typ := f.Type
		if p, ok := typ.(*ast.StarExpr); ok && optional != "" {
			typ = p.X // Left out instead of null.
		}
		ts, err := g.typeOf(typ)
		if err != nil {
			return fmt.Errorf("%s: %w", field, err)
		}
		g.comment("  ", f.Doc.Text()+f.Comment.Text())
		fmt.Fprintf(&g.out, "  %s%s: %s;\n", field, optional, ts)
	}
	g.out.WriteString("}\n")
	return nil
}

func (g *generator) typeOf(t ast.Expr) (string, error) {
	switch t := t.(type) {
	case *ast.Ident:
		switch t.Name {
		case "string", "bool":
			return map[string]string{"string": "string", "bool": "boolean"}[t.Name], nil
		case "int", "int32", "int64", "uint16", "uint32", "float64":
			return "number", nil
		case "any":
			return "unknown", nil
		}
		if g.known[t.Name] {
			return t.Name, nil
		}
	case *ast.SelectorExpr:
		pkg, _ := t.X.(*ast.Ident)
		switch full := pkg.Name + "." + t.Sel.Name; {
		case full == "time.Time", pkg.Name == "id":
			return "string", nil
		case full == "json.RawMessage":
			return "unknown", nil
		}
	case *ast.StarExpr:
		ts, err := g.typeOf(t.X)
		return ts + " | null", err
	case *ast.ArrayType:
		if e, ok := t.Elt.(*ast.Ident); ok && e.Name == "byte" {
			return "string", nil // Base64.
		}
		ts, err := g.typeOf(t.Elt)
		if strings.Contains(ts, " ") {
			ts = "(" + ts + ")"
		}
		return ts + "[]", err
	case *ast.MapType:
		if key, err := g.typeOf(t.Key); err == nil && key == "string" {
			ts, err := g.typeOf(t.Value)
			return "Record<string, " + ts + ">", err
		}
	}
	return "", fmt.Errorf("a type that dev/types does not know: %T at %s", t, g.fset.Position(t.Pos()))
}

func (g *generator) routes(routes []api.Route) {
	g.out.WriteString("\n/** Every route that a browser may call. */\nexport interface Routes {\n")
	routes = slices.Clone(routes)
	slices.SortFunc(routes, func(a, b api.Route) int { return strings.Compare(a.Path+a.Method, b.Path+b.Method) })
	for _, r := range routes {
		if r.For != api.Browser {
			continue
		}
		fmt.Fprintf(&g.out, "  %q: { key: %t", r.Pattern(), r.Key)
		for _, part := range []struct {
			name  string
			value any
		}{{"request", r.Request}, {"response", r.Response}, {"events", r.Events}} {
			if part.value != nil {
				fmt.Fprintf(&g.out, "; %s: %s", part.name, nameOf(reflect.TypeOf(part.value)))
			}
		}
		g.out.WriteString(" };\n")
	}
	g.out.WriteString("}\n")
}

func nameOf(t reflect.Type) string {
	if t.Kind() == reflect.Slice {
		return nameOf(t.Elem()) + "[]"
	}
	return t.Name()
}
