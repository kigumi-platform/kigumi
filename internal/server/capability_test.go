package server

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// capSetup builds "catalog" (provides catalog.v1), "app" (requires it) and
// "other" (requires nothing). Tokens are "tok-<name>".
func capSetup(t *testing.T, auth Authenticator) (http.Handler, env) {
	t.Helper()
	return capSetupLog(t, auth, nil)
}

// capSetupLog is capSetup with core logging to log.
func capSetupLog(t *testing.T, auth Authenticator, log *slog.Logger) (http.Handler, env) {
	t.Helper()
	g, err := graph.Resolve([]graph.Node{
		{Name: "catalog", Provides: []string{"catalog.v1"}, Mount: "/catalog"},
		{Name: "app", Requires: []string{"catalog.v1"}, Mount: "/app"},
		{Name: "other", Mount: "/other"},
	})
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	for _, n := range []string{"catalog", "app", "other"} {
		srv := echoServer(t)
		c, err := plugin.NewURLClient(n, srv.URL, "tok-"+n)
		if err != nil {
			t.Fatal(err)
		}
		e := &registry.Entry{Name: n, Mount: "/" + n, Client: c, Token: "tok-" + n}
		if n == "app" {
			e.Requires = []string{"catalog.v1"}
		}
		reg.Add(e)
		reg.SetHealth(n, true, nil)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	return New(Options{Registry: reg, Signer: signer, Auth: withGuest(auth, true), Logger: log}), env{reg, signer}
}

func TestCapabilityOptional(t *testing.T) {
	build := func(t *testing.T, withProvider bool) http.Handler {
		t.Helper()
		nodes := []graph.Node{{Name: "app", Optional: []string{"catalog.v1"}, Mount: "/app"}, {Name: "other", Mount: "/other"}}
		names := []string{"app", "other"}
		if withProvider {
			nodes = append(nodes, graph.Node{Name: "catalog", Provides: []string{"catalog.v1"}, Mount: "/catalog"})
			names = append(names, "catalog")
		}
		g, err := graph.Resolve(nodes)
		if err != nil {
			t.Fatal(err)
		}
		reg := registry.New(g)
		for _, n := range names {
			c, err := plugin.NewURLClient(n, echoServer(t).URL, "tok-"+n)
			if err != nil {
				t.Fatal(err)
			}
			e := &registry.Entry{Name: n, Mount: "/" + n, Client: c, Token: "tok-" + n}
			if n == "app" {
				e.Optional = []string{"catalog.v1"}
			}
			reg.Add(e)
			reg.SetHealth(n, true, nil)
		}
		sg, err := identity.GenerateSigner()
		if err != nil {
			t.Fatal(err)
		}
		return New(Options{Registry: reg, Signer: sg, Auth: withGuest(nil, true)})
	}
	tests := []struct {
		name     string
		provider bool
		caller   string
		status   int
		code     string
	}{
		{"declared optional, provider present", true, "app", 200, ""},
		{"declared optional, no provider", false, "app", 404, "capability_not_found"},
		{"undeclared", true, "other", 403, "capability_not_required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(build(t, tt.provider), "GET", "/_kigumi/cap/catalog.v1/x", bearer(tt.caller))
			if rec.Code != tt.status || (tt.code != "" && errCode(t, rec) != tt.code) {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		})
	}
}

func bearer(n string) map[string]string { return map[string]string{"Authorization": "Bearer tok-" + n} }

func TestCapabilityPluginToPlugin(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		h, env := capSetup(t, nil)
		idTok, err := env.signer.Sign(identity.Identity{Subject: "alice"}, "app", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		hdr := bearer("app")
		hdr["X-Kigumi-Identity"] = idTok
		hdr["X-Kigumi-Caller"] = "spoofed"
		hdr["X-Forwarded-Prefix"] = "/evil"
		rec := do(h, "POST", "/_kigumi/cap/catalog.v1/items/1?x=1&y=a%20b", hdr)
		if rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		e := decodeEcho(t, rec)
		if e.Method != "POST" || e.Path != "/_kigumi/cap/catalog.v1/items/1" || e.Query != "x=1&y=a%20b" {
			t.Errorf("%+v", e)
		}
		if got := e.Headers["X-Kigumi-Caller"]; len(got) != 1 || got[0] != "app" {
			t.Errorf("caller %v", got)
		}
		if got := e.Headers["X-Forwarded-Prefix"]; len(got) != 1 || got[0] != "/catalog" {
			t.Errorf("prefix %v", got)
		}
		if got := e.Headers["Authorization"]; len(got) != 1 || got[0] != "Bearer tok-catalog" {
			t.Errorf("authorization %v, want provider token only", got)
		}
		got := e.Headers["X-Kigumi-Identity"]
		if len(got) != 1 || got[0] == idTok {
			t.Fatalf("identity not re-signed: %v", got)
		}
		id, err := env.signer.Verify(got[0], time.Now())
		if err != nil || id.Subject != "alice" {
			t.Errorf("%v %v", id, err)
		}
	})
	t.Run("own call and trailing slash", func(t *testing.T) {
		h, env := capSetup(t, nil)
		e := decodeEcho(t, do(h, "GET", "/_kigumi/cap/catalog.v1/", bearer("app")))
		if e.Path != "/_kigumi/cap/catalog.v1/" {
			t.Errorf("path %q", e.Path)
		}
		// A call made for no user is made as the plugin.
		got := e.Headers["X-Kigumi-Identity"]
		if len(got) != 1 {
			t.Fatalf("identity %v", got)
		}
		if id, err := env.signer.Verify(got[0], time.Now()); err != nil || id.Subject != "plugin:default/app" || !id.Plugin() {
			t.Errorf("%+v %v", id, err)
		}
		e = decodeEcho(t, do(h, "GET", "/_kigumi/cap/catalog.v1", bearer("app")))
		if e.Path != "/_kigumi/cap/catalog.v1" {
			t.Errorf("path %q", e.Path)
		}
	})
	errs := []struct {
		name   string
		target string
		hdr    func(env) map[string]string
		status int
		code   string
	}{
		{"no token", "/_kigumi/cap/catalog.v1/x", func(env) map[string]string { return nil }, 401, "unauthenticated"},
		{"bad token", "/_kigumi/cap/catalog.v1/x", func(env) map[string]string {
			return map[string]string{"Authorization": "Bearer nope"}
		}, 401, "unauthenticated"},
		{"not bearer", "/_kigumi/cap/catalog.v1/x", func(env) map[string]string {
			return map[string]string{"Authorization": "tok-app"}
		}, 401, "unauthenticated"},
		{"not required", "/_kigumi/cap/catalog.v1/x", func(env) map[string]string { return bearer("other") }, 403, "capability_not_required"},
		{"malformed", "/_kigumi/cap/Bad_Cap/x", func(env) map[string]string { return bearer("app") }, 400, "bad_capability"},
		{"missing", "/_kigumi/cap/", func(env) map[string]string { return bearer("app") }, 400, "bad_capability"},
		{"missing no slash", "/_kigumi/cap", func(env) map[string]string { return bearer("app") }, 400, "bad_capability"},
		{"forged identity", "/_kigumi/cap/catalog.v1/x", func(env) map[string]string {
			h := bearer("app")
			h["X-Kigumi-Identity"] = "forged"
			return h
		}, 401, "invalid_identity"},
		{"foreign signer", "/_kigumi/cap/catalog.v1/x", func(env) map[string]string {
			other, _ := identity.GenerateSigner()
			tok, _ := other.Sign(identity.Identity{Subject: "mallory"}, "app", time.Now())
			h := bearer("app")
			h["X-Kigumi-Identity"] = tok
			return h
		}, 401, "invalid_identity"},
		{"identity for another plugin", "/_kigumi/cap/catalog.v1/x", func(e env) map[string]string {
			tok, _ := e.signer.Sign(identity.Identity{Subject: "alice"}, "other", time.Now())
			h := bearer("app")
			h["X-Kigumi-Identity"] = tok
			return h
		}, 401, "invalid_identity"},
	}
	for _, tt := range errs {
		t.Run(tt.name, func(t *testing.T) {
			h, env := capSetup(t, failAuth{}) // auth must not apply here
			rec := do(h, "GET", tt.target, tt.hdr(env))
			if rec.Code != tt.status || errCode(t, rec) != tt.code {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		})
	}
	t.Run("unknown capability", func(t *testing.T) {
		// "app" requires a capability nobody provides: build such a registry.
		g, _ := graph.Resolve([]graph.Node{{Name: "app", Mount: "/app"}})
		reg := registry.New(g)
		c, _ := plugin.NewURLClient("app", "http://127.0.0.1:1", "tok-app")
		reg.Add(&registry.Entry{Name: "app", Mount: "/app", Client: c, Token: "tok-app", Requires: []string{"ghost.v1"}})
		reg.SetHealth("app", true, nil)
		sg, _ := identity.GenerateSigner()
		rec := do(New(Options{Registry: reg, Signer: sg, Auth: withGuest(nil, true)}), "GET", "/_kigumi/cap/ghost.v1/x", bearer("app"))
		if rec.Code != 404 || errCode(t, rec) != "capability_not_found" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
	t.Run("provider in graph but not registered yet", func(t *testing.T) {
		g, _ := graph.Resolve([]graph.Node{
			{Name: "app", Mount: "/app", Optional: []string{"ghost.v1"}},
			{Name: "ghost", Mount: "/ghost", Provides: []string{"ghost.v1"}},
		})
		reg := registry.New(g)
		c, _ := plugin.NewURLClient("app", "http://127.0.0.1:1", "tok-app")
		reg.Add(&registry.Entry{Name: "app", Mount: "/app", Client: c, Token: "tok-app", Optional: []string{"ghost.v1"}})
		reg.SetHealth("app", true, nil)
		sg, _ := identity.GenerateSigner()
		rec := do(New(Options{Registry: reg, Signer: sg, Auth: withGuest(nil, true)}), "GET", "/_kigumi/cap/ghost.v1/x", bearer("app"))
		if rec.Code != 503 || errCode(t, rec) != "provider_unavailable" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
	t.Run("only the contract's operations", func(t *testing.T) {
		h, _ := capSetup(t, fixedAuth{"alice"})
		for _, tt := range []struct {
			method, target string
			status         int
			code, allow    string
		}{
			{"GET", "/api/_cap/catalog.v1/entities/component/default/x", 200, "", ""},
			{"HEAD", "/api/_cap/catalog.v1/problems", 200, "", ""},
			{"POST", "/api/_cap/catalog.v1/entities", 405, "method_not_allowed", "GET"},
			{"DELETE", "/api/_cap/catalog.v1/entities/component/default/x", 405, "method_not_allowed", "GET"},
			{"GET", "/api/_cap/catalog.v1/admin/reload", 404, "operation_not_found", ""},
			{"GET", "/api/_cap/catalog.v1", 404, "operation_not_found", ""},
			{"GET", "/api/_cap/catalog.v1/entities/", 404, "operation_not_found", ""},
			{"GET", "/api/_cap/catalog.v1/entities/component/default/x/y", 404, "operation_not_found", ""},
			{"GET", "/api/_cap/catalog.v1/entities/component/default%2Fx/y", 404, "operation_not_found", ""},
		} {
			rec := do(h, tt.method, tt.target, nil)
			if rec.Code != tt.status || tt.code != "" && errCode(t, rec) != tt.code || rec.Header().Get("Allow") != tt.allow {
				t.Errorf("%s %s: %d %q %s", tt.method, tt.target, rec.Code, rec.Header().Get("Allow"), rec.Body)
			}
		}
	})
	// An operation the contract marks x-kigumi-read needs only read scope,
	// whatever its method; others need write for anything but GET and HEAD.
	t.Run("read operations need read scope only", func(t *testing.T) {
		for _, tt := range []struct {
			scopes         []string
			method, target string
			status         int
		}{
			{[]string{"catalog:read"}, "POST", "/api/_cap/catalog.v1/check", 200},
			{[]string{"catalog:read"}, "POST", "/api/_cap/catalog.v1/repositories/lookup", 200},
			{[]string{"catalog:read"}, "GET", "/api/_cap/catalog.v1/problems", 200},
			{[]string{"other:read"}, "POST", "/api/_cap/catalog.v1/check", 403},
			{[]string{"catalog:write"}, "POST", "/api/_cap/catalog.v1/check", 200},
		} {
			h, _ := capSetup(t, scopedAuth{"alice", tt.scopes})
			rec := do(h, tt.method, tt.target, nil)
			if rec.Code != tt.status || tt.status == 403 && errCode(t, rec) != "insufficient_scope" {
				t.Errorf("%v %s %s: %d %s", tt.scopes, tt.method, tt.target, rec.Code, rec.Body)
			}
		}
		if ok, read, _, _ := browserAllows("catalog.v1", "POST", "/check"); !ok || !read {
			t.Errorf("catalog.v1 check: allowed %v, read %v", ok, read)
		}
		if _, read, _, _ := browserAllows("picker.v1", "GET", "/pickers"); !read {
			t.Error("a GET is not read")
		}
		// suggest and lookup are the picker's browser operations; lookup's
		// path takes the picker's id, and nothing else below it is open.
		for path, want := range map[string]bool{
			"/pickers/entity":          true,
			"/pickers/entity/values":   true,
			"/pickers/entity/values/x": false,
			"/pickers/entity/other":    false,
			"/pickers//values":         false,
			"/pickers/entity/values/":  false,
		} {
			if ok, read, _, _ := browserAllows("picker.v1", "GET", path); ok != want || ok && !read {
				t.Errorf("picker.v1 GET %s: allowed %v, read %v, want allowed %v", path, ok, read, want)
			}
		}
		if ok, _, _, methods := browserAllows("picker.v1", "POST", "/pickers/entity/values"); ok || len(methods) != 1 || methods[0] != "GET" {
			t.Errorf("picker.v1 POST lookup: allowed %v, methods %v", ok, methods)
		}
	})
	t.Run("provider down", func(t *testing.T) {
		h, env := capSetup(t, nil)
		env.reg.SetHealth("catalog", false, nil)
		rec := do(h, "GET", "/_kigumi/cap/catalog.v1/x", bearer("app"))
		if rec.Code != 503 || errCode(t, rec) != "provider_unavailable" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
	t.Run("provider unreachable", func(t *testing.T) {
		g, _ := graph.Resolve([]graph.Node{
			{Name: "catalog", Provides: []string{"catalog.v1"}, Mount: "/catalog"},
			{Name: "app", Requires: []string{"catalog.v1"}, Mount: "/app"},
		})
		reg := registry.New(g)
		dead := httptest.NewServer(http.NotFoundHandler())
		url := dead.URL
		dead.Close()
		for _, n := range []string{"catalog", "app"} {
			c, _ := plugin.NewURLClient(n, url, "tok-"+n)
			e := &registry.Entry{Name: n, Mount: "/" + n, Client: c, Token: "tok-" + n}
			if n == "app" {
				e.Requires = []string{"catalog.v1"}
			}
			reg.Add(e)
			reg.SetHealth(n, true, nil)
		}
		sg, _ := identity.GenerateSigner()
		rec := do(New(Options{Registry: reg, Signer: sg, Auth: withGuest(nil, true)}), "GET", "/_kigumi/cap/catalog.v1/x", bearer("app"))
		if rec.Code != 502 || errCode(t, rec) != "provider_unreachable" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
}

func TestCapabilityBrowser(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		h, env := capSetup(t, fixedAuth{"alice"})
		rec := do(h, "GET", "/api/_cap/catalog.v1/entities?q=1", map[string]string{
			"Authorization": "Bearer secret", "X-Kigumi-Caller": "spoofed", "X-Kigumi-Identity": "forged",
		})
		if rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		e := decodeEcho(t, rec)
		if e.Path != "/_kigumi/cap/catalog.v1/entities" || e.Query != "q=1" {
			t.Errorf("%+v", e)
		}
		if _, ok := e.Headers["X-Kigumi-Caller"]; ok {
			t.Error("caller present")
		}
		if got := e.Headers["Authorization"]; len(got) != 1 || got[0] != "Bearer tok-catalog" {
			t.Errorf("authorization %v, want provider token only", got)
		}
		if got := e.Headers["X-Forwarded-Prefix"]; len(got) != 1 || got[0] != "/catalog" {
			t.Errorf("prefix %v", got)
		}
		id, err := env.signer.Verify(e.Headers["X-Kigumi-Identity"][0], time.Now())
		if err != nil || id.Subject != "alice" {
			t.Errorf("%v %v", id, err)
		}
	})
	t.Run("anonymous", func(t *testing.T) {
		h, _ := capSetup(t, nil)
		e := decodeEcho(t, do(h, "GET", "/api/_cap/catalog.v1/problems", nil))
		if e.Path != "/_kigumi/cap/catalog.v1/problems" {
			t.Errorf("path %q", e.Path)
		}
	})
	errs := []struct {
		name, target string
		auth         Authenticator
		status       int
		code         string
	}{
		{"auth unavailable", "/api/_cap/catalog.v1/problems", failAuth{}, 503, "auth_unavailable"},
		{"reserved", "/api/_cap/auth.v1/authenticate", failAuth{}, 403, "capability_reserved"},
		{"reserved permission", "/api/_cap/permission.v1/authorize", failAuth{}, 403, "capability_reserved"},
		{"malformed", "/api/_cap/nope/x", nil, 400, "bad_capability"},
		{"missing", "/api/_cap", nil, 400, "bad_capability"},
		{"missing slash", "/api/_cap/", nil, 400, "bad_capability"},
		{"not for browsers", "/api/_cap/ghost.v1/x", nil, 403, "capability_reserved"},
		{"provided, not for browsers", "/api/_cap/ui.v1/x", nil, 403, "capability_reserved"},
	}
	for _, tt := range errs {
		t.Run(tt.name, func(t *testing.T) {
			h, _ := capSetup(t, tt.auth)
			rec := do(h, "GET", tt.target, nil)
			if rec.Code != tt.status || errCode(t, rec) != tt.code {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		})
	}
	t.Run("provider down", func(t *testing.T) {
		h, env := capSetup(t, nil)
		env.reg.SetStopped("catalog")
		rec := do(h, "GET", "/api/_cap/catalog.v1/problems", nil)
		if rec.Code != 503 || errCode(t, rec) != "provider_unavailable" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
}

func TestCapabilityBasePath(t *testing.T) {
	g, _ := graph.Resolve([]graph.Node{{Name: "catalog", Provides: []string{"catalog.v1"}, Mount: "/catalog"}})
	reg := registry.New(g)
	srv := echoServer(t)
	c, _ := plugin.NewURLClient("catalog", srv.URL+"/base", "t")
	reg.Add(&registry.Entry{Name: "catalog", Mount: "/catalog", Client: c})
	reg.SetHealth("catalog", true, nil)
	sg, _ := identity.GenerateSigner()
	e := decodeEcho(t, do(New(Options{Registry: reg, Signer: sg, Auth: withGuest(nil, true)}), "GET", "/api/_cap/catalog.v1/problems", nil))
	if e.Path != "/base/_kigumi/cap/catalog.v1/problems" {
		t.Errorf("path %q", e.Path)
	}
}

func TestMountForwardsTargetToken(t *testing.T) {
	h, _ := capSetup(t, nil)
	for _, target := range []string{"/catalog/x", "/api/catalog/x"} {
		e := decodeEcho(t, do(h, "GET", target, map[string]string{"Authorization": "Bearer secret"}))
		if got := e.Headers["Authorization"]; len(got) != 1 || got[0] != "Bearer tok-catalog" {
			t.Errorf("%s: authorization %v", target, got)
		}
	}
}

func TestCapabilityPermissionReserved(t *testing.T) {
	build := func(t *testing.T) http.Handler {
		t.Helper()
		g, err := graph.Resolve([]graph.Node{
			{Name: "perm", Provides: []string{"permission.v1"}, Mount: "/perm"},
			{Name: "app", Requires: []string{"permission.v1"}, Mount: "/app"},
		})
		if err != nil {
			t.Fatal(err)
		}
		reg := registry.New(g)
		for _, n := range []string{"perm", "app"} {
			c, err := plugin.NewURLClient(n, echoServer(t).URL, "tok-"+n)
			if err != nil {
				t.Fatal(err)
			}
			e := &registry.Entry{Name: n, Mount: "/" + n, Client: c, Token: "tok-" + n}
			if n == "app" {
				e.Requires = []string{"permission.v1"}
			}
			reg.Add(e)
			reg.SetHealth(n, true, nil)
		}
		signer, err := identity.GenerateSigner()
		if err != nil {
			t.Fatal(err)
		}
		return New(Options{Registry: reg, Signer: signer, Auth: withGuest(nil, true)})
	}
	t.Run("browser", func(t *testing.T) {
		rec := do(build(t), "POST", "/api/_cap/permission.v1/authorize", nil)
		if rec.Code != 403 || errCode(t, rec) != "capability_reserved" || !strings.Contains(rec.Body.String(), "permission.v1 is reserved for plugins and core") {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
	t.Run("plugin", func(t *testing.T) {
		rec := do(build(t), "POST", "/_kigumi/cap/permission.v1/authorize", bearer("app"))
		if rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		if e := decodeEcho(t, rec); e.Path != "/_kigumi/cap/permission.v1/authorize" {
			t.Errorf("path %q", e.Path)
		}
	})
	t.Run("too large", func(t *testing.T) {
		req := httptest.NewRequest("POST", "/_kigumi/cap/permission.v1/authorize", strings.NewReader(strings.Repeat(" ", maxAuthorizeBody+1)))
		for k, v := range bearer("app") {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		build(t).ServeHTTP(rec, req)
		if rec.Code != 413 || errCode(t, rec) != "too_large" { // not cut short, which reads as malformed
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
}

func TestCapabilityLogLevel(t *testing.T) {
	// requestLevel returns the level of the "proxied request" record.
	requestLevel := func(t *testing.T, method, target string, hdr func(env) map[string]string) string {
		t.Helper()
		var buf bytes.Buffer
		h, env := capSetupLog(t, nil, slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
		buf.Reset() // what core logs as it starts
		do(h, method, target, hdr(env))
		for _, f := range strings.Fields(buf.String()) {
			if lv, ok := strings.CutPrefix(f, "level="); ok {
				return lv
			}
		}
		t.Fatalf("no log record: %q", buf.String())
		return ""
	}
	withIdentity := func(e env) map[string]string {
		tok, err := e.signer.Sign(identity.Identity{Subject: "alice"}, "app", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		h := bearer("app")
		h["X-Kigumi-Identity"] = tok
		return h
	}
	system := func(env) map[string]string { return bearer("app") }
	tests := []struct {
		name, target string
		hdr          func(env) map[string]string
		want         string
	}{
		{"system call", "/_kigumi/cap/catalog.v1/x", system, "DEBUG"},
		{"user call", "/_kigumi/cap/catalog.v1/x", withIdentity, "INFO"},
		{"system client error", "/_kigumi/cap/ghost.v1/x", system, "INFO"},
		{"browser call", "/api/_cap/catalog.v1/problems", func(env) map[string]string { return nil }, "INFO"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := requestLevel(t, "GET", tt.target, tt.hdr); got != tt.want {
				t.Errorf("level %s, want %s", got, tt.want)
			}
		})
	}
	t.Run("system server error", func(t *testing.T) {
		var buf bytes.Buffer
		h, e := capSetupLog(t, nil, slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
		e.reg.SetStopped("catalog")
		do(h, "GET", "/_kigumi/cap/catalog.v1/x", bearer("app"))
		if !strings.Contains(buf.String(), "level=INFO") {
			t.Errorf("want INFO for 5xx: %q", buf.String())
		}
	})
}

// An x-kigumi-anonymous operation goes through without authentication, as
// nobody's whoever calls: no identity, cookie or caller's Authorization
// reaches the provider, which still learns the client's address. Other
// operations still need a signed-in caller.
func TestBrowserCapabilityAnonymous(t *testing.T) {
	build := func(t *testing.T, auth Authenticator, limits RateLimits) http.Handler {
		t.Helper()
		_, env := setup(t, nil, spec{name: "tokens", mount: "/tokens", provides: []string{"cli-login.v1"}}, spec{name: "cat", mount: "/cat", provides: []string{"catalog.v1"}})
		e, _ := env.reg.Get("tokens")
		e.Token = "tok-tokens"
		return New(Options{Registry: env.reg, Signer: env.signer, Auth: auth, RateLimits: limits})
	}
	for _, auth := range []Authenticator{fixedAuth{"alice"}, failAuth{}, AnonymousAuth{}} {
		h := build(t, auth, RateLimits{})
		for _, op := range []string{"start", "token", "logout"} {
			rec := do(h, "POST", "/api/_cap/cli-login.v1/"+op, map[string]string{
				"Authorization": "Bearer user-token", "Cookie": "kigumi_session=s; other=1",
				"X-Kigumi-Identity": "forged", "X-Forwarded-For": "203.0.113.9",
			})
			if rec.Code != 200 {
				t.Fatalf("%T %s: %d %s", auth, op, rec.Code, rec.Body)
			}
			e := decodeEcho(t, rec)
			if e.Path != "/_kigumi/cap/cli-login.v1/"+op {
				t.Errorf("path %q", e.Path)
			}
			for _, h := range []string{"X-Kigumi-Identity", "X-Kigumi-Caller", "Cookie"} {
				if v, ok := e.Headers[h]; ok {
					t.Errorf("%T %s: %s %v crossed", auth, op, h, v)
				}
			}
			if got := e.Headers["Authorization"]; len(got) != 1 || got[0] != "Bearer tok-tokens" {
				t.Errorf("authorization %v, want the provider's token only", got)
			}
			if got := e.Headers["X-Forwarded-For"]; len(got) != 1 || got[0] != "192.0.2.1" {
				t.Errorf("x-forwarded-for %v", got)
			}
		}
	}
	// The catalog's operations are not anonymous: nobody signed in is 401.
	h := build(t, AnonymousAuth{}, RateLimits{})
	if rec := do(h, "GET", "/api/_cap/catalog.v1/entities", nil); rec.Code != 401 {
		t.Errorf("catalog without sign-in: %d %s", rec.Code, rec.Body)
	}
	// A login operation takes only the method its contract lists.
	if rec := do(h, "GET", "/api/_cap/cli-login.v1/start", nil); rec.Code != 405 {
		t.Errorf("GET start: %d", rec.Code)
	}
	if ok, _, anonymous, _ := browserAllows("catalog.v1", "GET", "/entities"); !ok || anonymous {
		t.Errorf("catalog.v1 entities: allowed %v, anonymous %v", ok, anonymous)
	}
	// They are limited as anonymous callers, by address, even for a
	// signed-in caller.
	h = build(t, fixedAuth{"alice"}, RateLimits{Anonymous: Rate{PerMinute: 60, Burst: 1}})
	if rec := do(h, "POST", "/api/_cap/cli-login.v1/start", nil); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec := do(h, "POST", "/api/_cap/cli-login.v1/token", nil)
	if rec.Code != http.StatusTooManyRequests || errCode(t, rec) != "rate_limited" {
		t.Errorf("second call: %d %s", rec.Code, rec.Body)
	}
	// A webhook (x-kigumi-webhook) has a limit of its own: a git host's
	// webhooks neither spend nor wait on the anonymous one.
	if !browserWebhook("scm.v1", "POST", "/hosts/github/hooks") || browserWebhook("scm.v1", "POST", "/hosts/github/events") {
		t.Error("scm.v1's hooks are the webhook operation, events not")
	}
	h = build(t, AnonymousAuth{}, RateLimits{Anonymous: Rate{PerMinute: 60, Burst: 1}, Webhook: Rate{PerMinute: 60, Burst: 2}})
	for i := range 3 {
		rec := do(h, "POST", "/api/_cap/scm.v1/hosts/github/hooks", nil)
		if limited := rec.Code == http.StatusTooManyRequests; limited != (i == 2) {
			t.Errorf("webhook %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	if rec := do(h, "POST", "/api/_cap/cli-login.v1/start", nil); rec.Code == http.StatusTooManyRequests {
		t.Errorf("webhooks spent the anonymous limit: %d", rec.Code)
	}
}

// A provider's Set-Cookie on an anonymous operation's answer is dropped, as
// a call that is nobody's neither starts nor ends a session; other
// operations' answers pass it on as before.
func TestBrowserCapabilityAnonymousDropsSetCookie(t *testing.T) {
	_, env := setup(t, nil, spec{name: "tokens", mount: "/tokens", provides: []string{"cli-login.v1"}}, spec{name: "cat", mount: "/cat", provides: []string{"catalog.v1"}})
	cookies := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "provider", Value: "1", Path: "/"})
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	}))
	t.Cleanup(cookies.Close)
	for _, n := range []string{"tokens", "cat"} {
		c, err := plugin.NewURLClient(n, cookies.URL, "tok-"+n)
		if err != nil {
			t.Fatal(err)
		}
		e, _ := env.reg.Get(n)
		e.Client = c
	}
	h := New(Options{Registry: env.reg, Signer: env.signer, Auth: fixedAuth{"alice"}})
	if rec := do(h, "POST", "/api/_cap/cli-login.v1/start", nil); rec.Code != 200 || rec.Header().Values("Set-Cookie") != nil {
		t.Errorf("anonymous: %d Set-Cookie %v", rec.Code, rec.Header().Values("Set-Cookie"))
	}
	if rec := do(h, "GET", "/api/_cap/catalog.v1/entities", nil); rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Set-Cookie"), "provider=1") {
		t.Errorf("signed in: %d Set-Cookie %v", rec.Code, rec.Header().Values("Set-Cookie"))
	}
}

// TestCapMetrics: each capability call counts as an edge from its caller,
// a plugin or the browser, to its provider.
func TestCapMetrics(t *testing.T) {
	h, _ := capSetup(t, nil)
	do(h, "GET", "/_kigumi/cap/catalog.v1/x", bearer("app"))
	do(h, "GET", "/_kigumi/cap/catalog.v1/x", bearer("app"))
	do(h, "GET", "/_kigumi/cap/catalog.v1/x", bearer("other")) // undeclared: no provider, no edge
	text := scrape(t, h)
	if want := `kigumi_cap_requests_total{caller="app",capability="catalog.v1",code="200",provider="catalog"} 2`; !strings.Contains(text, want) {
		t.Errorf("missing %s in\n%s", want, text)
	}
	if strings.Contains(text, `caller="other"`) {
		t.Error("a refused call is an edge")
	}
}

// A plugin's call made for no user is made as the plugin, except the trust
// root's, the providers of auth.v1, permission.v1 and catalog.v1, which stay
// plain system calls.
func TestPluginOwnIdentity(t *testing.T) {
	g, err := graph.Resolve([]graph.Node{
		{Name: "catalog", Provides: []string{"catalog.v1"}, Optional: []string{"picker.v1"}, Mount: "/catalog"},
		{Name: "rbac", Provides: []string{"permission.v1"}, Optional: []string{"catalog.v1"}, Mount: "/rbac"},
		{Name: "app", Provides: []string{"picker.v1"}, Requires: []string{"catalog.v1"}, Mount: "/app"},
	})
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	for _, n := range []string{"catalog", "rbac", "app"} {
		c, err := plugin.NewURLClient(n, echoServer(t).URL, "tok-"+n)
		if err != nil {
			t.Fatal(err)
		}
		e := &registry.Entry{Name: n, Mount: "/" + n, Client: c, Token: "tok-" + n}
		switch n {
		case "catalog":
			e.Optional = []string{"picker.v1"}
		case "rbac":
			e.Optional = []string{"catalog.v1"}
		case "app":
			e.Requires = []string{"catalog.v1"}
		}
		reg.Add(e)
		reg.SetHealth(n, true, nil)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	h := New(Options{Registry: reg, Signer: signer})
	subject := func(caller, path string) string {
		t.Helper()
		e := decodeEcho(t, do(h, "GET", path, bearer(caller)))
		got := e.Headers["X-Kigumi-Identity"]
		if len(got) == 0 {
			return ""
		}
		id, err := signer.Verify(got[0], time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return id.Subject
	}
	if got := subject("app", "/_kigumi/cap/catalog.v1/x"); got != "plugin:default/app" {
		t.Errorf("app: %q", got)
	}
	if got := subject("rbac", "/_kigumi/cap/catalog.v1/x"); got != "" {
		t.Errorf("rbac, the permission provider: %q", got)
	}
	if got := subject("catalog", "/_kigumi/cap/picker.v1@app/x"); got != "" {
		t.Errorf("catalog: %q", got)
	}
	// Providers learn whether the caller is in the trust root from core
	// alone: a plugin cannot claim it.
	trusted := func(caller, path string) string {
		t.Helper()
		hdr := bearer(caller)
		hdr[plugin.TrustRootHeader] = "true"
		return strings.Join(decodeEcho(t, do(h, "GET", path, hdr)).Headers[plugin.TrustRootHeader], ",")
	}
	if got := trusted("app", "/_kigumi/cap/catalog.v1/x"); got != "" {
		t.Errorf("app claimed the trust root: %q", got)
	}
	if got := trusted("rbac", "/_kigumi/cap/catalog.v1/x"); got != "true" {
		t.Errorf("rbac: %q", got)
	}
	if got := trusted("catalog", "/_kigumi/cap/picker.v1@app/x"); got != "true" {
		t.Errorf("catalog: %q", got)
	}
}

// A capability whose contract names its callers (x-kigumi-callers) takes
// calls from their providers alone, made as no one, however another plugin
// declares it.
func TestCapabilityCallers(t *testing.T) {
	g, err := graph.Resolve([]graph.Node{
		{Name: "vault", Provides: []string{"secret-store.v1"}, Mount: "/vault"},
		{Name: "secrets", Provides: []string{"secrets.v1"}, Optional: []string{"secret-store.v1"}, Mount: "/secrets"},
		{Name: "nosy", Optional: []string{"secret-store.v1"}, Mount: "/nosy"},
	})
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	for _, n := range []string{"vault", "secrets", "nosy"} {
		c, err := plugin.NewURLClient(n, echoServer(t).URL, "tok-"+n)
		if err != nil {
			t.Fatal(err)
		}
		e := &registry.Entry{Name: n, Mount: "/" + n, Client: c, Token: "tok-" + n}
		if n != "vault" {
			e.Optional = []string{"secret-store.v1"}
		}
		reg.Add(e)
		reg.SetHealth(n, true, nil)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	h := New(Options{Registry: reg, Signer: signer})
	const path = "/_kigumi/cap/secret-store.v1@vault/connections"
	e := decodeEcho(t, do(h, "GET", path, bearer("secrets")))
	if got := e.Headers["X-Kigumi-Caller"]; len(got) != 1 || got[0] != "secrets" || len(e.Headers["X-Kigumi-Identity"]) != 0 {
		t.Errorf("the secrets.v1 provider: %v", e.Headers)
	}
	if rec := do(h, "GET", path, bearer("nosy")); rec.Code != 403 || errCode(t, rec) != "caller_not_allowed" {
		t.Errorf("another plugin: %d %s", rec.Code, rec.Body)
	}
}

// A webhook's sender may hold its shared secret only in Authorization, as
// a registry does: it reaches the provider as X-Kigumi-Webhook-Authorization,
// never as Authorization, and only for an x-kigumi-webhook operation.
func TestWebhookAuthorization(t *testing.T) {
	_, env := setup(t, nil, spec{name: "scm", mount: "/scm", provides: []string{"scm.v1"}}, spec{name: "tokens", mount: "/tokens", provides: []string{"cli-login.v1"}})
	for _, n := range []string{"scm", "tokens"} {
		e, _ := env.reg.Get(n)
		e.Token = "tok-" + n
	}
	h := New(Options{Registry: env.reg, Signer: env.signer, Auth: AnonymousAuth{}})
	hdr := map[string]string{"Authorization": "Basic c2VjcmV0", "X-Kigumi-Webhook-Authorization": "forged"}
	e := decodeEcho(t, do(h, "POST", "/api/_cap/scm.v1/hosts/harbor/hooks", hdr))
	if got := e.Headers["X-Kigumi-Webhook-Authorization"]; len(got) != 1 || got[0] != "Basic c2VjcmV0" {
		t.Errorf("webhook: %v", got)
	}
	if got := e.Headers["Authorization"]; len(got) != 1 || got[0] != "Bearer tok-scm" {
		t.Errorf("authorization %v, want the provider's token only", got)
	}
	e = decodeEcho(t, do(h, "POST", "/api/_cap/cli-login.v1/start", hdr))
	if v, ok := e.Headers["X-Kigumi-Webhook-Authorization"]; ok {
		t.Errorf("not a webhook, yet %v crossed", v)
	}
}
