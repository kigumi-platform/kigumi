package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// fakePerm is a permission.v1 provider denying plugin.access for deny.
type fakePerm struct {
	deny   map[string]bool
	status int           // 0 means 200
	raw    string        // non-empty replaces the computed body
	short  bool          // answer one result too few
	delay  time.Duration // sleep before answering

	calls atomic.Int32
	mu    sync.Mutex
	last  struct {
		caller, auth, identity string
		perms                  []string
		refs                   []string
	}
}

func (f *fakePerm) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != permissionPath || r.Method != http.MethodPost {
		w.WriteHeader(http.StatusTeapot)
		return
	}
	f.calls.Add(1)
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-r.Context().Done():
			return
		}
	}
	var in struct {
		Checks []struct {
			Permission string `json:"permission"`
			Resource   struct{ Type, Ref string }
		}
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	f.mu.Lock()
	f.last.caller, f.last.auth, f.last.identity = r.Header.Get("X-Kigumi-Caller"), r.Header.Get("Authorization"), r.Header.Get("X-Kigumi-Identity")
	f.last.perms, f.last.refs = nil, nil
	for _, c := range in.Checks {
		f.last.perms = append(f.last.perms, c.Permission)
		f.last.refs = append(f.last.refs, c.Resource.Type+":"+c.Resource.Ref)
	}
	f.mu.Unlock()
	if f.status != 0 {
		w.WriteHeader(f.status)
		return
	}
	if f.raw != "" {
		_, _ = w.Write([]byte(f.raw))
		return
	}
	type result struct {
		Allow  bool   `json:"allow"`
		Reason string `json:"reason"`
	}
	var res []result
	for _, c := range in.Checks {
		res = append(res, result{!f.deny[c.Resource.Type+":"+c.Resource.Ref] && !f.deny["perm:"+c.Permission], "test"})
	}
	if f.short && len(res) > 0 {
		res = res[1:]
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"results": res})
}

type permEnv struct {
	h      http.Handler
	reg    *registry.Registry
	signer *identity.Signer
	pc     *PermissionChecker
	fake   *fakePerm
	now    *time.Time
}

// permSetup builds app and other (with nav), idp (auth.v1, mount /auth, with
// nav) and perm (permission.v1, unless fake is nil).
func permSetup(t *testing.T, fake *fakePerm, guest bool, auth Authenticator) *permEnv {
	t.Helper()
	nodes := []graph.Node{
		{Name: "app", Mount: "/app"}, {Name: "other", Mount: "/other"},
		{Name: "idp", Mount: "/auth", Provides: []string{"auth.v1"}},
	}
	if fake != nil {
		nodes = append(nodes, graph.Node{Name: "perm", Mount: "/perm", Provides: []string{"permission.v1"}})
	}
	g, err := graph.Resolve(nodes)
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	for _, n := range nodes {
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(echoed{r.Method, r.URL.Path, r.URL.RawQuery, r.Header})
		})
		if n.Name == "perm" {
			h = fake
		}
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		c, err := plugin.NewURLClient(n.Name, srv.URL, "tok-"+n.Name)
		if err != nil {
			t.Fatal(err)
		}
		m := &manifest.Manifest{Version: "1.0.0", UI: &manifest.UI{Entry: "/", Nav: &manifest.Nav{Label: n.Name, Order: len(n.Name)}}}
		reg.Add(&registry.Entry{Name: n.Name, Mount: n.Mount, Manifest: m, Client: c, Token: "tok-" + n.Name})
		reg.SetHealth(n.Name, true, nil)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	pc := NewPermissionChecker(reg, signer)
	now := time.Unix(1_000_000, 0)
	pc.now = func() time.Time { return now }
	if auth == nil {
		auth = staticAuth{&identity.Identity{Subject: "user:default/alice", Groups: []string{"group:default/dev"}}}
	}
	h := New(Options{Registry: reg, Signer: signer, Auth: withGuest(auth, guest), Permissions: pc})
	return &permEnv{h, reg, signer, pc, fake, &now}
}

