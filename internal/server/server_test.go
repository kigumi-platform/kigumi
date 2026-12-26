package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

type echoed struct {
	Method  string              `json:"method"`
	Path    string              `json:"path"`
	Query   string              `json:"query"`
	Headers map[string][]string `json:"headers"`
}

type spec struct {
	name, mount string
	nav         *manifest.Nav
	entry       string
	suffix      string // appended to the plugin server URL (base path)
	nested      bool   // registered without the graph (which forbids nested mounts)
	provides    []string
}

type env struct {
	reg    *registry.Registry
	signer *identity.Signer
}

func echoServer(t *testing.T) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if route := r.Header.Get("X-Test-Route"); route != "" {
			w.Header().Set("X-Kigumi-Route", route) // as the SDK middleware names it
		}
		_ = json.NewEncoder(w).Encode(echoed{r.Method, r.URL.Path, r.URL.RawQuery, r.Header})
	}))
	t.Cleanup(s.Close)
	return s
}

func setup(t *testing.T, auth Authenticator, specs ...spec) (http.Handler, env) {
	t.Helper()
	var nodes []graph.Node
	for _, s := range specs {
		if !s.nested {
			nodes = append(nodes, graph.Node{Name: s.name, Mount: s.mount, Provides: s.provides})
		}
	}
	g, err := graph.Resolve(nodes)
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	for _, s := range specs {
		srv := echoServer(t)
		c, err := plugin.NewURLClient(s.name, srv.URL+s.suffix, "tok-"+s.name)
		if err != nil {
			t.Fatal(err)
		}
		m := &manifest.Manifest{Version: "1.0.0", Provides: s.provides}
		if s.nav != nil {
			m.UI = &manifest.UI{Entry: s.entry, Nav: s.nav}
		}
		reg.Add(&registry.Entry{Name: s.name, Mount: s.mount, Manifest: m, Client: c})
		reg.SetHealth(s.name, true, nil)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	h := New(Options{Registry: reg, Signer: signer, Auth: withGuest(auth, true)})
	return h, env{reg, signer}
}

func do(h http.Handler, method, target string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	checkSpec(method, req.URL.Path, rec)
	return rec
}

func decodeEcho(t *testing.T, rec *httptest.ResponseRecorder) echoed {
	t.Helper()
	var e echoed
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return e
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("content-type = %q", ct)
	}
	var b struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	if b.Error.Message == "" {
		t.Error("empty message")
	}
	return b.Error.Code
}

var basic = []spec{
	{name: "catalog", mount: "/catalog", nav: &manifest.Nav{Label: "Catalog", Icon: "book", Order: 20}, entry: "/"},
	{name: "docs", mount: "/docs", nav: &manifest.Nav{Label: "Docs <b>", Icon: "d", Order: 10}, entry: "/index"},
	{name: "plain", mount: "/plain"},
}

