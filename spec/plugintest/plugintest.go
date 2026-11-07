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
//   - an API document that falls short of openapitest's Lint.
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
	"fmt"
	"net/http"
	"os"
	pathpkg "path"
	"sort"
	"strings"
	"sync"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec"
	"kigumi.sadman.xyz/kigumi/spec/openapitest"
)

// Suite is the set of documents a plugin is tested against.
type Suite struct {
	token string
	docs  []document

	mu   sync.Mutex
	errs map[string]bool
}

type document struct {
	name   string
	mount  string // for the plugin's own API: its default mount
	prefix string // for the protocol and contracts: the paths it covers
	doc    *openapitest.Doc
	skip   map[string]bool
}

// New returns a suite with the plugin protocol. token is the plugin token the
// tests send; requests without it are left out, since a plugin answers them
// 401 before any document applies.
func New(token string) *Suite {
	s := &Suite{token: token, errs: map[string]bool{}}
	s.docs = append(s.docs, document{name: "plugin protocol", prefix: "/_kigumi/", doc: load("plugin/openapi.yml")})
	return s
}

// Provides adds the contract of each capability the plugin provides.
func (s *Suite) Provides(capabilities ...string) *Suite {
	for _, c := range capabilities {
		// Before the protocol, whose prefix covers the contracts' too.
		s.docs = append([]document{{
			name:   c,
			prefix: "/_kigumi/cap/" + c + "/",
			doc:    load("capabilities/" + c + "/openapi.yml"),
		}}, s.docs...)
	}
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
	sk := map[string]bool{}
	for _, p := range skip {
		sk[p] = true
	}
	s.docs = append(s.docs, document{name: "API " + mount, mount: mount, doc: d, skip: sk})
	return s
}

func load(name string) *openapitest.Doc {
	b, err := spec.FS.ReadFile(name)
	if err != nil {
		panic(err)
	}
	return openapitest.MustParse(b)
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
	method, path := r.Method, r.URL.Path
	if c := pathpkg.Clean(path); c != path && c+"/" != path {
		return // a traversal probe: net/http redirects it before a plugin sees it
	}
	for _, d := range s.docs {
		prefix, under := "", d.prefix
		if d.mount != "" {
			mount := d.mount
			if p := r.Header.Get("X-Forwarded-Prefix"); p != "" {
				mount = p
			}
			prefix = "/api" + mount
			under = prefix + "/"
		}
		if !strings.HasPrefix(path, under) {
			continue
		}
		rel := strings.TrimPrefix(path, prefix)
		if d.skip[rel] {
			return
		}
		if _, ok := d.doc.Find(method, rel); ok {
			if err := d.doc.CheckResponse(method, rel, code, contentType, body); err != nil {
				s.fail(d.name + ": " + err.Error())
			}
		} else if code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
			s.fail(fmt.Sprintf("%s: %s %s answered %d but is not documented", d.name, method, rel, code))
		}
		return
	}
	if strings.HasPrefix(path, "/api/") && code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
		s.fail(fmt.Sprintf("%s %s answered %d but no API document covers it (add one with API)", method, path, code))
	}
}

func (s *Suite) fail(msg string) {
	s.mu.Lock()
	s.errs[msg] = true
	s.mu.Unlock()
}

// Main runs the tests, then reports what the documents do not allow. The
// "no test calls it" check needs the whole package, so it is skipped when
// tests are selected with -run or -skip.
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
	for _, d := range s.docs {
		if d.mount != "" {
			for _, err := range d.doc.Lint() {
				bad = append(bad, d.name+": "+err.Error())
			}
		}
	}
	if openapitest.RunAll() {
		for _, d := range s.docs {
			for _, op := range d.doc.Untested() {
				bad = append(bad, d.name+": "+op+": documented but no test calls it")
			}
		}
	}
	if len(bad) == 0 {
		return 0
	}
	sort.Strings(bad)
	fmt.Fprintln(os.Stderr, "responses that do not match their OpenAPI documents:")
	for _, e := range bad {
		fmt.Fprintln(os.Stderr, "  "+e)
	}
	return 1
}