func TestPluginAccessRouting(t *testing.T) {
	tests := []struct {
		name     string
		fake     *fakePerm
		method   string // default GET
		path     string
		want     int
		wantCode string // error code of a JSON answer
		wantHTML string
		calls    int32
	}{
		{name: "ui allowed", fake: &fakePerm{}, path: "/app/x", want: 200, calls: 1},
		{name: "api allowed", fake: &fakePerm{}, path: "/api/app/x", want: 200, calls: 1},
		{name: "ui denied", fake: &fakePerm{deny: map[string]bool{"plugin:app": true}}, path: "/app/x", want: 403, wantHTML: `href="/"`, calls: 1},
		{name: "api denied", fake: &fakePerm{deny: map[string]bool{"plugin:app": true}}, path: "/api/app/x", want: 403, wantCode: "forbidden", calls: 1},
		{name: "other plugin allowed", fake: &fakePerm{deny: map[string]bool{"plugin:app": true}}, path: "/other/x", want: 200, calls: 1},
		{name: "provider 500", fake: &fakePerm{status: 500}, path: "/app/x", want: 503, wantCode: "permission_unavailable", calls: 1},
		{name: "provider 500 api", fake: &fakePerm{status: 500}, path: "/api/app/x", want: 503, wantCode: "permission_unavailable", calls: 1},
		{name: "wrong length", fake: &fakePerm{short: true}, path: "/app/x", want: 503, wantCode: "permission_unavailable", calls: 1},
		{name: "malformed", fake: &fakePerm{raw: `{"results":[{"reason":"x"}]}`}, path: "/app/x", want: 503, wantCode: "permission_unavailable", calls: 1},
		{name: "not json", fake: &fakePerm{raw: `nope`}, path: "/app/x", want: 503, wantCode: "permission_unavailable", calls: 1},
		{name: "no provider", fake: nil, path: "/app/x", want: 503, wantCode: "permission_unavailable"},
		{name: "auth mount exempt", fake: &fakePerm{deny: map[string]bool{"plugin:idp": true}}, path: "/auth/login", want: 200},
		{name: "auth mount exempt api", fake: &fakePerm{status: 500}, path: "/api/auth/x", want: 200},
		{name: "browser permission capability reserved, never reaches the provider", fake: &fakePerm{status: 500}, method: "POST", path: "/api/_cap/permission.v1/authorize", want: 403, wantCode: "capability_reserved"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := permSetup(t, tc.fake, false, nil)
			if tc.method == "" {
				tc.method = "GET"
			}
			rec := do(e.h, tc.method, tc.path, nil)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.want, rec.Body)
			}
			if tc.wantCode != "" {
				if got := errCode(t, rec); got != tc.wantCode {
					t.Errorf("code = %q, want %q", got, tc.wantCode)
				}
			}
			if tc.wantHTML != "" {
				if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") || !strings.Contains(rec.Body.String(), tc.wantHTML) {
					t.Errorf("not the HTML page: %q %q", ct, rec.Body)
				}
			}
			if tc.fake != nil && tc.method == "GET" {
				if got := tc.fake.calls.Load(); got != tc.calls {
					t.Errorf("authorize calls = %d, want %d", got, tc.calls)
				}
			}
		})
	}
}

func TestPluginAccessDeniedNeverReachesPlugin(t *testing.T) {
	fake := &fakePerm{deny: map[string]bool{"plugin:app": true}}
	e := permSetup(t, fake, false, nil)
	rec := do(e.h, "GET", "/app/x", nil)
	if rec.Code != 403 || strings.Contains(rec.Body.String(), `"plugin"`) {
		t.Errorf("denied request reached the plugin: %d %s", rec.Code, rec.Body)
	}
}

func TestPluginAccessCallShape(t *testing.T) {
	fake := &fakePerm{}
	e := permSetup(t, fake, false, nil)
	if rec := do(e.h, "GET", "/app/x", nil); rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.last.caller != "kigumi" || fake.last.auth != "Bearer tok-perm" {
		t.Errorf("caller %q auth %q", fake.last.caller, fake.last.auth)
	}
	if len(fake.last.perms) != 1 || fake.last.perms[0] != "plugin.access" || fake.last.refs[0] != "plugin:app" {
		t.Errorf("checks = %v %v", fake.last.perms, fake.last.refs)
	}
	id, err := e.signer.VerifyFor(fake.last.identity, "perm", time.Now())
	if err != nil || id.Subject != "user:default/alice" || len(id.Groups) != 1 {
		t.Errorf("identity for provider: %+v %v", id, err)
	}
}

