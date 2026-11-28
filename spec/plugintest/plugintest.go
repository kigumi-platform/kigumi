// Package plugintest checks a plugin against its contracts in its own tests:
// the plugin protocol, the contract of each capability it provides and its
// own API document. Every response the tests get through Handler is checked;
// at the end of the run Main fails the package on
//
//   - a response to a documented operation that the document does not allow;
//   - a response under a document's paths that no operation documents (other
//     than 404 and 405): an endpoint served but undocumented;
//   - a documented operation no test called;
//   - an answer under /api other than 404 and 405 when no API document
//     covers it: a plugin's own API must be documented;
//   - an API document that falls short of openapitest's Lint;
//   - a permission in a manifest a test fetched whose verb, its last
//     segment, is not one of spec.PermissionVerbs;
//   - a metric a test fetched from /_kigumi/metrics that is not the
//     plugin's to serve (see spec/metrics), or its own names without a
//     telemetry.metrics.prefix in the manifest, which a plugin run under
//     another name needs to keep them;
//   - with Config, an option of the manifest's configSchema that the README
//     does not document, or a documented one the schema does not have, or an
//     option at any depth without a description.
//
// Use it from TestMain, and send every test request through Handler:
//
//	var contracts = plugintest.New(testToken).Provides("permission.v1").API("/permissions", openapiDoc)
//
//	func TestMain(m *testing.M) { os.Exit(contracts.Main(m)) }
//
//	contracts.Handler(srv).ServeHTTP(rec, req)
package plugintest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	pathpkg "path"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec"
	"kigumi.sadman.xyz/kigumi/spec/contract"
	specmetrics "kigumi.sadman.xyz/kigumi/spec/metrics"
	"kigumi.sadman.xyz/kigumi/spec/openapitest"
)

// Suite is the set of documents a plugin is tested against.
type Suite struct {
	token    string
	checker  *contract.Checker
	provides []string
	api      *contract.API // nil until API is called
	readme   string        // set by Config

	mu       sync.Mutex
	errs     map[string]bool
	manifest []byte          // the last manifest a test fetched
	metrics  map[string]bool // the metric names tests fetched
}

// New returns a suite with the plugin protocol. token is the plugin token the
// tests send; requests without it are left out, since a plugin answers them
// 401 before any document applies.
func New(token string) *Suite {
	return &Suite{token: token, checker: contract.New(), errs: map[string]bool{}, metrics: map[string]bool{}}
}

// Provides names the capabilities the plugin provides, whose operations its
// tests must all call.
func (s *Suite) Provides(capabilities ...string) *Suite {
	for _, c := range capabilities {
		if s.checker.Contract(c) == nil {
			panic("no contract for " + c)
		}
	}
	s.provides = append(s.provides, capabilities...)
	return s
}

// API adds the plugin's own API document, whose paths are relative to
// /api<mount>. mount is the default; a request's X-Forwarded-Prefix overrides
// it, as it does for the plugin. skip lists relative paths served but
// deliberately left out, such as the document itself.
func (s *Suite) API(mount string, doc []byte, skip ...string) *Suite {
	d, err := openapitest.Parse(doc)
	if err != nil {
		panic(fmt.Sprintf("API document: %v", err))
	}
	s.api = &contract.API{Mount: mount, Doc: d, Skip: skip}
	return s
}

// Config has Main check the plugin's README against the configSchema of the
// manifest its tests fetch: the README's "## Configuration" section must
// name, in backticks, every option to two levels (`refresh`,
// `entityPage.layouts`), and each row of its tables must name an option the
// schema has. Deeper options can be documented elsewhere, but every option,
// at any depth, needs a description in the schema.
func (s *Suite) Config(readme string) *Suite {
	s.readme = readme
	return s
}

// Handler wraps the plugin's handler so every response it writes is checked.
func (s *Suite) Handler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t := &tee{ResponseWriter: w}
		h.ServeHTTP(t, r)
		if t.code == 0 {
			t.code = http.StatusOK
		}
		s.check(r, t.code, w.Header().Get("Content-Type"), t.body.Bytes())
	})
}

// tee passes a response through and keeps a copy of its status and body.
type tee struct {
	http.ResponseWriter
	code int
	body bytes.Buffer
}

func (t *tee) WriteHeader(code int) {
	if t.code == 0 {
		t.code = code
	}
	t.ResponseWriter.WriteHeader(code)
}

func (t *tee) Write(b []byte) (int, error) {
	if t.code == 0 {
		t.code = http.StatusOK
	}
	t.body.Write(b)
	return t.ResponseWriter.Write(b)
}

