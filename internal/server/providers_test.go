package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// manySetup builds two catalog-source.v1 providers "fs" and "git" (no
// mount), "catalog" (provides catalog.v1, requires catalog-source.v1), "app"
// (optional catalog-source.v1 and requires catalog.v1) and "other" (declares
// nothing). fs is titled "Files". "late" provides catalog-source.v1 in the graph but is never
// registered. Tokens are "tok-<name>".
func manySetup(t *testing.T, auth Authenticator) (http.Handler, env) {
	t.Helper()
	nodes := []graph.Node{
		{Name: "fs", Provides: []string{"catalog-source.v1"}},
		{Name: "catalog", Provides: []string{"catalog.v1"}, Requires: []string{"catalog-source.v1"}, Mount: "/catalog"},
		{Name: "git", Provides: []string{"catalog-source.v1"}},
		{Name: "app", Requires: []string{"catalog.v1"}, Optional: []string{"catalog-source.v1"}, Mount: "/app"},
		{Name: "other", Mount: "/other"},
		{Name: "late", Provides: []string{"catalog-source.v1"}},
	}
	g, err := graph.Resolve(nodes)
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	for _, n := range nodes[:5] {
		c, err := plugin.NewURLClient(n.Name, echoServer(t).URL, "tok-"+n.Name)
		if err != nil {
			t.Fatal(err)
		}
		e := &registry.Entry{Name: n.Name, Mount: n.Mount, Client: c, Token: "tok-" + n.Name, Requires: n.Requires, Optional: n.Optional}
		if n.Name == "fs" {
			e.Manifest = &manifest.Manifest{Title: "Files"}
		}
		reg.Add(e)
		reg.SetHealth(n.Name, true, nil)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	return New(Options{Registry: reg, Signer: signer, Auth: withGuest(auth, true)}), env{reg, signer}
}

func TestProvidersDiscovery(t *testing.T) {
	type item struct{ Name, Title, Status string }
	decode := func(t *testing.T, body []byte) []item {
		t.Helper()
		var b struct{ Items []item }
		if err := json.Unmarshal(body, &b); err != nil {
			t.Fatal(err)
		}
		return b.Items
	}
	t.Run("lists providers in config order", func(t *testing.T) {
		h, e := manySetup(t, failAuth{}) // user auth must not apply here
		e.reg.SetHealth("git", false, nil)
		for _, caller := range []string{"catalog", "app"} {
			rec := do(h, "GET", "/_kigumi/providers/catalog-source.v1", bearer(caller))
			if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("%s: %d %s", caller, rec.Code, rec.Body)
			}
			want := []item{{"fs", "Files", "ready"}, {"git", "git", "unhealthy"}, {"late", "late", "starting"}}
			if got := decode(t, rec.Body.Bytes()); !reflect.DeepEqual(got, want) {
				t.Errorf("%s: items %v, want %v", caller, got, want)
			}
		}
	})
	t.Run("single provider", func(t *testing.T) {
		h, _ := manySetup(t, nil)
		rec := do(h, "GET", "/_kigumi/providers/catalog.v1", bearer("app"))
		want := []item{{"catalog", "catalog", "degraded"}} // its source late is not registered
		if got := decode(t, rec.Body.Bytes()); rec.Code != 200 || !reflect.DeepEqual(got, want) {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
	t.Run("unknown capability", func(t *testing.T) {
		g, _ := graph.Resolve([]graph.Node{{Name: "app", Optional: []string{"catalog-source.v1"}}})
		reg := registry.New(g)
		c, _ := plugin.NewURLClient("app", "http://127.0.0.1:1", "tok-app")
		reg.Add(&registry.Entry{Name: "app", Client: c, Token: "tok-app", Optional: []string{"catalog-source.v1"}})
		sg, _ := identity.GenerateSigner()
		rec := do(New(Options{Registry: reg, Signer: sg}), "GET", "/_kigumi/providers/catalog-source.v1", bearer("app"))
		if rec.Code != 200 || rec.Body.String() != "{\"items\":[]}\n" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
	errs := []struct {
		name, target string
		hdr          map[string]string
		status       int
		code         string
	}{
		{"no token", "/_kigumi/providers/catalog-source.v1", nil, 401, "unauthenticated"},
		{"bad token", "/_kigumi/providers/catalog-source.v1", map[string]string{"Authorization": "Bearer nope"}, 401, "unauthenticated"},
		{"undeclared", "/_kigumi/providers/catalog-source.v1", bearer("other"), 403, "capability_not_required"},
		{"undeclared single", "/_kigumi/providers/catalog.v1", bearer("other"), 403, "capability_not_required"},
		{"reserved", "/_kigumi/providers/auth.v1", bearer("app"), 403, "capability_reserved"},
		{"malformed", "/_kigumi/providers/Bad_Cap", bearer("app"), 400, "bad_capability"},
		{"addressed", "/_kigumi/providers/catalog-source.v1@fs", bearer("app"), 400, "bad_capability"},
		{"extra segment", "/_kigumi/providers/catalog-source.v1/x", bearer("app"), 404, "not_found"},
		{"missing", "/_kigumi/providers", bearer("app"), 404, "not_found"},
	}
	for _, tt := range errs {
		t.Run(tt.name, func(t *testing.T) {
			h, _ := manySetup(t, nil)
			rec := do(h, "GET", tt.target, tt.hdr)
			if rec.Code != tt.status || errCode(t, rec) != tt.code {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		})
	}
	t.Run("only GET", func(t *testing.T) {
		h, _ := manySetup(t, nil)
		rec := do(h, "POST", "/_kigumi/providers/catalog-source.v1", bearer("app"))
		if rec.Code != 404 || errCode(t, rec) != "not_found" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
}

func TestCapabilityAddressed(t *testing.T) {
	t.Run("reaches each provider without the suffix", func(t *testing.T) {
		h, env := manySetup(t, failAuth{})
		idTok, err := env.signer.Sign(identity.Identity{Subject: "alice"}, "catalog", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{"fs", "git"} {
			hdr := bearer("catalog")
			hdr["X-Kigumi-Identity"] = idTok
			rec := do(h, "GET", "/_kigumi/cap/catalog-source.v1@"+p+"/documents?x=1", hdr)
			if rec.Code != 200 {
				t.Fatalf("%s: %d %s", p, rec.Code, rec.Body)
			}
			e := decodeEcho(t, rec)
			if e.Path != "/_kigumi/cap/catalog-source.v1/documents" || e.Query != "x=1" {
				t.Errorf("%s: %+v", p, e)
			}
			if got := e.Headers["Authorization"]; len(got) != 1 || got[0] != "Bearer tok-"+p {
				t.Errorf("%s: authorization %v", p, got)
			}
			if got := e.Headers["X-Kigumi-Caller"]; len(got) != 1 || got[0] != "catalog" {
				t.Errorf("%s: caller %v", p, got)
			}
			got := e.Headers["X-Kigumi-Identity"]
			if len(got) != 1 || got[0] == idTok {
				t.Fatalf("%s: identity not re-signed: %v", p, got)
			}
			if id, err := env.signer.Verify(got[0], time.Now()); err != nil || id.Subject != "alice" {
				t.Errorf("%s: %v %v", p, id, err)
			}
		}
	})
	t.Run("no tail and optional caller", func(t *testing.T) {
		h, _ := manySetup(t, nil)
		e := decodeEcho(t, do(h, "GET", "/_kigumi/cap/catalog-source.v1@git", bearer("app")))
		if e.Path != "/_kigumi/cap/catalog-source.v1" {
			t.Errorf("path %q", e.Path)
		}
	})
	t.Run("single provider named", func(t *testing.T) {
		h, _ := manySetup(t, nil)
		e := decodeEcho(t, do(h, "GET", "/_kigumi/cap/catalog.v1@catalog/items/", bearer("app")))
		if e.Path != "/_kigumi/cap/catalog.v1/items/" {
			t.Errorf("path %q", e.Path)
		}
	})
	errs := []struct {
		name, target string
		caller       string
		status       int
		code         string
	}{
		{"provider required", "/_kigumi/cap/catalog-source.v1/documents", "catalog", 400, "provider_required"},
		{"provider required no tail", "/_kigumi/cap/catalog-source.v1", "catalog", 400, "provider_required"},
		{"not a provider", "/_kigumi/cap/catalog-source.v1@app/documents", "catalog", 404, "capability_not_found"},
		{"unknown plugin", "/_kigumi/cap/catalog-source.v1@ghost/documents", "catalog", 404, "capability_not_found"},
		{"single provider misnamed", "/_kigumi/cap/catalog.v1@fs/items", "app", 404, "capability_not_found"},
		{"not registered yet", "/_kigumi/cap/catalog-source.v1@late/documents", "catalog", 503, "provider_unavailable"},
		{"undeclared", "/_kigumi/cap/catalog-source.v1@fs/documents", "other", 403, "capability_not_required"},
		{"empty plugin", "/_kigumi/cap/catalog-source.v1@/documents", "catalog", 400, "bad_capability"},
		{"malformed plugin", "/_kigumi/cap/catalog-source.v1@FS/documents", "catalog", 400, "bad_capability"},
		{"two suffixes", "/_kigumi/cap/catalog-source.v1@fs@git/documents", "catalog", 400, "bad_capability"},
		{"reserved", "/_kigumi/cap/auth.v1@fs/x", "catalog", 403, "capability_reserved"},
	}
	for _, tt := range errs {
		t.Run(tt.name, func(t *testing.T) {
			h, _ := manySetup(t, nil)
			rec := do(h, "GET", tt.target, bearer(tt.caller))
			if rec.Code != tt.status || errCode(t, rec) != tt.code {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		})
	}
	t.Run("provider down", func(t *testing.T) {
		h, env := manySetup(t, nil)
		env.reg.SetStopped("git")
		rec := do(h, "GET", "/_kigumi/cap/catalog-source.v1@git/documents", bearer("catalog"))
		if rec.Code != 503 || errCode(t, rec) != "provider_unavailable" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		if rec := do(h, "GET", "/_kigumi/cap/catalog-source.v1@fs/documents", bearer("catalog")); rec.Code != 200 {
			t.Fatalf("fs: %d %s", rec.Code, rec.Body)
		}
	})
}

func TestCapabilityAddressedBrowser(t *testing.T) {
	tests := []struct {
		name, target string
		status       int
		code         string
	}{
		{"many-provider", "/api/_cap/catalog-source.v1/documents", 403, "capability_reserved"},
		{"many-provider addressed", "/api/_cap/catalog-source.v1@fs/documents", 403, "capability_reserved"},
		{"single provider misnamed", "/api/_cap/catalog.v1@fs/problems", 404, "capability_not_found"},
		{"malformed plugin", "/api/_cap/catalog.v1@/items", 400, "bad_capability"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, _ := manySetup(t, nil)
			rec := do(h, "GET", tt.target, nil)
			if rec.Code != tt.status || errCode(t, rec) != tt.code {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		})
	}
	t.Run("single provider named", func(t *testing.T) {
		h, _ := manySetup(t, nil)
		e := decodeEcho(t, do(h, "GET", "/api/_cap/catalog.v1@catalog/problems", nil))
		if e.Path != "/_kigumi/cap/catalog.v1/problems" {
			t.Errorf("path %q", e.Path)
		}
	})
}

func TestProvidersMountAndAccess(t *testing.T) {
	const capability = "catalog-entity-ui.v1"
	nodes := []graph.Node{
		{Name: "perm", Provides: []string{"permission.v1"}},
		{Name: "tabs1", Provides: []string{capability}, Mount: "/tabs1"},
		{Name: "tabs2", Provides: []string{capability}, Mount: "/tabs2"},
		{Name: "catalog", Optional: []string{capability}, Mount: "/catalog"},
	}
	g, err := graph.Resolve(nodes)
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	fake := &fakePerm{deny: map[string]bool{"plugin:tabs2": true}}
	for _, n := range nodes {
		var h http.Handler = fake
		if n.Name != "perm" {
			h = http.NotFoundHandler()
		}
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		c, err := plugin.NewURLClient(n.Name, srv.URL, "tok-"+n.Name)
		if err != nil {
			t.Fatal(err)
		}
		iso := "frame"
		if n.Name == "tabs1" {
			iso = "native"
		}
		reg.Add(&registry.Entry{Name: n.Name, Mount: n.Mount, Client: c, Token: "tok-" + n.Name, Optional: n.Optional, Isolation: iso})
		reg.SetHealth(n.Name, true, nil)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	type item struct{ Name, Status, Mount, Isolation string }
	list := func(t *testing.T, h http.Handler, hdr map[string]string) []item {
		t.Helper()
		rec := do(h, "GET", "/_kigumi/providers/"+capability, hdr)
		if rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		var b struct{ Items []item }
		if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
			t.Fatal(err)
		}
		return b.Items
	}
	all := []item{{"tabs1", "ready", "/tabs1", "native"}, {"tabs2", "ready", "/tabs2", "frame"}}
	withPerms := New(Options{Registry: reg, Signer: signer, Permissions: NewPermissionChecker(reg, signer)})
	userTok, err := signer.Sign(identity.Identity{Subject: "user:default/alice"}, "catalog", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	user := bearer("catalog")
	user["X-Kigumi-Identity"] = userTok

	t.Run("system call lists every provider with its mount", func(t *testing.T) {
		if got := list(t, withPerms, bearer("catalog")); !reflect.DeepEqual(got, all) {
			t.Fatalf("items %v", got)
		}
	})
	t.Run("a user sees only the plugins they may access", func(t *testing.T) {
		if got := list(t, withPerms, user); !reflect.DeepEqual(got, all[:1]) {
			t.Fatalf("items %v", got)
		}
	})
	t.Run("without plugin access checks a user sees every provider", func(t *testing.T) {
		h := New(Options{Registry: reg, Signer: signer})
		if got := list(t, h, user); !reflect.DeepEqual(got, all) {
			t.Fatalf("items %v", got)
		}
	})
	t.Run("identity issued for another plugin", func(t *testing.T) {
		tok, _ := signer.Sign(identity.Identity{Subject: "user:default/alice"}, "tabs1", time.Now())
		hdr := bearer("catalog")
		hdr["X-Kigumi-Identity"] = tok
		rec := do(withPerms, "GET", "/_kigumi/providers/"+capability, hdr)
		if rec.Code != 401 || errCode(t, rec) != "invalid_identity" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
	t.Run("permission provider failing", func(t *testing.T) {
		fake.status = 500
		defer func() { fake.status = 0 }()
		h := New(Options{Registry: reg, Signer: signer, Permissions: NewPermissionChecker(reg, signer)})
		rec := do(h, "GET", "/_kigumi/providers/"+capability, user)
		if rec.Code != 503 || errCode(t, rec) != "permission_unavailable" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
}

// A many-provider capability marked for browsers (picker.v1) is called by
// naming its provider, which the user must be allowed to use.
func TestCapabilityBrowserMany(t *testing.T) {
	nodes := []graph.Node{
		{Name: "cat", Provides: []string{"picker.v1"}, Mount: "/cat"},
		{Name: "gh", Provides: []string{"picker.v1"}, Mount: "/gh"},
		{Name: "perm", Provides: []string{"permission.v1"}, Mount: "/perm"},
	}
	g, err := graph.Resolve(nodes)
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	fake := &fakePerm{deny: map[string]bool{"plugin:gh": true}}
	for _, n := range nodes {
		var h http.Handler = echoServer(t).Config.Handler
		if n.Name == "perm" {
			h = fake
		}
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		c, err := plugin.NewURLClient(n.Name, srv.URL, "tok-"+n.Name)
		if err != nil {
			t.Fatal(err)
		}
		reg.Add(&registry.Entry{Name: n.Name, Mount: n.Mount, Client: c, Token: "tok-" + n.Name})
		reg.SetHealth(n.Name, true, nil)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	h := New(Options{Registry: reg, Signer: signer, Auth: staticAuth{&identity.Identity{Subject: "user:default/alice"}}, Permissions: NewPermissionChecker(reg, signer)})

	e := decodeEcho(t, do(h, "GET", "/api/_cap/picker.v1@cat/pickers/entity?q=al", nil))
	if e.Path != "/_kigumi/cap/picker.v1/pickers/entity" || e.Query != "q=al" {
		t.Errorf("forwarded %+v", e)
	}
	if id, err := signer.Verify(e.Headers["X-Kigumi-Identity"][0], time.Now()); err != nil || id.Subject != "user:default/alice" {
		t.Errorf("identity %v %v", id, err)
	}
	for target, want := range map[string]string{
		"/api/_cap/picker.v1/pickers":      "provider_required",
		"/api/_cap/picker.v1@gh/pickers":   "forbidden",
		"/api/_cap/picker.v1@perm/pickers": "capability_not_found",
		"/api/_cap/permission.v1@perm/x":   "capability_reserved",
	} {
		if rec := do(h, "GET", target, nil); errCode(t, rec) != want {
			t.Errorf("%s: %d %s", target, rec.Code, rec.Body)
		}
	}
}
