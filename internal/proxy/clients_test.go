package proxy_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestEveryClientGoesThroughTheProxy fails when code outside this package
// sends requests on a transport proxy.Transport did not build: Go's default
// transport, the package-level client functions, an http.Client without a
// Transport, or an http.Transport of its own. Such a client reads the proxy
// variables as Go does, not as D-093 says.
func TestEveryClientGoesThroughTheProxy(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatal(err)
	}
	self := filepath.Join(root, "internal", "proxy")
	fset := token.NewFileSet()
	checked := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == self || d.Name() == "node_modules" || d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".") && path != root {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		checked++
		for _, bad := range bypasses(f) {
			rel, _ := filepath.Rel(root, fset.File(bad.Pos()).Name())
			t.Errorf("%s:%d: %s; build the transport with proxy.Transport", filepath.ToSlash(rel), fset.Position(bad.Pos()).Line, describe(bad))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 50 {
		t.Fatalf("checked only %d files under %s", checked, root)
	}
}

// bypasses are the expressions of f that send requests on a transport of
// their own choosing.
func bypasses(f *ast.File) []ast.Node {
	name := ""
	for _, imp := range f.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); p == "net/http" {
			name = "http"
			if imp.Name != nil {
				name = imp.Name.Name
			}
		}
	}
	if name == "" {
		return nil
	}
	isHTTP := func(e ast.Expr, sel ...string) bool {
		s, ok := e.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		id, ok := s.X.(*ast.Ident)
		if !ok || id.Name != name {
			return false
		}
		for _, n := range sel {
			if s.Sel.Name == n {
				return true
			}
		}
		return false
	}
	var out []ast.Node
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if isHTTP(n, "DefaultTransport", "DefaultClient", "Get", "Head", "Post", "PostForm") {
				out = append(out, n)
			}
		case *ast.CompositeLit:
			switch {
			case isHTTP(n.Type, "Transport"):
				out = append(out, n)
			case isHTTP(n.Type, "Client"):
				set := false
				for _, el := range n.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Transport" {
							set = true
						}
					}
				}
				if !set {
					out = append(out, n)
				}
			}
		}
		return true
	})
	return out
}

func describe(n ast.Node) string {
	switch n := n.(type) {
	case *ast.SelectorExpr:
		return "uses http." + n.Sel.Name
	case *ast.CompositeLit:
		if s, ok := n.Type.(*ast.SelectorExpr); ok && s.Sel.Name == "Client" {
			return "an http.Client without a Transport uses http.DefaultTransport"
		}
		return "builds an http.Transport of its own"
	}
	return "sends requests around proxy.Transport"
}