func (t *tee) Flush() {
	if f, ok := t.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (t *tee) Unwrap() http.ResponseWriter { return t.ResponseWriter }

func (s *Suite) check(r *http.Request, code int, contentType string, body []byte) {
	if r.Header.Get("Authorization") != "Bearer "+s.token {
		return
	}
	path := r.URL.Path
	if c := pathpkg.Clean(path); c != path && c+"/" != path {
		return // a traversal probe: net/http redirects it before a plugin sees it
	}
	if r.Method == http.MethodGet && path == "/_kigumi/manifest" && code == http.StatusOK {
		s.mu.Lock()
		s.manifest = bytes.Clone(body)
		s.mu.Unlock()
	}
	if r.Method == http.MethodGet && path == "/_kigumi/metrics" && code == http.StatusOK {
		s.mu.Lock()
		for _, n := range metricNames(body) {
			s.metrics[n] = true
		}
		s.mu.Unlock()
	}
	doc, err := s.checker.Check(contract.Exchange{
		Method: r.Method, Path: path, API: s.apiFor(r), Provides: s.provides,
		Status: code, ContentType: contentType, Body: body,
	})
	if err != nil {
		s.fail(doc + ": " + err.Error())
	}
}

// apiFor is the plugin's API as the request reaches it: under
// X-Forwarded-Prefix when core sent one, else under the default mount. A
// request to another /api/<mount> meets no document, since the plugin has
// none there.
func (s *Suite) apiFor(r *http.Request) *contract.API {
	api := contract.API{}
	if s.api != nil {
		api = *s.api
	}
	if p := r.Header.Get("X-Forwarded-Prefix"); p != "" {
		api.Mount = p
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/api/"); ok && !strings.HasPrefix(r.URL.Path, "/api"+api.Mount+"/") {
		seg, _, _ := strings.Cut(rest, "/")
		api = contract.API{Mount: "/" + seg}
	}
	return &api
}

func (s *Suite) fail(msg string) {
	s.mu.Lock()
	s.errs[msg] = true
	s.mu.Unlock()
}

// Main runs the tests, then reports what the documents do not allow. The
// "no test calls it" check needs the whole package, so it is skipped when
// tests are selected with -run or -skip, and so is Config's when none of the
// selected tests fetched the manifest.
func (s *Suite) Main(m *testing.M) int {
	code := m.Run()
	if code != 0 {
		return code
	}
	s.mu.Lock()
	var bad []string
	for e := range s.errs {
		bad = append(bad, e)
	}
	s.mu.Unlock()
	docs := map[string]*openapitest.Doc{"plugin protocol": s.checker.Protocol()}
	for _, c := range s.provides {
		docs[c] = s.checker.Contract(c)
	}
	if s.api != nil {
		name := "API " + s.api.Mount
		docs[name] = s.api.Doc
		for _, err := range s.api.Doc.Lint() {
			bad = append(bad, name+": "+err.Error())
		}
	}
	bad = append(bad, s.permissionVerbs()...)
	bad = append(bad, s.metricsOwned()...)
	if s.readme != "" {
		bad = append(bad, s.configDocumented()...)
	}
	if openapitest.RunAll() {
		for name, d := range docs {
			for _, op := range d.Untested() {
				bad = append(bad, name+": "+op+": documented but no test calls it")
			}
		}
	}
	if len(bad) == 0 {
		return 0
	}
	sort.Strings(bad)
	fmt.Fprintln(os.Stderr, "the plugin does not match its documents:")
	for _, e := range bad {
		fmt.Fprintln(os.Stderr, "  "+e)
	}
	return 1
}

// permissionVerbs reports the permissions of the last manifest a test
// fetched that do not end in one of spec.PermissionVerbs; none without one.
func (s *Suite) permissionVerbs() []string {
	s.mu.Lock()
	manifest := s.manifest
	s.mu.Unlock()
	var m struct {
		Permissions []struct {
			Name string `json:"name"`
		} `json:"permissions"`
	}
	if manifest == nil || json.Unmarshal(manifest, &m) != nil {
		return nil
	}
	var bad []string
	for _, p := range m.Permissions {
		if verb := p.Name[strings.LastIndex(p.Name, ".")+1:]; !slices.Contains(spec.PermissionVerbs, verb) {
			bad = append(bad, fmt.Sprintf("permissions: %s ends in %q, not one of %s", p.Name, verb, strings.Join(spec.PermissionVerbs, ", ")))
		}
	}
	return bad
}

// metricNames are the names of the samples in a Prometheus text answer.
func metricNames(body []byte) []string {
	var out []string
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if i := strings.IndexAny(line, "{ "); i > 0 {
			out = append(out, line[:i])
		}
	}
	return out
}

// metricsOwned reports the metrics tests fetched that are not the plugin's
// to serve, and own names served without a telemetry.metrics.prefix in the
// manifest;
// none when no test fetched both the metrics and the manifest.
func (s *Suite) metricsOwned() []string {
	s.mu.Lock()
	manifest, names := s.manifest, slices.Sorted(maps.Keys(s.metrics))
	s.mu.Unlock()
	var m struct {
		Name      string `json:"name"`
		Telemetry struct {
			Metrics struct {
				Prefix string `json:"prefix"`
			} `json:"metrics"`
		} `json:"telemetry"`
	}
	if manifest == nil || len(names) == 0 || json.Unmarshal(manifest, &m) != nil {
		return nil
	}
	prefix := m.Telemetry.Metrics.Prefix
	own := specmetrics.Prefix(m.Name, prefix)
	var bad []string
	needsPrefix := false
	for _, n := range names {
		ok, why := specmetrics.Allowed(own, n)
		switch {
		case !ok:
			bad = append(bad, fmt.Sprintf("metrics: %s is not the plugin's to serve (%s): its own start %s_, besides the shared families of spec/metrics", n, why, own))
		case strings.HasPrefix(n, own+"_"):
			needsPrefix = true
		}
	}
	if needsPrefix && prefix == "" {
		bad = append(bad, fmt.Sprintf("manifest: telemetry.metrics.prefix: say %q, so the plugin keeps its metrics' names when it runs under another name", own))
	}
	return bad
}
