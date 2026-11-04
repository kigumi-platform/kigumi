package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

func apiNames(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	var b struct{ Items []apiDoc }
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatalf("decode %q: %v", rec.Body, err)
	}
	var out []string
	for _, d := range b.Items {
		out = append(out, d.Group+":"+d.Name+" "+d.Spec+" "+d.Base)
	}
	return out
}

func TestAPIs(t *testing.T) {
	withAPI := func(e *permEnv, names ...string) {
		for _, n := range names {
			p, _ := e.reg.Get(n)
			p.Manifest.API = &manifest.API{OpenAPI: "/openapi.json"}
		}
	}
	t.Run("lists core, permitted plugins and capabilities", func(t *testing.T) {
		e := permSetup(t, &fakePerm{deny: map[string]bool{"plugin:app": true}}, false, nil)
		withAPI(e, "app", "other", "idp")
		rec := do(e.h, "GET", "/_kigumi/apis", nil)
		if rec.Code != 200 {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		got := apiNames(t, rec)
		want := []string{
			"core:kigumi /_kigumi/openapi/core.yml ",
			"plugin:other /api/other/openapi.json /api/other",
			"plugin:idp /api/auth/openapi.json /api/auth",
		}
		if len(got) < len(want) || strings.Join(got[:len(want)], "|") != strings.Join(want, "|") {
			t.Errorf("apis = %q", got)
		}
		if !strings.Contains(strings.Join(got, "|"), "capability:catalog.v1 /_kigumi/openapi/catalog.v1.yml ") {
			t.Errorf("no catalog.v1 contract in %q", got)
		}
	})
	t.Run("anonymous with plugin access", func(t *testing.T) {
		e := permSetup(t, &fakePerm{}, false, staticAuth{})
		if rec := do(e.h, "GET", "/_kigumi/apis", nil); rec.Code != 401 {
			t.Errorf("status = %d, want 401", rec.Code)
		}
	})
	t.Run("provider error", func(t *testing.T) {
		e := permSetup(t, &fakePerm{status: 500}, false, nil)
		withAPI(e, "app")
		if rec := do(e.h, "GET", "/_kigumi/apis", nil); rec.Code != 503 || errCode(t, rec) != "permission_unavailable" {
			t.Errorf("status = %d %s", rec.Code, rec.Body)
		}
	})
}

func TestOpenAPIFiles(t *testing.T) {
	h, _ := setup(t, staticAuth{}, basic...)
	for _, c := range []struct {
		method, path string
		code         int
		has          string
	}{
		{"GET", "/_kigumi/openapi/core.yml", 200, "title: kigumi core"},
		{"GET", "/_kigumi/openapi/catalog.v1.yml", 200, "kigumi catalog.v1"},
		{"HEAD", "/_kigumi/openapi/core.yml", 200, ""},
		{"GET", "/_kigumi/openapi/nope.v1.yml", 404, ""},
		{"GET", "/_kigumi/openapi/core.json", 404, ""},
		{"GET", "/_kigumi/openapi/core", 404, ""},
		{"POST", "/_kigumi/openapi/core.yml", 404, ""},
	} {
		rec := do(h, c.method, c.path, nil)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.has) {
			t.Errorf("%s %s: %d %.80s", c.method, c.path, rec.Code, rec.Body)
		}
		if c.code == 200 && rec.Header().Get("Content-Type") != "application/yaml" {
			t.Errorf("%s: content-type %q", c.path, rec.Header().Get("Content-Type"))
		}
	}
}

// catalog.v1 is marked for browsers: its derived document lists the same
// operations under /api/_cap/catalog.v1 with session auth and no plugin token.
func TestBrowserDoc(t *testing.T) {
	docs := browserDocs()
	if len(docs) != 1 {
		t.Fatalf("browser docs for %d capabilities, want catalog.v1 only", len(docs))
	}
	d, ok := docs["catalog.v1"]
	if !ok || d.title != "Catalog API" {
		t.Fatalf("catalog.v1 browser doc = %+v", d.title)
	}
	var doc struct {
		Info    struct{ Title string }
		Servers []struct{ URL string }
		Paths   map[string]map[string]struct {
			Security []map[string][]string
		}
		Security   []map[string][]string
		Components struct {
			SecuritySchemes map[string]any `yaml:"securitySchemes"`
		}
		Mark any `yaml:"x-kigumi-browser"`
	}
	if err := yaml.Unmarshal(d.body, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Info.Title != "Catalog API" || len(doc.Servers) != 1 || doc.Servers[0].URL != "/api/_cap/catalog.v1" || doc.Mark != nil {
		t.Errorf("doc = %+v", doc)
	}
	for _, p := range []string{"/entities", "/entities/{kind}/{namespace}/{name}", "/problems"} {
		op, ok := doc.Paths[p]["get"]
		if !ok || op.Security != nil {
			t.Errorf("path %s: %v %+v", p, ok, op)
		}
	}
	if _, ok := doc.Components.SecuritySchemes["pluginToken"]; ok || doc.Components.SecuritySchemes["session"] == nil || len(doc.Security) != 1 {
		t.Errorf("security = %+v %+v", doc.Security, doc.Components.SecuritySchemes)
	}
	if !strings.Contains(string(d.body), "Entity:") {
		t.Error("schemas lost")
	}
}

func TestDeriveBrowserDocRejectsForeignPaths(t *testing.T) {
	src := "x-kigumi-browser: {title: X}\npaths:\n  /elsewhere: {get: {}}\n"
	if _, _, err := deriveBrowserDoc("x.v1", []byte(src)); err == nil {
		t.Error("no error for a path outside the capability")
	}
	if _, ok, err := deriveBrowserDoc("x.v1", []byte("paths: {}\n")); ok || err != nil {
		t.Errorf("unmarked: %v %v", ok, err)
	}
}

func TestAPIsListBrowserDocWhenProvided(t *testing.T) {
	e := permSetup(t, &fakePerm{}, false, nil)
	if got := strings.Join(apiNames(t, do(e.h, "GET", "/_kigumi/apis", nil)), "|"); strings.Contains(got, "browser:") {
		t.Errorf("browser doc listed without a catalog.v1 provider: %s", got)
	}
	h, _ := setup(t, staticAuth{}, spec{name: "cat", mount: "/cat", provides: []string{"catalog.v1"}})
	got := apiNames(t, do(h, "GET", "/_kigumi/apis", nil))
	if len(got) < 2 || got[1] != "browser:catalog.v1 /_kigumi/openapi/catalog.v1.browser.yml /api/_cap/catalog.v1" {
		t.Errorf("apis = %q", got)
	}
	rec := do(h, "GET", "/_kigumi/openapi/catalog.v1.browser.yml", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "title: Catalog API") {
		t.Errorf("browser doc: %d %.100s", rec.Code, rec.Body)
	}
	if rec := do(h, "GET", "/_kigumi/openapi/auth.v1.browser.yml", nil); rec.Code != 404 {
		t.Errorf("auth.v1 browser doc: %d", rec.Code)
	}
}