func TestCoreEndpoints(t *testing.T) {
	h, e := setup(t, nil, append(basic, spec{name: "login", provides: []string{"auth.v1"}})...)

	t.Run("health ok", func(t *testing.T) {
		rec := do(h, "GET", "/_kigumi/health", nil)
		if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"status":"ok"}` {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
	t.Run("plugins", func(t *testing.T) {
		rec := do(h, "GET", "/_kigumi/plugins", nil)
		var got []registry.PluginState
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got) != 4 || rec.Code != 200 {
			t.Fatalf("%d %v %s", rec.Code, err, rec.Body)
		}
	})
	t.Run("nav", func(t *testing.T) {
		rec := do(h, "GET", "/_kigumi/nav", nil)
		var got []map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 {
			t.Fatalf("got %v", got)
		}
		if got[0]["label"] != "Docs <b>" || got[0]["path"] != "/docs/index" || got[0]["order"] != float64(10) || got[0]["icon"] != "d" {
			t.Errorf("first = %v", got[0])
		}
		if got[1]["path"] != "/catalog/" {
			t.Errorf("second path = %v", got[1]["path"])
		}
	})
	t.Run("jwks", func(t *testing.T) {
		rec := do(h, "GET", "/_kigumi/jwks", nil)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "keys") {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
	t.Run("head", func(t *testing.T) {
		for _, p := range []string{"/_kigumi/health", "/_kigumi/jwks"} {
			if rec := do(h, "HEAD", p, nil); rec.Code != 200 {
				t.Errorf("HEAD %s: %d", p, rec.Code)
			}
		}
		if rec := do(h, "POST", "/_kigumi/health", nil); rec.Code != 404 {
			t.Errorf("POST health: %d", rec.Code)
		}
	})
	t.Run("plugins omit error details", func(t *testing.T) {
		e.reg.SetHealth("plain", false, errors.New("dial unix /run/kg/plain.sock: refused"))
		defer e.reg.SetHealth("plain", true, nil)
		rec := do(h, "GET", "/_kigumi/plugins", nil)
		if strings.Contains(rec.Body.String(), "lastError") || strings.Contains(rec.Body.String(), "plain.sock") {
			t.Errorf("error detail served: %s", rec.Body)
		}
	})
	t.Run("unknown core path", func(t *testing.T) {
		if rec := do(h, "GET", "/_kigumi/nope", nil); rec.Code != 404 || errCode(t, rec) != "not_found" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
	t.Run("health degraded", func(t *testing.T) {
		e.reg.SetHealth("plain", false, errors.New("boom"))
		rec := do(h, "GET", "/_kigumi/health", nil)
		var b struct {
			Status  string
			Plugins map[string]string
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
			t.Fatal(err)
		}
		if rec.Code != 200 || b.Status != "degraded" || b.Plugins["plain"] != "unhealthy" || b.Plugins["catalog"] != "ready" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		// Without sign-in core can take no traffic.
		e.reg.SetHealth("login", false, errors.New("boom"))
		if rec := do(h, "GET", "/_kigumi/health", nil); rec.Code != 503 || !strings.Contains(rec.Body.String(), `"unavailable"`) {
			t.Fatalf("sign-in down: %d %s", rec.Code, rec.Body)
		}
	})
}

func TestNavJoin(t *testing.T) {
	h, _ := setup(t, nil, spec{name: "a", mount: "/a", nav: &manifest.Nav{Label: "A"}, entry: "/x/"})
	rec := do(h, "GET", "/_kigumi/nav", nil)
	if !strings.Contains(rec.Body.String(), `"path":"/a/x/"`) {
		t.Fatal(rec.Body.String())
	}
}

func TestRoot(t *testing.T) {
	h, _ := setup(t, nil, basic...)
	rec := do(h, "GET", "/", nil)
	body := rec.Body.String()
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("%d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	for _, want := range []string{"<title>kigumi</title>", `href="/docs/index"`, "Docs &lt;b&gt;", "Catalog"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %s", want, body)
		}
	}
	if strings.Contains(body, "<b>") {
		t.Error("label not escaped")
	}
}

func TestRouting(t *testing.T) {
	h, _ := setup(t, nil, append([]spec{{name: "deep", mount: "/catalog/docs", nested: true}}, basic...)...)
	tests := []struct {
		name, path, wantPrefix string
		wantPath               string
		code                   int
		plugin                 string
	}{
		{"ui", "/catalog/x/y?a=1", "/catalog", "/catalog/x/y", 200, "catalog"},
		{"mount exact", "/catalog", "/catalog", "/catalog", 200, "catalog"},
		{"longest prefix", "/catalog/docs/a", "/catalog/docs", "/catalog/docs/a", 200, "deep"},
		{"api", "/api/catalog/items?q=z", "/catalog", "/api/catalog/items", 200, "catalog"},
		{"api longest", "/api/catalog/docs/p", "/catalog/docs", "/api/catalog/docs/p", 200, "deep"},
		{"segment boundary", "/catalogue", "", "", 404, ""},
		{"api alone", "/api", "", "", 404, ""},
		{"api unmatched", "/api/zzz", "", "", 404, ""},
		{"unknown", "/zzz", "", "", 404, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(h, "GET", tt.path, nil)
			if rec.Code != tt.code {
				t.Fatalf("code %d: %s", rec.Code, rec.Body)
			}
			if tt.code == 404 {
				if errCode(t, rec) != "not_found" {
					t.Error("code")
				}
				return
			}
			e := decodeEcho(t, rec)
			if e.Path != tt.wantPath {
				t.Errorf("path %q", e.Path)
			}
			if got := e.Headers["X-Forwarded-Prefix"]; len(got) != 1 || got[0] != tt.wantPrefix {
				t.Errorf("prefix %v", got)
			}
		})
	}

	t.Run("query preserved", func(t *testing.T) {
		e := decodeEcho(t, do(h, "GET", "/api/catalog/items?q=z&b=2", nil))
		if e.Query != "q=z&b=2" {
			t.Errorf("query %q", e.Query)
		}
	})
	t.Run("method preserved", func(t *testing.T) {
		if e := decodeEcho(t, do(h, "POST", "/catalog/x", nil)); e.Method != "POST" {
			t.Error(e.Method)
		}
	})
}

func TestProxyBasePath(t *testing.T) {
	h, _ := setup(t, nil, spec{name: "ext", mount: "/ext", suffix: "/base"})
	if e := decodeEcho(t, do(h, "GET", "/ext/a", nil)); e.Path != "/base/ext/a" {
		t.Errorf("path %q", e.Path)
	}
}

func TestHeaders(t *testing.T) {
	h, _ := setup(t, nil, basic...)
	rec := do(h, "GET", "/catalog/x", map[string]string{
		"Authorization":      "Bearer secret",
		"X-Kigumi-Identity":  "forged",
		"X-Kigumi-Whatever":  "1",
		plugin.TimeoutHeader: "999999999",
		"X-Forwarded-Prefix": "/evil",
		"X-Request-Id":       "abc.DEF_1-2",
	})
	e := decodeEcho(t, rec)
	if _, ok := e.Headers["Authorization"]; ok {
		t.Error("authorization leaked")
	}
	for k := range e.Headers {
		if strings.HasPrefix(k, "X-Kigumi-") && k != "X-Kigumi-Identity" && k != plugin.TimeoutHeader {
			t.Errorf("leaked %s", k)
		}
	}
	if got := e.Headers[plugin.TimeoutHeader]; len(got) != 1 || len(got[0]) > 5 {
		t.Errorf("time limit %v, want core's own", got)
	}
	if got := e.Headers["X-Kigumi-Identity"]; len(got) != 1 || got[0] == "forged" {
		t.Errorf("identity %v, want core's own token", got)
	}
	if got := e.Headers["X-Forwarded-Prefix"]; len(got) != 1 || got[0] != "/catalog" {
		t.Errorf("prefix %v", got)
	}
	if got := e.Headers["X-Request-Id"]; len(got) != 1 || got[0] != "abc.DEF_1-2" {
		t.Errorf("rid %v", got)
	}
	if rec.Header().Get("X-Request-Id") != "abc.DEF_1-2" {
		t.Error("response rid")
	}
}

func TestTrailersStripped(t *testing.T) {
	var got http.Header
	var gotTrailer http.Header
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		got, gotTrailer = r.Header.Clone(), r.Trailer.Clone()
	}))
	defer up.Close()
	c, _ := plugin.NewURLClient("app", up.URL, "tok")
	g, _ := graph.Resolve([]graph.Node{{Name: "app", Mount: "/app"}})
	reg := registry.New(g)
	reg.Add(&registry.Entry{Name: "app", Mount: "/app", Manifest: &manifest.Manifest{Version: "1"}, Client: c})
	reg.SetHealth("app", true, nil)
	signer, _ := identity.GenerateSigner()
	h := New(Options{Registry: reg, Signer: signer, Auth: withGuest(nil, true)})

	req := httptest.NewRequest("POST", "/app/x", strings.NewReader("body"))
	req.Header.Set("Trailer", "X-Kigumi-Identity, X-Other")
	req.ContentLength = -1 // chunked, the only encoding that carries trailers
	req.Trailer = http.Header{"X-Kigumi-Identity": {"forged"}, "X-Other": {"1"}}
	h.ServeHTTP(httptest.NewRecorder(), req)

	if got == nil {
		t.Fatal("request did not reach the plugin")
	}
	if gotTrailer.Get("X-Other") != "1" {
		t.Fatalf("control: trailer X-Other = %q, trailers are not being forwarded", gotTrailer.Get("X-Other"))
	}
	for k := range gotTrailer {
		if strings.HasPrefix(k, "X-Kigumi-") {
			t.Errorf("trailer %s reached the plugin", k)
		}
	}
	if strings.Contains(got.Get("Trailer"), "X-Kigumi") {
		t.Errorf("Trailer announcement %q reached the plugin", got.Get("Trailer"))
	}
}

func TestStartingMounts(t *testing.T) {
	g, err := graph.Resolve([]graph.Node{{Name: "up", Mount: "/up"}, {Name: "later", Mount: "/later"}})
	if err != nil {
		t.Fatal(err)
	}
	// The graph rejects nested mounts, so add one by hand to check that a
	// pending mount wins over a registered parent.
	g.Mounts["/up/nested"] = "nested"
	reg := registry.New(g)
	c, _ := plugin.NewURLClient("up", echoServer(t).URL, "tok")
	reg.Add(&registry.Entry{Name: "up", Mount: "/up", Manifest: &manifest.Manifest{Version: "1"}, Client: c})
	reg.SetHealth("up", true, nil)
	signer, _ := identity.GenerateSigner()
	h := New(Options{Registry: reg, Signer: signer, Auth: withGuest(nil, true)})

	tests := []struct {
		name, path string
		code       int
		err        string
	}{
		{"pending mount", "/later/x", 503, "starting"},
		{"pending mount root", "/later", 503, "starting"},
		{"pending api", "/api/later/x", 503, "starting"},
		{"registered", "/up/x", 200, ""},
		{"pending nested under registered", "/up/nested/x", 503, "starting"},
		{"pending nested api", "/api/up/nested", 503, "starting"},
		{"similar prefix", "/laterx", 404, "not_found"},
		{"unknown", "/zzz", 404, "not_found"},
		{"unknown api", "/api/zzz", 404, "not_found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(h, "GET", tt.path, nil)
			if rec.Code != tt.code || (tt.err != "" && errCode(t, rec) != tt.err) {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestRequestID(t *testing.T) {
	h, _ := setup(t, nil, basic...)
	for _, in := range []string{"", "bad id!", strings.Repeat("a", 129)} {
		rec := do(h, "GET", "/catalog/x", map[string]string{"X-Request-Id": in})
		got := decodeEcho(t, rec).Headers["X-Request-Id"]
		if len(got) != 1 || len(got[0]) != 32 || got[0] == in {
			t.Errorf("in %q: got %v", in, got)
		}
		if rec.Header().Get("X-Request-Id") != got[0] {
			t.Error("response header differs")
		}
	}
}

func TestIdentity(t *testing.T) {
	t.Run("anonymous replaces forged with guest", func(t *testing.T) {
		h, env := setup(t, nil, basic...)
		e := decodeEcho(t, do(h, "GET", "/catalog/x", map[string]string{"X-Kigumi-Identity": "forged"}))
		id := forwardedIdentity(t, env.signer, e.Headers)
		if id == nil || !id.Guest {
			t.Errorf("got %+v, want guest", id)
		}
	})
	t.Run("fixed user signed with audience", func(t *testing.T) {
		h, env := setup(t, fixedAuth{"alice"}, basic...)
		e := decodeEcho(t, do(h, "GET", "/api/docs/x", nil))
		tok := e.Headers["X-Kigumi-Identity"]
		if len(tok) != 1 {
			t.Fatalf("headers %v", e.Headers)
		}
		id, err := env.signer.Verify(tok[0], time.Now())
		if err != nil || id.Subject != "alice" {
			t.Fatalf("%v %v", id, err)
		}
		var c jwt.RegisteredClaims
		if _, _, err := jwt.NewParser().ParseUnverified(tok[0], &c); err != nil {
			t.Fatal(err)
		}
		if len(c.Audience) != 1 || c.Audience[0] != "docs" {
			t.Errorf("aud %v", c.Audience)
		}
	})
}

// fixedAuth authenticates every request as the given subject.
type fixedAuth struct{ sub string }

func (f fixedAuth) Authenticate(*http.Request) (*identity.Identity, error) {
	return &identity.Identity{Subject: f.sub}, nil
}

// scopedAuth authenticates every request as sub with scopes.
type scopedAuth struct {
	sub    string
	scopes []string
}

func (f scopedAuth) Authenticate(*http.Request) (*identity.Identity, error) {
	return &identity.Identity{Subject: f.sub, Scopes: f.scopes}, nil
}

type failAuth struct{}

func (failAuth) Authenticate(*http.Request) (*identity.Identity, error) {
	return nil, errors.New("nope")
}

func TestErrors(t *testing.T) {
	t.Run("auth unavailable", func(t *testing.T) {
		h, _ := setup(t, failAuth{}, basic...)
		rec := do(h, "GET", "/catalog/x", nil)
		if rec.Code != 503 || errCode(t, rec) != "auth_unavailable" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		// core endpoints stay open
		if rec := do(h, "GET", "/_kigumi/plugins", nil); rec.Code != 200 {
			t.Errorf("plugins %d", rec.Code)
		}
	})
	t.Run("unavailable", func(t *testing.T) {
		h, e := setup(t, nil, basic...)
		e.reg.SetHealth("plain", false, nil)
		rec := do(h, "GET", "/plain/x", nil)
		if rec.Code != 503 || errCode(t, rec) != "plugin_unavailable" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		e.reg.SetStopped("plain")
		if rec := do(h, "GET", "/plain/x", nil); rec.Code != 503 {
			t.Errorf("stopped %d", rec.Code)
		}
		// A browser opening a page gets a page; a script or an API client
		// the error body.
		page := map[string]string{"Accept": "text/html,application/xhtml+xml,*/*;q=0.8"}
		rec = do(h, "GET", "/plain/x", page)
		if rec.Code != 503 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") || !strings.Contains(rec.Body.String(), "not available right now") {
			t.Errorf("page: %d %s %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
		}
		for _, c := range []struct {
			method, path string
			hdr          map[string]string
		}{
			{"GET", "/plain/x", map[string]string{"Accept": "*/*"}},
			{"GET", "/api/plain/x", page},
			{"POST", "/plain/x", page},
		} {
			if rec := do(h, c.method, c.path, c.hdr); rec.Code != 503 || errCode(t, rec) != "plugin_unavailable" {
				t.Errorf("%s %s: %d %s", c.method, c.path, rec.Code, rec.Body)
			}
		}
	})
	t.Run("degraded still proxies", func(t *testing.T) {
		g, _ := graph.Resolve([]graph.Node{
			{Name: "base", Provides: []string{"x.v1"}, Mount: "/base"},
			{Name: "top", Requires: []string{"x.v1"}, Mount: "/top"},
		})
		reg := registry.New(g)
		srv := echoServer(t)
		for _, n := range []string{"base", "top"} {
			c, _ := plugin.NewURLClient(n, srv.URL, "t")
			en := &registry.Entry{Name: n, Mount: "/" + n, Client: c}
			if n == "top" {
				en.Requires = []string{"x.v1"}
			}
			reg.Add(en)
		}
		reg.SetHealth("top", true, nil)
		reg.SetHealth("base", false, nil)
		if reg.Status("top") != registry.StatusDegraded {
			t.Fatal("setup")
		}
		sg, _ := identity.GenerateSigner()
		if rec := do(New(Options{Registry: reg, Signer: sg, Auth: withGuest(nil, true)}), "GET", "/top/a", nil); rec.Code != 200 {
			t.Fatalf("%d", rec.Code)
		}
	})
	t.Run("unreachable", func(t *testing.T) {
		signer, _ := identity.GenerateSigner()
		dead := httptest.NewServer(http.NotFoundHandler())
		url := dead.URL
		dead.Close()
		c, _ := plugin.NewURLClient("dead", url, "t")
		g, _ := graph.Resolve([]graph.Node{{Name: "dead", Mount: "/dead"}})
		reg := registry.New(g)
		reg.Add(&registry.Entry{Name: "dead", Mount: "/dead", Client: c})
		reg.SetHealth("dead", true, nil)
		h := New(Options{Registry: reg, Signer: signer, Auth: withGuest(nil, true)})
		rec := do(h, "GET", "/dead/x", nil)
		if rec.Code != 502 || errCode(t, rec) != "plugin_unreachable" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
}

func TestMetrics(t *testing.T) {
	h, e := setup(t, nil, basic...)
	do(h, "GET", "/catalog/a", nil)
	do(h, "GET", "/catalog/b", nil)
	do(h, "GET", "/zzz", nil)
	e.reg.SetHealth("plain", false, nil)
	e.reg.SetProbe("catalog", plugin.Probe{Ready: true, Answered: true, Conditions: []plugin.Condition{{Type: "Synced", Status: "False"}}})
	do(h, "GET", "/plain/a", nil)                  // 503 from core: plugin not available
	do(h, "GET", "/_kigumi/cap/catalog.v1/x", nil) // 401 from core: no plugin token

	text := scrape(t, h)
	for _, want := range []string{
		`kigumi_requests_total{code="200",plugin="catalog",route=""} 2`,
		`kigumi_request_duration_seconds_count{plugin="catalog",route=""} 2`,
		`kigumi_plugin_up{plugin="catalog"} 1`,
		`kigumi_plugin_up{plugin="plain"} 0`,
		`kigumi_plugin_status{plugin="catalog",status="ready"} 1`,
		`kigumi_plugin_status{plugin="catalog",status="degraded"} 0`,
		`kigumi_plugin_status{plugin="plain",status="ready"} 0`,
		`kigumi_plugin_condition{plugin="catalog",severity="Error",status="False",type="Synced"} 1`,
		`kigumi_plugin_condition{plugin="catalog",severity="Error",status="True",type="Synced"} 0`,
		`kigumi_plugin_condition{plugin="catalog",severity="Error",status="Unknown",type="Synced"} 0`,
		`kigumi_plugin_breaker_state{plugin="catalog",state="closed"} 1`,
		`kigumi_plugin_breaker_state{plugin="catalog",state="open"} 0`,
		// From 0 before anything happens, so increase() sees the first one.
		`kigumi_plugin_breaker_trips_total{plugin="plain"} 0`,
		`kigumi_plugin_restarts_total{plugin="plain",reason="LivenessFailed"} 0`,
		`kigumi_rate_limited_total{kind="metrics_token"} 0`,
		`kigumi_plugin_requests_refused_total{plugin="catalog",reason="busy"} 0`,
		// Core counts all it takes by its own pattern, its answers too.
		`kigumi_http_requests_total{code="200",route="/"} 2`,
		`kigumi_http_requests_total{code="503",route="/"} 1`,
		`kigumi_http_requests_total{code="401",route="/_kigumi/cap/"} 1`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s in\n%s", want, text)
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "kigumi_requests_total") && !strings.HasPrefix(line, "kigumi_request_duration") {
			continue
		}
		for _, bad := range []string{`plugin=""`, `plugin="unknown"`, `code="401"`, `code="503"`, `code="404"`} {
			if strings.Contains(line, bad) {
				t.Errorf("a request core answered itself was counted as plugin traffic (%s): %s", bad, line)
			}
		}
	}
}

func scrape(t *testing.T, h http.Handler) string {
	t.Helper()
	rec := do(h, "GET", "/_kigumi/metrics", nil)
	if rec.Code != 200 {
		t.Fatalf("metrics: %d %s", rec.Code, rec.Body)
	}
	body, _ := io.ReadAll(rec.Body)
	return string(body)
}

// TestRouteMetrics: a plugin's X-Kigumi-Route labels its requests and never
// reaches the client; what is not a pattern, and routes past the cap, are
// "other".
func TestRouteMetrics(t *testing.T) {
	h, _ := setup(t, nil, basic...)
	route := func(r string) map[string]string { return map[string]string{"X-Test-Route": r} }
	rec := do(h, "GET", "/catalog/things/1", route("GET /things/{id}"))
	if rec.Code != 200 || rec.Header().Get("X-Kigumi-Route") != "" {
		t.Fatalf("%d, route header passed: %q", rec.Code, rec.Header().Get("X-Kigumi-Route"))
	}
	do(h, "GET", "/catalog/things/2", route("GET /things/{id}"))
	do(h, "GET", "/catalog/x", route("GET /things/1?secret=yes")) // not a pattern
	do(h, "GET", "/catalog/x", route(strings.Repeat("/a", 200)))  // too long
	for i := range maxRoutes + 5 {
		do(h, "GET", "/docs/x", route(fmt.Sprintf("GET /r%d", i)))
	}
	text := scrape(t, h)
	for _, want := range []string{
		`kigumi_requests_total{code="200",plugin="catalog",route="GET /things/{id}"} 2`,
		`kigumi_requests_total{code="200",plugin="catalog",route="other"} 2`,
		`kigumi_requests_total{code="200",plugin="docs",route="GET /r63"} 1`,
		`kigumi_requests_total{code="200",plugin="docs",route="other"} 5`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(text, "secret") || strings.Contains(text, `route="GET /r64"`) {
		t.Error("a route that is not a pattern, or past the cap, is counted apart")
	}
}

// TestMetricsGuard: with a token the scrape needs it; with an address of
// their own core's listener has no metrics.
func TestMetricsGuard(t *testing.T) {
	g, _ := graph.Resolve(nil)
	reg := registry.New(g)
	signer, _ := identity.GenerateSigner()
	const tok = "scrape-token-0123456789"
	h := New(Options{Registry: reg, Signer: signer, Auth: withGuest(nil, true), MetricsToken: tok})
	for hdr, code := range map[string]int{"": 401, "Bearer nope": 401, "Bearer " + tok: 200} {
		rec := do(h, "GET", "/_kigumi/metrics", map[string]string{"Authorization": hdr})
		if rec.Code != code {
			t.Errorf("%q: %d", hdr, rec.Code)
		}
	}
	h = New(Options{Registry: reg, Signer: signer, Auth: withGuest(nil, true), MetricsElsewhere: true})
	if rec := do(h, "GET", "/_kigumi/metrics", nil); rec.Code != 404 {
		t.Errorf("core's listener answered metrics kept elsewhere: %d", rec.Code)
	}
	m := Metrics(h)
	for _, p := range []string{"/metrics", "/_kigumi/metrics"} {
		if rec := do(m, "GET", p, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "kigumi_http_requests_total") {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("GET", "/_kigumi/health", nil))
	if rec.Code != 404 {
		t.Errorf("the metrics address serves more: %d", rec.Code)
	}
}

// TestScrapeLimits: a scrape beyond maxScrapes at once is refused, and an
// address that sent too many wrong tokens is refused before its token is
// looked at, until it may try again; others are not.
func TestScrapeLimits(t *testing.T) {
	g, _ := graph.Resolve(nil)
	reg := registry.New(g)
	signer, _ := identity.GenerateSigner()
	const tok = "scrape-token-0123456789"
	h := New(Options{Registry: reg, Signer: signer, Auth: withGuest(nil, true), MetricsToken: tok})
	s := h.(*handler).s
	now := time.Now()
	s.scrapeFails.now = func() time.Time { return now }
	scrape := func(ip, token string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/_kigumi/metrics", nil)
		r.RemoteAddr = ip + ":1234"
		r.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	for range maxScrapes {
		s.scrapes <- struct{}{}
	}
	if rec := scrape("192.0.2.1", tok); rec.Code != 429 || rec.Header().Get("Retry-After") != "1" {
		t.Errorf("a scrape beyond maxScrapes: %d %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	for range maxScrapes {
		<-s.scrapes
	}

	for i := range scrapeTokenFailures.Burst {
		if rec := scrape("192.0.2.9", "wrong"); rec.Code != 401 {
			t.Fatalf("wrong token %d: %d", i, rec.Code)
		}
	}
	for _, token := range []string{"wrong", tok} {
		if rec := scrape("192.0.2.9", token); rec.Code != 429 || rec.Header().Get("Retry-After") != "6" {
			t.Errorf("%s from an address over its wrong tokens: %d %q", token, rec.Code, rec.Header().Get("Retry-After"))
		}
	}
	if rec := scrape("192.0.2.1", tok); rec.Code != 200 {
		t.Errorf("another address: %d", rec.Code)
	}
	now = now.Add(6 * time.Second)
	if rec := scrape("192.0.2.9", tok); rec.Code != 200 {
		t.Errorf("once it may try again: %d", rec.Code)
	}
	body := scrape("192.0.2.1", tok).Body.String()
	for _, want := range []string{`kigumi_rate_limited_total{kind="metrics"} 1`, `kigumi_rate_limited_total{kind="metrics_token"} 2`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
}

func TestBadPath(t *testing.T) {
	h, _ := setup(t, nil, spec{name: "alpha", mount: "/alpha"}, spec{name: "beta", mount: "/beta"})
	for _, p := range []string{
		"/alpha/../_kigumi/x", "/alpha/./x", "//alpha", "/alpha//x",
		"/alpha/%2e%2e/x", "/alpha/%2F..%2Fx", "/api/alpha/../beta/x", "/_kigumi/../alpha",
	} {
		t.Run(p, func(t *testing.T) {
			rec := do(h, "GET", p, nil)
			if rec.Code != 400 || errCode(t, rec) != "bad_path" {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		})
	}
	// Request built with an un-normalized raw path.
	req := httptest.NewRequest("GET", "/x", nil)
	req.URL.Path = "/alpha/../_kigumi/x"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Errorf("raw path: %d", rec.Code)
	}
	for _, p := range []string{"/alpha/", "/alpha", "/api/alpha/x/", "/"} {
		if rec := do(h, "GET", p, nil); rec.Code != 200 {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
}

func TestNavTieBreak(t *testing.T) {
	h, _ := setup(t, nil,
		spec{name: "a", mount: "/a", nav: &manifest.Nav{Label: "Zed", Order: 1}, entry: "/"},
		spec{name: "b", mount: "/b", nav: &manifest.Nav{Label: "Alpha", Order: 1}, entry: "/"})
	var got []navItem
	if err := json.Unmarshal(do(h, "GET", "/_kigumi/nav", nil).Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got[0].Label != "Alpha" {
		t.Errorf("got %v", got)
	}
}

// TestNavConfig: kigumi.yml's nav changes a plugin's entry: its label,
// icon and order, or leaves it out.
func TestNavConfig(t *testing.T) {
	order := 5
	h, e := setup(t, nil,
		spec{name: "a", mount: "/a", nav: &manifest.Nav{Label: "A", Icon: "list", Order: 10}, entry: "/"},
		spec{name: "b", mount: "/b", nav: &manifest.Nav{Label: "B", Order: 20}, entry: "/"},
		spec{name: "c", mount: "/c", nav: &manifest.Nav{Label: "C", Order: 30}, entry: "/"})
	b, _ := e.reg.Get("b")
	b.Nav = &config.Nav{Label: "Bee", Icon: "book", Order: &order}
	c, _ := e.reg.Get("c")
	c.Nav = &config.Nav{Hidden: true}
	var got []navItem
	if err := json.Unmarshal(do(h, "GET", "/_kigumi/nav", nil).Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := []navItem{{Label: "Bee", Icon: "book", Order: 5, Path: "/b/", Plugin: "b"}, {Label: "A", Icon: "list", Order: 10, Path: "/a/", Plugin: "a"}}
	if !slices.Equal(got, want) {
		t.Errorf("nav = %+v, want %+v", got, want)
	}
	if do(h, "GET", "/c/", nil).Code != 200 {
		t.Error("a hidden entry's pages must stay reachable")
	}
}

// A nav item names its plugin and shows the plugin's own badge, as a
// plugin/id ref, unless kigumi.yml gives another or none.
func TestNavBadge(t *testing.T) {
	h, e := setup(t, nil,
		spec{name: "a", mount: "/a", nav: &manifest.Nav{Label: "A", Order: 1, Badge: "mine"}, entry: "/"},
		spec{name: "b", mount: "/b", nav: &manifest.Nav{Label: "B", Order: 2, Badge: "mine"}, entry: "/"},
		spec{name: "c", mount: "/c", nav: &manifest.Nav{Label: "C", Order: 3}, entry: "/"})
	b, _ := e.reg.Get("b")
	b.Nav = &config.Nav{Badge: config.NoBadge}
	c, _ := e.reg.Get("c")
	c.Nav = &config.Nav{Badge: "a/mine"}
	var got []navItem
	if err := json.Unmarshal(do(h, "GET", "/_kigumi/nav", nil).Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := []navItem{{Label: "A", Order: 1, Path: "/a/", Plugin: "a", Badge: "a/mine"}, {Label: "B", Order: 2, Path: "/b/", Plugin: "b"}, {Label: "C", Order: 3, Path: "/c/", Plugin: "c", Badge: "a/mine"}}
	if !slices.Equal(got, want) {
		t.Errorf("nav = %+v, want %+v", got, want)
	}
}

func TestPublicPaths(t *testing.T) {
	h, e := setup(t, failAuth{}, spec{name: "docs", mount: "/docs"})
	d, _ := e.reg.Get("docs")
	d.Manifest.Public = []string{"/assets/"}

	t.Run("served without a user and with allowlisted headers only", func(t *testing.T) {
		rec := do(h, "GET", "/docs/assets/app.js?v=1", map[string]string{"Cookie": "kigumi_session=x", "Accept": "*/*"})
		if rec.Code != 200 || rec.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("%d %v", rec.Code, rec.Header())
		}
		got := decodeEcho(t, rec)
		if got.Path != "/docs/assets/app.js" || got.Query != "v=1" {
			t.Errorf("forwarded %s?%s", got.Path, got.Query)
		}
		for k := range got.Headers {
			switch k {
			case "Accept", "Accept-Encoding", "User-Agent", "X-Forwarded-Prefix", "X-Request-Id", plugin.TimeoutHeader:
			default:
				t.Errorf("header %s crossed", k)
			}
		}
	})
	for _, tt := range []struct{ name, method, path string }{
		{"other paths need a user", "GET", "/docs/"},
		{"the prefix itself is not below it", "GET", "/docs/assets"},
		{"only GET and HEAD", "POST", "/docs/assets/x"},
		{"never the API", "GET", "/api/docs/assets/x"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if rec := do(h, tt.method, tt.path, nil); rec.Code == 200 {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		})
	}
	t.Run("plugin down", func(t *testing.T) {
		e.reg.SetHealth("docs", false, nil)
		defer e.reg.SetHealth("docs", true, nil)
		rec := do(h, "GET", "/docs/assets/x", nil)
		if rec.Code != 503 || errCode(t, rec) != "plugin_unavailable" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
}
