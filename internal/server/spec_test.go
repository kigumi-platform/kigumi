package server

import (
	"fmt"
	"net/http/httptest"
	"os"
	"sort"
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

// TestRoutesDocumented checks the route table against core's document both
// ways: each route is documented or says why not, and each documented
// operation has its route, so neither can change without the other.
func TestRoutesDocumented(t *testing.T) {
	routed := map[string]bool{}
	for _, rt := range (&server{}).routes() {
		method, path, ok := strings.Cut(rt.pattern, " ")
		if !ok {
			method, path = "", rt.pattern
		}
		if rt.undocumented != "" {
			if coreDoc.Covers(path) {
				t.Errorf("route %s is marked undocumented but spec/core/openapi.yml has it", rt.pattern)
			}
			continue
		}
		op, found := coreDoc.Find(method, path)
		if method == "" || !found || op.Path != path {
			t.Errorf("route %s is not in spec/core/openapi.yml", rt.pattern)
			continue
		}
		routed[op.Method+" "+op.Path] = true
	}
	for _, op := range coreDoc.Ops() {
		if !routed[op.Method+" "+op.Path] {
			t.Errorf("%s %s is documented but core has no route for it", op.Method, op.Path)
		}
	}
}
