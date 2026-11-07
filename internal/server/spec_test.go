package server

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/openapitest"
	apispec "kigumi.sadman.xyz/kigumi/spec"
)

// coreDoc is core's own OpenAPI document. Every response the tests get from
// an endpoint it documents is checked against it, so a handler and its
// documentation cannot drift apart unnoticed.
var coreDoc = func() *openapitest.Doc {
	b, err := apispec.FS.ReadFile("core/openapi.yml")
	if err != nil {
		panic(err)
	}
	return openapitest.MustParse(b)
}()

var specChecks struct {
	sync.Mutex
	errs map[string]bool
	hit  map[string]bool
}

// checkSpec records whether a response core answered itself matches core's
// document. Capability calls (/_kigumi/cap) carry the provider's answer and
// are checked against the capability contracts by the providers' own tests.
func checkSpec(method, path string, rec *httptest.ResponseRecorder) {
	if !strings.HasPrefix(path, "/_kigumi/") || strings.HasPrefix(path, pluginCapPrefix+"/") {
		return
	}
	op, ok := coreDoc.Find(method, path)
	if !ok {
		return // undocumented: TestRoutesDocumented decides whether that is allowed
	}
	err := coreDoc.CheckResponse(method, path, rec.Code, rec.Header().Get("Content-Type"), rec.Body.Bytes())
	specChecks.Lock()
	defer specChecks.Unlock()
	if specChecks.errs == nil {
		specChecks.errs, specChecks.hit = map[string]bool{}, map[string]bool{}
	}
	specChecks.hit[op.Method+" "+op.Path] = true
	if err != nil {
		specChecks.errs[err.Error()] = true
	}
}

func TestMain(m *testing.M) {
	code := m.Run()
	if code == 0 && !testing.Short() && runAll() {
		var bad []string
		for e := range specChecks.errs {
			bad = append(bad, e)
		}
		for _, op := range coreDoc.Ops() {
			if !specChecks.hit[op.Method+" "+op.Path] {
				bad = append(bad, op.Method+" "+op.Path+": documented but no test calls it")
			}
		}
		if len(bad) > 0 {
			sort.Strings(bad)
			fmt.Fprintln(os.Stderr, "responses that do not match spec/core/openapi.yml:")
			for _, e := range bad {
				fmt.Fprintln(os.Stderr, "  "+e)
			}
			code = 1
		}
	}
	os.Exit(code)
}

// runAll reports whether the whole package ran, not a -run selection, so the
// "no test calls it" check is meaningful.
func runAll() bool {
	for _, a := range os.Args[1:] {
		if strings.HasPrefix(a, "-test.run") || strings.HasPrefix(a, "-test.skip") {
			return false
		}
	}
	return true
}

// undocumentedRoutes are the /_kigumi routes core serves that core's own
// document leaves to others, with why.
var undocumentedRoutes = map[string]string{
	pluginCapPrefix: "capability calls: documented by each capability's contract in spec/capabilities",
	"/_kigumi":      "catch-all answering 404 for unknown /_kigumi paths",
}

// TestRoutesDocumented reads the paths route matches from its source and
// checks each /_kigumi one is in core's document (or listed above), so a new
// endpoint cannot ship undocumented.
func TestRoutesDocumented(t *testing.T) {
	routes := routePaths(t)
	if len(routes) < 10 {
		t.Fatalf("found only %d route paths in route(): %q", len(routes), routes)
	}
	for _, r := range routes {
		if !strings.HasPrefix(r, "/_kigumi") {
			continue
		}
		if _, ok := undocumentedRoutes[r]; ok {
			continue
		}
		documented := false
		for _, op := range coreDoc.Ops() {
			if op.Path == r || strings.HasPrefix(op.Path, strings.TrimSuffix(r, "/")+"/") {
				documented = true
			}
		}
		if !documented {
			t.Errorf("route %s is not in spec/core/openapi.yml", r)
		}
	}
}

// routePaths returns the string paths route compares the request path with
// (p == "...", strings.HasPrefix(p, ...)), resolving the package's constants.
func routePaths(t *testing.T) []string {
	t.Helper()
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	consts := map[string]string{}
	var route *ast.FuncDecl
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				if d.Tok != token.CONST {
					continue
				}
				for _, sp := range d.Specs {
					vs := sp.(*ast.ValueSpec)
					for i, n := range vs.Names {
						if i < len(vs.Values) {
							if s, ok := stringValue(vs.Values[i], consts); ok {
								consts[n.Name] = s
							}
						}
					}
				}
			case *ast.FuncDecl:
				if d.Name.Name == "route" && d.Recv != nil {
					route = d
				}
			}
		}
	}
	if route == nil {
		t.Fatal("no route method found")
	}
	seen := map[string]bool{}
	ast.Inspect(route.Body, func(n ast.Node) bool {
		var arg ast.Expr
		switch n := n.(type) {
		case *ast.BinaryExpr:
			if id, ok := n.X.(*ast.Ident); ok && id.Name == "p" && n.Op == token.EQL {
				arg = n.Y
			}
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "HasPrefix" && len(n.Args) == 2 {
				if id, ok := n.Args[0].(*ast.Ident); ok && id.Name == "p" {
					arg = n.Args[1]
				}
			}
		}
		if arg != nil {
			if s, ok := stringValue(arg, consts); ok {
				seen[strings.TrimSuffix(s, "/")] = true
			}
		}
		return true
	})
	var out []string
	for s := range seen {
		if s != "" {
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// stringValue evaluates a string literal, a constant or a concatenation of
// them.
func stringValue(e ast.Expr, consts map[string]string) (string, bool) {
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind == token.STRING {
			s, err := strconv.Unquote(e.Value)
			return s, err == nil
		}
	case *ast.Ident:
		s, ok := consts[e.Name]
		return s, ok
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			a, ok1 := stringValue(e.X, consts)
			b, ok2 := stringValue(e.Y, consts)
			return a + b, ok1 && ok2
		}
	}
	return "", false
}
