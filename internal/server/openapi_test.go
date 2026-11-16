package server

import (
	"encoding/json"
	"kigumi.sadman.xyz/kigumi/internal/config"
	"net/http/httptest"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/registry"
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
			"core:plugin /_kigumi/openapi/plugin.yml ",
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
		{"GET", "/_kigumi/openapi/plugin.yml", 200, "title: kigumi plugin protocol"},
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
// operations under /api/_cap/catalog.v1 with no plugin token. picker.v1 is
// marked too, for its providers called by name, and inbox.v1, for the
// shell's notification bell.
func TestBrowserDoc(t *testing.T) {
	caps := browserCapabilities()
	if len(caps) != 3 || caps["catalog.v1"] == nil || caps["picker.v1"] == nil || caps["inbox.v1"] == nil {
		t.Fatalf("browser capabilities = %d, want catalog.v1, picker.v1 and inbox.v1", len(caps))
	}
	body, err := deriveBrowserDoc("catalog.v1", "Catalog", caps["catalog.v1"])
	if err != nil {
		t.Fatal(err)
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
	if err := yaml.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Info.Title != "Catalog" || len(doc.Servers) != 1 || doc.Servers[0].URL != "/api/_cap/catalog.v1" || doc.Mark != nil {
		t.Errorf("doc = %+v", doc)
	}
	for _, p := range []string{"/entities", "/entities/{kind}/{namespace}/{name}", "/problems"} {
		op, ok := doc.Paths[p]["get"]
		if !ok || op.Security != nil {
			t.Errorf("path %s: %v %+v", p, ok, op)
		}
	}
	if doc.Components.SecuritySchemes != nil || doc.Security != nil {
		t.Errorf("security = %+v %+v", doc.Security, doc.Components.SecuritySchemes)
	}
	if !strings.Contains(string(body), "Entity:") {
		t.Error("schemas lost")
	}
}

func TestDeriveBrowserDocRejectsForeignPaths(t *testing.T) {
	src := "x-kigumi-browser: true\npaths:\n  /elsewhere: {get: {}}\n"
	if _, err := deriveBrowserDoc("x.v1", "X", []byte(src)); err == nil {
		t.Error("no error for a path outside the capability")
	}
}

// The catalog's browser API is listed as the providing plugin's, titled with
// its nav label, in kigumi.yml order among the plugins.
func TestAPIsListBrowserDocWhenProvided(t *testing.T) {
	e := permSetup(t, &fakePerm{}, false, nil)
	if got := strings.Join(apiNames(t, do(e.h, "GET", "/_kigumi/apis", nil)), "|"); strings.Contains(got, "browser.yml") {
		t.Errorf("browser doc listed without a catalog.v1 provider: %s", got)
	}
	h, _ := setup(t, staticAuth{}, spec{name: "cat", mount: "/cat", entry: "/", nav: &manifest.Nav{Label: "Catalog"}, provides: []string{"catalog.v1"}})
	rec := do(h, "GET", "/_kigumi/apis", nil)
	var b struct{ Items []apiDoc }
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	want := apiDoc{Name: "catalog.v1", Plugin: "cat", Title: "Catalog", Group: "plugin", Version: "1.0.0",
		Spec: "/_kigumi/openapi/catalog.v1.browser.yml", Base: "/api/_cap/catalog.v1"}
	if len(b.Items) < 3 || b.Items[2] != want {
		t.Errorf("apis = %+v", b.Items)
	}
	rec = do(h, "GET", "/_kigumi/openapi/catalog.v1.browser.yml", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "title: Catalog\n") {
		t.Errorf("browser doc: %d %.100s", rec.Code, rec.Body)
	}
	for _, p := range []string{"/_kigumi/openapi/auth.v1.browser.yml", "/_kigumi/openapi/nope.browser.yml"} {
		if rec := do(h, "GET", p, nil); rec.Code != 404 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	// Without a provider the browser document is not served either.
	h2, _ := setup(t, staticAuth{}, basic...)
	if rec := do(h2, "GET", "/_kigumi/openapi/catalog.v1.browser.yml", nil); rec.Code != 404 {
		t.Errorf("unprovided: %d", rec.Code)
	}
}

// A plugin is named by kigumi.yml's nav label, then its manifest's, then its
// manifest title, then its name.
func TestPluginTitle(t *testing.T) {
	withNav := &manifest.Manifest{Title: "Runs", UI: &manifest.UI{Nav: &manifest.Nav{Label: "Workflows"}}}
	tests := []struct {
		e    registry.Entry
		want string
	}{
		{registry.Entry{Name: "dagu"}, "dagu"},
		{registry.Entry{Name: "dagu", Manifest: &manifest.Manifest{}}, "dagu"},
		{registry.Entry{Name: "dagu", Manifest: &manifest.Manifest{Title: "Runs"}}, "Runs"},
		{registry.Entry{Name: "dagu", Manifest: withNav}, "Workflows"},
		{registry.Entry{Name: "dagu", Manifest: withNav, Nav: &config.Nav{Label: "Jobs"}}, "Jobs"},
		{registry.Entry{Name: "dagu", Manifest: withNav, Nav: &config.Nav{Label: "Jobs"}, Title: "Dagu (prod)"}, "Dagu (prod)"},
		{registry.Entry{Name: "dagu", Title: "Dagu (prod)"}, "Dagu (prod)"},
	}
	for _, tt := range tests {
		if got := pluginTitle(&tt.e); got != tt.want {
			t.Errorf("pluginTitle(%+v) = %q, want %q", tt.e, got, tt.want)
		}
	}
}