func TestPluginAccessGuest(t *testing.T) {
	fake := &fakePerm{deny: map[string]bool{"plugin:app": true}}
	e := permSetup(t, fake, true, staticAuth{})
	if rec := do(e.h, "GET", "/app/x", nil); rec.Code != 403 {
		t.Errorf("guest status = %d", rec.Code)
	}
	fake.mu.Lock()
	tok := fake.last.identity
	fake.mu.Unlock()
	id, err := e.signer.VerifyFor(tok, "perm", time.Now())
	if err != nil || !id.Guest || id.Subject != "user:default/guest" {
		t.Errorf("guest identity for provider: %+v %v", id, err)
	}
}

func TestPluginAccessNeedsLogin(t *testing.T) {
	e := permSetup(t, &fakePerm{}, false, staticAuth{})
	if rec := do(e.h, "GET", "/app/x", nil); rec.Code != 302 {
		t.Errorf("anonymous UI status = %d, want 302 to login", rec.Code)
	}
	if rec := do(e.h, "GET", "/api/app/x", nil); rec.Code != 401 {
		t.Errorf("anonymous API status = %d, want 401", rec.Code)
	}
	if calls := e.fake.calls.Load(); calls != 0 {
		t.Errorf("provider called %d times for anonymous requests", calls)
	}
}

func TestPermissionBootRegistryPartial(t *testing.T) {
	// A pending plugin still answers 503 starting, before any permission call.
	nodes := []graph.Node{{Name: "app", Mount: "/app"}, {Name: "perm", Mount: "/perm", Provides: []string{"permission.v1"}}}
	g, err := graph.Resolve(nodes)
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	signer, _ := identity.GenerateSigner()
	h := New(Options{Registry: reg, Signer: signer, Auth: staticAuth{&identity.Identity{Subject: "user:default/a"}}, Permissions: NewPermissionChecker(reg, signer)})
	rec := do(h, "GET", "/app/x", nil)
	if rec.Code != 503 || errCode(t, rec) != "starting" {
		t.Errorf("status %d %s", rec.Code, rec.Body)
	}
}

func TestPermissionTimeout(t *testing.T) {
	e := permSetup(t, &fakePerm{delay: 5 * time.Second}, false, nil)
	e.pc.limit = 50 * time.Millisecond
	start := time.Now()
	_, err := e.pc.Allowed(t.Context(), identity.Identity{Subject: "user:default/alice"}, []string{"app"})
	if err == nil {
		t.Fatal("stalled provider: want error")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v, want about the 50ms limit", d)
	}
	if n := len(e.pc.cache); n != 0 {
		t.Errorf("failure was cached: %d entries", n)
	}
}

func TestPermissionCache(t *testing.T) {
	alice := identity.Identity{Subject: "user:default/alice", Groups: []string{"group:default/b", "group:default/a"}}
	ask := func(t *testing.T, e *permEnv, id identity.Identity, plugins ...string) map[string]bool {
		t.Helper()
		got, err := e.pc.Allowed(t.Context(), id, plugins)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	t.Run("hit within ttl and expiry", func(t *testing.T) {
		e := permSetup(t, &fakePerm{deny: map[string]bool{"plugin:other": true}}, false, nil)
		for i := range 3 {
			got := ask(t, e, alice, "app", "other")
			if !got["app"] || got["other"] {
				t.Fatalf("round %d: %v", i, got)
			}
			*e.now = e.now.Add(3 * time.Second)
		}
		if n := e.fake.calls.Load(); n != 1 {
			t.Fatalf("calls within ttl = %d, want 1", n)
		}
		*e.now = e.now.Add(2 * time.Second) // 11 s after the first answer
		ask(t, e, alice, "app", "other")
		if n := e.fake.calls.Load(); n != 2 {
			t.Errorf("calls after expiry = %d, want 2", n)
		}
	})
	t.Run("distinct group lists and emails and names do not share entries", func(t *testing.T) {
		e := permSetup(t, &fakePerm{}, false, nil)
		ask(t, e, identity.Identity{Subject: "user:default/x", Groups: []string{"a\nb"}}, "app")
		ask(t, e, identity.Identity{Subject: "user:default/x", Groups: []string{"a", "b"}}, "app")
		ask(t, e, identity.Identity{Subject: "user:default/x", Groups: []string{"a", "b"}, Email: "x@example.com"}, "app")
		ask(t, e, identity.Identity{Subject: "user:default/x", Groups: []string{"a", "b"}, Name: "X"}, "app")
		if n := e.fake.calls.Load(); n != 4 {
			t.Errorf("calls = %d, want 4", n)
		}
	})
	t.Run("only missing plugins are asked", func(t *testing.T) {
		e := permSetup(t, &fakePerm{}, false, nil)
		ask(t, e, alice, "app")
		ask(t, e, alice, "app", "other")
		e.fake.mu.Lock()
		refs := e.fake.last.refs
		e.fake.mu.Unlock()
		if len(refs) != 1 || refs[0] != "plugin:other" {
			t.Errorf("second call checks = %v", refs)
		}
	})
	t.Run("key is sub, sorted groups, guest, idp and plugin", func(t *testing.T) {
		e := permSetup(t, &fakePerm{}, false, nil)
		ask(t, e, alice, "app")
		reordered := alice
		reordered.Groups = []string{"group:default/a", "group:default/b"}
		ask(t, e, reordered, "app")
		if n := e.fake.calls.Load(); n != 1 {
			t.Fatalf("group order changed the key: %d calls", n)
		}
		for _, id := range []identity.Identity{
			{Subject: "user:default/bob", Groups: alice.Groups},
			{Subject: alice.Subject, Groups: []string{"group:default/a"}},
			{Subject: alice.Subject, Groups: alice.Groups, Guest: true},
			{Subject: alice.Subject, Groups: alice.Groups, IdP: "other"},
		} {
			ask(t, e, id, "app")
		}
		if n := e.fake.calls.Load(); n != 5 {
			t.Errorf("calls = %d, want 5 (each distinct identity asks once)", n)
		}
	})
	t.Run("errors are not cached", func(t *testing.T) {
		e := permSetup(t, &fakePerm{status: 500}, false, nil)
		for range 2 {
			if _, err := e.pc.Allowed(t.Context(), alice, []string{"app"}); err == nil {
				t.Fatal("want error")
			}
		}
		e.fake.status = 0
		if got := ask(t, e, alice, "app"); !got["app"] {
			t.Error("recovered provider not asked")
		}
	})
	t.Run("bounded, oldest evicted", func(t *testing.T) {
		e := permSetup(t, &fakePerm{}, false, nil)
		e.pc.max = 3
		for i := range 5 {
			ask(t, e, identity.Identity{Subject: fmt.Sprintf("user:default/u%d", i)}, "app")
			*e.now = e.now.Add(time.Millisecond)
		}
		if n := len(e.pc.cache); n != 3 || e.pc.order.Len() != 3 {
			t.Fatalf("cache size = %d/%d, want 3", n, e.pc.order.Len())
		}
		before := e.fake.calls.Load()
		ask(t, e, identity.Identity{Subject: "user:default/u4"}, "app") // newest: cached
		if e.fake.calls.Load() != before {
			t.Error("newest entry was evicted")
		}
		ask(t, e, identity.Identity{Subject: "user:default/u0"}, "app") // oldest: evicted
		if e.fake.calls.Load() != before+1 {
			t.Error("oldest entry was not evicted")
		}
	})
	t.Run("no plugins no call", func(t *testing.T) {
		e := permSetup(t, &fakePerm{}, false, nil)
		if got := ask(t, e, alice); len(got) != 0 || e.fake.calls.Load() != 0 {
			t.Errorf("got %v after %d calls", got, e.fake.calls.Load())
		}
	})
	t.Run("provider not ready", func(t *testing.T) {
		e := permSetup(t, &fakePerm{}, false, nil)
		e.reg.SetHealth("perm", false, nil)
		if _, err := e.pc.Allowed(t.Context(), alice, []string{"app"}); err == nil {
			t.Error("want error from a provider that is not ready")
		}
		if e.fake.calls.Load() != 0 {
			t.Error("not-ready provider was called")
		}
	})
}

func TestNavFiltering(t *testing.T) {
	labels := func(t *testing.T, rec *httptest.ResponseRecorder) []string {
		t.Helper()
		var items []navItem
		if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
			t.Fatalf("decode %q: %v", rec.Body, err)
		}
		var out []string
		for _, it := range items {
			out = append(out, it.Label)
		}
		return out
	}
	t.Run("denied plugins are hidden, auth mount stays", func(t *testing.T) {
		fake := &fakePerm{deny: map[string]bool{"plugin:app": true, "plugin:idp": true, "plugin:perm": true}}
		e := permSetup(t, fake, false, nil)
		rec := do(e.h, "GET", "/_kigumi/nav", nil)
		if rec.Code != 200 {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		if got := strings.Join(labels(t, rec), ","); got != "idp,other" {
			t.Errorf("nav = %q, want idp,other", got)
		}
		if n := fake.calls.Load(); n != 1 {
			t.Errorf("authorize calls = %d, want one batched call", n)
		}
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if strings.Join(fake.last.refs, ",") != "plugin:app,plugin:other,plugin:perm" {
			t.Errorf("checks = %v", fake.last.refs)
		}
	})
	t.Run("root page filtered", func(t *testing.T) {
		e := permSetup(t, &fakePerm{deny: map[string]bool{"plugin:app": true}}, false, nil)
		rec := do(e.h, "GET", "/", nil)
		if rec.Code != 200 || strings.Contains(rec.Body.String(), `href="/app/"`) || !strings.Contains(rec.Body.String(), `href="/other/"`) {
			t.Errorf("root: %d %s", rec.Code, rec.Body)
		}
	})
	t.Run("provider error", func(t *testing.T) {
		e := permSetup(t, &fakePerm{status: 500}, false, nil)
		rec := do(e.h, "GET", "/_kigumi/nav", nil)
		if rec.Code != 503 || errCode(t, rec) != "permission_unavailable" {
			t.Errorf("nav: %d %s", rec.Code, rec.Body)
		}
		rec = do(e.h, "GET", "/", nil)
		if rec.Code != 503 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Errorf("root: %d %q %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
		}
	})
	t.Run("anonymous", func(t *testing.T) {
		e := permSetup(t, &fakePerm{}, false, staticAuth{})
		if rec := do(e.h, "GET", "/_kigumi/nav", nil); rec.Code != 401 {
			t.Errorf("nav status = %d, want 401", rec.Code)
		}
		if rec := do(e.h, "GET", "/", nil); rec.Code != 302 {
			t.Errorf("root status = %d, want 302 to login", rec.Code)
		}
	})
	t.Run("disabled lists everything without authenticating", func(t *testing.T) {
		h, _ := setup(t, staticAuth{}, basic...)
		rec := do(h, "GET", "/_kigumi/nav", nil)
		if rec.Code != 200 || len(labels(t, rec)) != 2 {
			t.Errorf("nav: %d %s", rec.Code, rec.Body)
		}
	})
}

func TestMeMenu(t *testing.T) {
	menus := map[string][]manifest.MenuItem{
		"app": {
			{Label: "Tokens", Path: "/tokens", Icon: "key"},
			{Label: "All tokens", Path: "/admin", Section: manifest.MenuAdmin, Permission: "app.admin"},
			{Label: "App help", Path: "/help", Section: manifest.MenuHelp},
		},
		"other": {{Label: "Alerts", Path: "/alerts", Order: -1}, {Label: "Zzz", Path: "/z", Order: -1}},
		"idp":   {{Label: "Password", Path: "/password"}},
	}
	setMenus := func(reg *registry.Registry) {
		for name, items := range menus {
			e, _ := reg.Get(name)
			e.Manifest.UI.Menu = items
		}
	}
	hrefs := func(t *testing.T, h http.Handler) string {
		t.Helper()
		var out []string
		for _, it := range decodeMe(t, do(h, "GET", "/_kigumi/me", nil)).Menu {
			out = append(out, it.Section+":"+it.Href)
		}
		return strings.Join(out, ",")
	}

	t.Run("filtered and sorted", func(t *testing.T) {
		e := permSetup(t, &fakePerm{deny: map[string]bool{"perm:app.admin": true}}, false, nil)
		setMenus(e.reg)
		if got := hrefs(t, e.h); got != "account:/other/alerts,account:/other/z,account:/auth/password,account:/app/tokens,help:/app/help" {
			t.Errorf("menu = %s", got)
		}
	})
	t.Run("permission granted", func(t *testing.T) {
		e := permSetup(t, &fakePerm{}, false, nil)
		setMenus(e.reg)
		if got := hrefs(t, e.h); !strings.Contains(got, "admin:/app/admin,help:") {
			t.Errorf("menu = %s", got)
		}
	})
	t.Run("any permission", func(t *testing.T) {
		any := manifest.MenuItem{Label: "Admin", Path: "/any", Section: manifest.MenuAdmin, AnyPermission: []string{"app.a.read", "app.b.read"}}
		for deny, want := range map[string]bool{"perm:app.a.read": true, "perm:app.b.read": true, "": true, "both": false} {
			d := map[string]bool{deny: true}
			if deny == "both" {
				d = map[string]bool{"perm:app.a.read": true, "perm:app.b.read": true}
			}
			e := permSetup(t, &fakePerm{deny: d}, false, nil)
			setMenus(e.reg)
			a, _ := e.reg.Get("app")
			a.Manifest.UI.Menu = append(slices.Clone(menus["app"]), any)
			if got := strings.Contains(hrefs(t, e.h), "admin:/app/any"); got != want {
				t.Errorf("denied %s: shown %v, want %v", deny, got, want)
			}
		}
	})
	t.Run("plugin access denied", func(t *testing.T) {
		e := permSetup(t, &fakePerm{deny: map[string]bool{"plugin:app": true, "plugin:idp": true}}, false, nil)
		setMenus(e.reg)
		if got := hrefs(t, e.h); got != "account:/other/alerts,account:/other/z,account:/auth/password" {
			t.Errorf("menu = %s", got)
		}
	})
	t.Run("not ready", func(t *testing.T) {
		e := permSetup(t, &fakePerm{}, false, nil)
		setMenus(e.reg)
		e.reg.SetHealth("app", false, nil)
		if got := hrefs(t, e.h); strings.Contains(got, "/app/") {
			t.Errorf("menu = %s", got)
		}
	})
	t.Run("provider error leaves links out", func(t *testing.T) {
		e := permSetup(t, &fakePerm{status: 500}, false, nil)
		setMenus(e.reg)
		rec := do(e.h, "GET", "/_kigumi/me", nil)
		if rec.Code != 200 {
			t.Fatalf("status = %d", rec.Code)
		}
		if got := hrefs(t, e.h); got != "account:/auth/password" {
			t.Errorf("menu = %s", got)
		}
	})
	t.Run("guest sees help only", func(t *testing.T) {
		e := permSetup(t, &fakePerm{}, true, staticAuth{})
		setMenus(e.reg)
		if got := hrefs(t, e.h); got != "help:/app/help" {
			t.Errorf("menu = %s", got)
		}
	})
	t.Run("anonymous gets an empty menu", func(t *testing.T) {
		e := permSetup(t, &fakePerm{}, false, staticAuth{})
		setMenus(e.reg)
		if body := do(e.h, "GET", "/_kigumi/me", nil).Body.String(); !strings.Contains(body, `"menu":[]`) {
			t.Errorf("body = %s", body)
		}
	})
	t.Run("without permissions nobody holds a link's permission", func(t *testing.T) {
		e := permSetup(t, nil, false, nil)
		setMenus(e.reg)
		h := New(Options{Registry: e.reg, Signer: e.signer, Auth: staticAuth{&identity.Identity{Subject: "user:default/alice"}}})
		if got := hrefs(t, h); strings.Contains(got, "admin:") || !strings.Contains(got, "account:/app/tokens") {
			t.Errorf("menu = %s", got)
		}
	})
}

// A scoped credential passes core's own checks of what its permissions
// imply, such as a menu link of a permission another one includes.
func TestCredentialPermissionsImply(t *testing.T) {
	menu := func(t *testing.T, holds ...string) bool {
		t.Helper()
		e := permSetup(t, &fakePerm{}, false, staticAuth{&identity.Identity{Subject: "user:default/alice", Permissions: holds}})
		a, _ := e.reg.Get("app")
		a.Manifest.Permissions = []manifest.Permission{{Name: "app.manage", Implies: []string{"app.write"}}, {Name: "app.write", Implies: []string{"app.read"}}, {Name: "app.read"}}
		a.Manifest.UI.Menu = []manifest.MenuItem{{Label: "Things", Path: "/things", Section: manifest.MenuAdmin, AnyPermission: []string{"app.read"}}}
		return strings.Contains(do(e.h, "GET", "/_kigumi/me", nil).Body.String(), "/app/things")
	}
	for held, want := range map[string]bool{"app.read": true, "app.write": true, "app.manage": true, "app.other": false} {
		if got := menu(t, held); got != want {
			t.Errorf("holding %s: link shown %v, want %v", held, got, want)
		}
	}
}

func TestCredentialPermissions(t *testing.T) {
	scoped := identity.Identity{Subject: "user:default/alice", Permissions: []string{"app.read"}}
	t.Run("core checks", func(t *testing.T) {
		e := permSetup(t, &fakePerm{}, false, nil)
		for name, want := range map[string]bool{"app.read": true, "app.write": false} {
			got, err := e.pc.Granted(t.Context(), scoped, name, nil)
			if err != nil || got != want {
				t.Errorf("%s: %v %v, want %v", name, got, err, want)
			}
		}
		if n := e.fake.calls.Load(); n != 1 {
			t.Errorf("calls = %d, want 1: a check the permissions deny is not asked", n)
		}
		if got, err := e.pc.Granted(t.Context(), identity.Identity{Subject: "user:default/alice"}, "app.write", nil); err != nil || !got {
			t.Errorf("unscoped: %v %v", got, err)
		}
		if got, err := e.pc.Allowed(t.Context(), scoped, []string{"app"}); err != nil || !got["app"] {
			t.Errorf("plugin.access: %v %v", got, err)
		}
	})
	authorize := func(t *testing.T, e *permEnv, id identity.Identity) *httptest.ResponseRecorder {
		t.Helper()
		tok, err := e.signer.Sign(id, "app", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		hdr := bearer("app")
		hdr["X-Kigumi-Identity"] = tok
		body := `{"checks":[{"permission":"app.read"},{"permission":"app.write"},{"permission":"app.write","resource":{"type":"x","ref":"1"}}]}`
		r := httptest.NewRequest("POST", "/_kigumi/cap/permission.v1/authorize", strings.NewReader(body))
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, r)
		return rec
	}
	results := func(t *testing.T, rec *httptest.ResponseRecorder) string {
		t.Helper()
		var out struct {
			Results []struct {
				Allow  bool   `json:"allow"`
				Reason string `json:"reason"`
			} `json:"results"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		var s []string
		for _, r := range out.Results {
			s = append(s, fmt.Sprintf("%v/%s", r.Allow, r.Reason))
		}
		return strings.Join(s, " ")
	}
	setup := func(t *testing.T, f *fakePerm) *permEnv {
		t.Helper()
		e := permSetup(t, f, false, nil)
		app, _ := e.reg.Get("app")
		app.Requires = []string{"permission.v1"}
		app.Manifest.Permissions = []manifest.Permission{{Name: "app.read", Description: "r"}, {Name: "app.write", Description: "w"}}
		return e
	}
	t.Run("plugin checks are narrowed", func(t *testing.T) {
		e := setup(t, &fakePerm{})
		if got, want := results(t, authorize(t, e, scoped)), "true/test false/credential-permissions false/credential-permissions"; got != want {
			t.Errorf("got %s, want %s", got, want)
		}
		e.fake.mu.Lock()
		if !slices.Equal(e.fake.last.perms, []string{"app.read", "app.write", "app.write"}) {
			t.Errorf("provider saw %v", e.fake.last.perms)
		}
		e.fake.mu.Unlock()
		if got, want := results(t, authorize(t, e, identity.Identity{Subject: "user:default/alice"})), "true/test true/test true/test"; got != want {
			t.Errorf("unscoped got %s, want %s", got, want)
		}
	})
	t.Run("an answer core cannot narrow fails closed", func(t *testing.T) {
		for _, f := range []*fakePerm{{short: true}, {raw: `{"results":"yes"}`}, {raw: `{"results":[null,{},{}]}`}, {raw: `not json`}} {
			rec := authorize(t, setup(t, f), scoped)
			if rec.Code != 502 || errCode(t, rec) != "provider_unreachable" {
				t.Errorf("%+v: %d %s", f, rec.Code, rec.Body)
			}
		}
	})
	// A check of a permission withheld from the plugin that called for the
	// user is denied, and counted, whatever the provider says.
	t.Run("withheld permissions are denied", func(t *testing.T) {
		e := setup(t, &fakePerm{})
		if got, want := results(t, authorize(t, e, identity.Identity{Subject: "user:default/alice", Withheld: []string{"app.write"}})), "true/test false/withheld false/withheld"; got != want {
			t.Errorf("got %s, want %s", got, want)
		}
		if body := do(e.h, "GET", "/_kigumi/metrics", nil).Body.String(); !strings.Contains(body, `kigumi_permission_withheld_total{plugin="app"} 2`) {
			t.Errorf("not counted:\n%s", body)
		}
	})
	t.Run("provider errors pass through", func(t *testing.T) {
		rec := authorize(t, setup(t, &fakePerm{status: 400}), scoped)
		if rec.Code != 400 {
			t.Errorf("%d %s", rec.Code, rec.Body)
		}
	})
	// A check of a permission no one declares is denied, whoever asks,
	// and counted; the others go on as the provider answers.
	t.Run("undeclared permissions are denied", func(t *testing.T) {
		e := setup(t, &fakePerm{})
		app, _ := e.reg.Get("app")
		app.Manifest.Permissions = app.Manifest.Permissions[:1] // app.write is no longer declared
		if got, want := results(t, authorize(t, e, identity.Identity{Subject: "user:default/alice"})), "true/test false/undeclared-permission false/undeclared-permission"; got != want {
			t.Errorf("got %s, want %s", got, want)
		}
		if body := do(e.h, "GET", "/_kigumi/metrics", nil).Body.String(); !strings.Contains(body, `kigumi_permission_undeclared_total{plugin="app"} 2`) {
			t.Errorf("not counted:\n%s", body)
		}
	})
	// A credential's permission grants those it implies.
	t.Run("implies", func(t *testing.T) {
		e := setup(t, &fakePerm{})
		app, _ := e.reg.Get("app")
		app.Manifest.Permissions[1].Implies = []string{"app.read"}
		writer := identity.Identity{Subject: "user:default/alice", Permissions: []string{"app.write"}}
		if got, want := results(t, authorize(t, e, writer)), "true/test true/test true/test"; got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	})
}

func TestScopeAllows(t *testing.T) {
	for _, tc := range []struct {
		scopes         []string
		plugin, method string
		want           bool
	}{
		{nil, "app", "POST", true},
		{[]string{"core:read"}, scopeCore, "GET", true},
		{[]string{"core:read"}, scopeCore, "DELETE", false},
		{[]string{"app:write"}, scopeCore, "GET", false},
		{[]string{"*:read"}, scopeCore, "HEAD", true},
		{[]string{"app:read"}, "app", "OPTIONS", false},
	} {
		ok, need := scopeAllows(&identity.Identity{Scopes: tc.scopes}, tc.plugin, tc.method)
		if ok != tc.want || !strings.HasPrefix(need, tc.plugin+":") {
			t.Errorf("%v %s %s: %v %s", tc.scopes, tc.plugin, tc.method, ok, need)
		}
	}
}

func TestMeHeader(t *testing.T) {
	set := func(reg *registry.Registry) {
		for name, items := range map[string][]manifest.HeaderItem{
			"app":   {{ID: "inbox", Label: "Notifications", Path: "/inbox", Icon: "bell", Panel: "inbox.v1", Badge: "unread", Order: 2}, {ID: "admin", Label: "Admin", Path: "/admin", Icon: "shield", Permission: "app.admin"}},
			"other": {{ID: "help", Label: "Help", Path: "/help", Icon: "book", Order: 1}},
		} {
			e, _ := reg.Get(name)
			e.Manifest.UI.Header = items
		}
	}
	items := func(t *testing.T, h http.Handler) string {
		t.Helper()
		var out []string
		for _, it := range decodeMe(t, do(h, "GET", "/_kigumi/me", nil)).Header {
			out = append(out, it.Plugin+"/"+it.ID+":"+it.Href+":"+it.Icon+":"+it.Panel+":"+it.Badge)
		}
		return strings.Join(out, ",")
	}
	t.Run("filtered and sorted", func(t *testing.T) {
		e := permSetup(t, &fakePerm{deny: map[string]bool{"perm:app.admin": true}}, false, nil)
		set(e.reg)
		if got := items(t, e.h); got != "other/help:/other/help:book::,app/inbox:/app/inbox:bell:inbox.v1:app/unread" {
			t.Errorf("header = %s", got)
		}
	})
	t.Run("permission granted", func(t *testing.T) {
		e := permSetup(t, &fakePerm{}, false, nil)
		set(e.reg)
		if got := items(t, e.h); got != "app/admin:/app/admin:shield::,other/help:/other/help:book::,app/inbox:/app/inbox:bell:inbox.v1:app/unread" {
			t.Errorf("header = %s", got)
		}
	})
	t.Run("plugin access denied", func(t *testing.T) {
		e := permSetup(t, &fakePerm{deny: map[string]bool{"plugin:app": true}}, false, nil)
		set(e.reg)
		if got := items(t, e.h); got != "other/help:/other/help:book::" {
			t.Errorf("header = %s", got)
		}
	})
	t.Run("guests see none", func(t *testing.T) {
		e := permSetup(t, &fakePerm{}, true, staticAuth{})
		set(e.reg)
		if body := do(e.h, "GET", "/_kigumi/me", nil).Body.String(); !strings.Contains(body, `"header":[]`) {
			t.Errorf("body = %s", body)
		}
	})
}
