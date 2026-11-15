package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

const aliceEntity = `{"apiVersion":"kigumi/v1","kind":"User",
 "metadata":{"name":"alice","namespace":"default"},
 "spec":{"profile":{"displayName":"Alice A","email":"alice@example.com"},"memberOf":["ops","dev"]},
 "relations":[
  {"type":"memberOf","targetRef":"group:default/ops"},
  {"type":"memberOf","targetRef":"group:default/dev"},
  {"type":"memberOf","targetRef":"group:default/dev"},
  {"type":"ownerOf","targetRef":"component:default/payments"}]}`

// catalogSetup builds "idp" (auth.v1, answering idp), "cat" (catalog.v1,
// answering cat; nil means no catalog provider) and an "app" echo plugin.
func catalogSetup(t *testing.T, idp, cat http.HandlerFunc) (*registry.Registry, *identity.Signer) {
	t.Helper()
	nodes := []graph.Node{
		{Name: "app", Mount: "/app"},
		{Name: "idp", Provides: []string{"auth.v1"}, Mount: "/auth"},
	}
	if cat != nil {
		nodes = append(nodes, graph.Node{Name: "cat", Provides: []string{"catalog.v1"}, Mount: "/catalog"})
	}
	g, err := graph.Resolve(nodes)
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	add := func(name, mount string, h http.Handler) {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		c, _ := plugin.NewURLClient(name, srv.URL, "tok-"+name)
		e := &registry.Entry{Name: name, Mount: mount, Client: c, Token: "tok-" + name}
		if name == "idp" {
			e.Manifest = &manifest.Manifest{Version: "1.0.0", UI: &manifest.UI{Entry: "/login"}, Auth: &manifest.Auth{Label: "IdP", Anonymous: true}}
		}
		reg.Add(e)
		reg.SetHealth(name, true, nil)
	}
	appClient, _ := plugin.NewURLClient("app", echoServer(t).URL, "tok-app")
	reg.Add(&registry.Entry{Name: "app", Mount: "/app", Client: appClient, Token: "tok-app"})
	reg.SetHealth("app", true, nil)
	add("idp", "/auth", idp)
	if cat != nil {
		add("cat", "/catalog", cat)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	return reg, signer
}

const catPath = "/_kigumi/cap/catalog.v1/entities/user/default/alice"

// userCatalog answers the alice lookup with body and counts requests.
func userCatalog(body string, status int, hits *atomic.Int32) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		if r.URL.Path != catPath || r.Header.Get("Authorization") != "Bearer tok-cat" || r.Header.Get("X-Kigumi-Caller") != "kigumi" || r.Method != "GET" {
			w.WriteHeader(418)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

const entityNotFound = `{"error":{"code":"entity_not_found","message":"not found"}}`

// entityNotComplete is a catalog's answer for an entity it does not have
// while it has not read every source: the entity may yet exist.
const entityNotComplete = `{"error":{"code":"not_complete","message":"not every catalog source has answered yet"}}`

func catalogAuth(reg *registry.Registry) (PluginAuth, *CatalogResolver) {
	cr := NewCatalogResolver(reg)
	return PluginAuth{Registry: reg, Catalog: cr}, cr
}

func authenticate(a PluginAuth) (*identity.Identity, error) {
	return a.Authenticate(httptest.NewRequest("GET", "/app/x", nil))
}

func TestCatalogLookupIsMadeAsCore(t *testing.T) {
	var caller, identityHdr atomic.Value
	cat := func(w http.ResponseWriter, r *http.Request) {
		caller.Store(r.Header.Get("X-Kigumi-Caller"))
		identityHdr.Store(r.Header.Get("X-Kigumi-Identity"))
		w.WriteHeader(404)
		_, _ = w.Write([]byte(entityNotFound))
	}
	reg, _ := catalogSetup(t, reply(`{"identity":{"sub":"alice"}}`, 200), cat)
	a, _ := catalogAuth(reg)
	if _, err := authenticate(a); err != nil {
		t.Fatal(err)
	}
	if got := caller.Load(); got != "kigumi" {
		t.Errorf("X-Kigumi-Caller = %v, want kigumi", got)
	}
	if got := identityHdr.Load(); got != "" {
		t.Errorf("X-Kigumi-Identity = %v, want none", got)
	}
}

func TestCatalogSignIn(t *testing.T) {
	idp := reply(`{"identity":{"sub":"Alice","groups":["ignored"],"name":"Provider Name"}}`, 200)

	t.Run("groups and profile from entity", func(t *testing.T) {
		reg, _ := catalogSetup(t, idp, userCatalog(aliceEntity, 200, nil))
		a, _ := catalogAuth(reg)
		id, err := authenticate(a)
		if err != nil || id == nil {
			t.Fatalf("%v %v", id, err)
		}
		want := identity.Identity{Subject: "user:default/alice", Groups: []string{"group:default/dev", "group:default/ops"}, Name: "Alice A", Email: "alice@example.com"}
		if id.Subject != want.Subject || strings.Join(id.Groups, ",") != strings.Join(want.Groups, ",") || id.Name != want.Name || id.Email != want.Email || id.Guest {
			t.Errorf("got %+v, want %+v", id, want)
		}
	})

	t.Run("picture", func(t *testing.T) {
		for picture, want := range map[string]string{
			"data:image/png;base64,AAAA":                               "data:image/png;base64,AAAA",
			"https://tracker.example/a.png":                            "",
			"data:text/html,<script>":                                  "",
			"data:image/png;base64," + strings.Repeat("A", maxPicture): "",
		} {
			body, _ := json.Marshal(map[string]any{"kind": "User", "metadata": map[string]any{"name": "alice"},
				"spec": map[string]any{"profile": map[string]any{"picture": picture}}})
			reg, _ := catalogSetup(t, idp, userCatalog(string(body), 200, nil))
			a, _ := catalogAuth(reg)
			if id, err := authenticate(a); err != nil || id == nil || id.Picture != want {
				t.Errorf("picture %.40q: %+v %v", picture, id, err)
			}
		}
	})

	t.Run("entity without profile or groups", func(t *testing.T) {
		reg, _ := catalogSetup(t, idp, userCatalog(`{"kind":"User","metadata":{"name":"alice"}}`, 200, nil))
		a, _ := catalogAuth(reg)
		id, err := authenticate(a)
		if err != nil || id == nil || id.Subject != "user:default/alice" || len(id.Groups) != 0 || id.Name != "" || id.Email != "" {
			t.Errorf("%+v %v", id, err)
		}
	})

	t.Run("an entity made from sign-ins is no entity", func(t *testing.T) {
		observed := `{"kind":"User","metadata":{"name":"alice","annotations":{"kigumi/managed-by":"signin"}},"relations":[{"type":"memberOf","targetRef":"group:default/admins"}]}`
		reg, _ := catalogSetup(t, idp, userCatalog(observed, 200, nil))
		a, _ := catalogAuth(reg)
		if id, err := authenticate(a); id != nil || err != nil {
			t.Errorf("deny: %+v %v", id, err)
		}
		a.UnknownUsersFromClaims = true
		if id, err := authenticate(a); err != nil || id == nil || strings.Join(id.Groups, ",") != "group:default/ignored" || id.Name != "Provider Name" {
			t.Errorf("claims: %+v %v", id, err)
		}
	})

	t.Run("missing entity is not logged in", func(t *testing.T) {
		reg, _ := catalogSetup(t, idp, userCatalog(entityNotFound, 404, nil))
		a, _ := catalogAuth(reg)
		id, err := authenticate(a)
		if id != nil || err != nil {
			t.Errorf("%+v %v", id, err)
		}
	})

	t.Run("anonymous caller skips the catalog", func(t *testing.T) {
		var hits atomic.Int32
		reg, _ := catalogSetup(t, reply(`{"identity":null}`, 200), userCatalog(aliceEntity, 200, &hits))
		a, _ := catalogAuth(reg)
		if id, err := authenticate(a); id != nil || err != nil || hits.Load() != 0 {
			t.Errorf("%+v %v hits=%d", id, err, hits.Load())
		}
	})

	t.Run("fail closed", func(t *testing.T) {
		tests := map[string]http.HandlerFunc{
			"500":                  userCatalog(`oops`, 500, nil),
			"not complete":         userCatalog(entityNotComplete, 503, nil),
			"401":                  userCatalog(`{}`, 401, nil),
			"malformed":            userCatalog(`not json`, 200, nil),
			"entity not an object": userCatalog(`[]`, 200, nil),
			"bad group ref":        userCatalog(`{"relations":[{"type":"memberOf","targetRef":"component:default/x"}]}`, 200, nil),
			"unparsable group":     userCatalog(`{"relations":[{"type":"memberOf","targetRef":"B A D"}]}`, 200, nil),
		}
		for name, cat := range tests {
			t.Run(name, func(t *testing.T) {
				reg, _ := catalogSetup(t, idp, cat)
				a, _ := catalogAuth(reg)
				if id, err := authenticate(a); id != nil || !errors.Is(err, ErrAuthUnavailable) {
					t.Errorf("%+v %v", id, err)
				}
			})
		}
	})

	t.Run("provider not ready", func(t *testing.T) {
		reg, _ := catalogSetup(t, idp, userCatalog(aliceEntity, 200, nil))
		reg.SetHealth("cat", false, errors.New("down"))
		a, _ := catalogAuth(reg)
		if id, err := authenticate(a); id != nil || !errors.Is(err, ErrAuthUnavailable) {
			t.Errorf("%+v %v", id, err)
		}
	})

	t.Run("no catalog provider", func(t *testing.T) {
		reg, _ := catalogSetup(t, idp, nil)
		a, _ := catalogAuth(reg)
		if id, err := authenticate(a); id != nil || !errors.Is(err, ErrAuthUnavailable) {
			t.Errorf("%+v %v", id, err)
		}
	})

	t.Run("catalog timeout", func(t *testing.T) {
		release := make(chan struct{})
		reg, _ := catalogSetup(t, idp, func(http.ResponseWriter, *http.Request) { <-release })
		t.Cleanup(func() { close(release) })
		a, _ := catalogAuth(reg)
		a.timeout = 50 * time.Millisecond
		start := time.Now()
		if id, err := authenticate(a); id != nil || !errors.Is(err, ErrAuthUnavailable) || time.Since(start) > 2*time.Second {
			t.Errorf("%+v %v after %v", id, err, time.Since(start))
		}
	})

	t.Run("lookup uses the normalized ref", func(t *testing.T) {
		var path string
		reg, _ := catalogSetup(t, reply(`{"identity":{"sub":"Alice"}}`, 200), func(w http.ResponseWriter, r *http.Request) {
			path = r.URL.Path
			w.WriteHeader(404)
		})
		a, _ := catalogAuth(reg)
		_, _ = authenticate(a)
		if path != "/_kigumi/cap/catalog.v1/entities/user/default/alice" {
			t.Errorf("path %q", path)
		}
	})
}

func TestCatalogCache(t *testing.T) {
	idp := reply(`{"identity":{"sub":"alice"}}`, 200)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }

	t.Run("hit within 30s, refetch after", func(t *testing.T) {
		var hits atomic.Int32
		reg, _ := catalogSetup(t, idp, userCatalog(aliceEntity, 200, &hits))
		a, cr := catalogAuth(reg)
		cr.now = clock
		for range 3 {
			if id, err := authenticate(a); err != nil || id == nil || len(id.Groups) != 2 {
				t.Fatalf("%+v %v", id, err)
			}
		}
		if hits.Load() != 1 {
			t.Fatalf("hits %d, want 1", hits.Load())
		}
		advance(29 * time.Second)
		_, _ = authenticate(a)
		if hits.Load() != 1 {
			t.Fatalf("hits %d after 29s, want 1", hits.Load())
		}
		advance(2 * time.Second)
		_, _ = authenticate(a)
		if hits.Load() != 2 {
			t.Fatalf("hits %d after 31s, want 2", hits.Load())
		}
	})

	t.Run("expired entries are swept", func(t *testing.T) {
		reg, _ := catalogSetup(t, idp, userCatalog(aliceEntity, 200, nil))
		_, cr := catalogAuth(reg)
		cr.now = clock
		cr.cache["user:default/gone"] = catalogEntry{expires: clock().Add(-time.Second)}
		cr.cache["user:default/live"] = catalogEntry{expires: clock().Add(time.Minute)}
		if _, err := cr.Resolve(context.Background(), entityref.Ref{Kind: "user", Namespace: "default", Name: "alice"}); err != nil {
			t.Fatal(err)
		}
		if _, ok := cr.cache["user:default/gone"]; ok {
			t.Error("expired entry still cached")
		}
		for _, k := range []string{"user:default/live", "user:default/alice"} {
			if _, ok := cr.cache[k]; !ok {
				t.Errorf("%s was dropped", k)
			}
		}
	})

	t.Run("cached identity is not shared with callers", func(t *testing.T) {
		reg, _ := catalogSetup(t, idp, userCatalog(aliceEntity, 200, nil))
		a, cr := catalogAuth(reg)
		cr.now = clock
		id, _ := authenticate(a)
		id.Groups[0] = "mutated"
		id, _ = authenticate(a)
		if id.Groups[0] != "group:default/dev" {
			t.Errorf("cache mutated: %v", id.Groups)
		}
	})

	t.Run("missing entity is cached", func(t *testing.T) {
		var hits atomic.Int32
		reg, _ := catalogSetup(t, idp, userCatalog(entityNotFound, 404, &hits))
		a, cr := catalogAuth(reg)
		cr.now = clock
		for range 3 {
			if id, err := authenticate(a); id != nil || err != nil {
				t.Fatalf("%+v %v", id, err)
			}
		}
		if hits.Load() != 1 {
			t.Errorf("hits %d, want 1", hits.Load())
		}
		advance(31 * time.Second)
		_, _ = authenticate(a)
		if hits.Load() != 2 {
			t.Errorf("hits %d after expiry, want 2", hits.Load())
		}
	})

	t.Run("errors are not cached", func(t *testing.T) {
		var hits atomic.Int32
		var fail atomic.Bool
		fail.Store(true)
		reg, _ := catalogSetup(t, idp, func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			if fail.Load() {
				w.WriteHeader(500)
				return
			}
			userCatalog(aliceEntity, 200, nil)(w, r)
		})
		a, cr := catalogAuth(reg)
		cr.now = clock
		if _, err := authenticate(a); !errors.Is(err, ErrAuthUnavailable) {
			t.Fatal(err)
		}
		if _, err := authenticate(a); !errors.Is(err, ErrAuthUnavailable) || hits.Load() != 2 {
			t.Fatalf("%v hits=%d, want a second fetch", err, hits.Load())
		}
		fail.Store(false)
		if id, err := authenticate(a); err != nil || id == nil || hits.Load() != 3 {
			t.Fatalf("%+v %v hits=%d", id, err, hits.Load())
		}
	})
}

func TestCatalogSignInThroughServer(t *testing.T) {
	idp := reply(`{"identity":{"sub":"alice","groups":["ignored"]}}`, 200)
	build := func(t *testing.T, cat http.HandlerFunc) (http.Handler, *identity.Signer) {
		reg, signer := catalogSetup(t, idp, cat)
		a, _ := catalogAuth(reg)
		return New(Options{Registry: reg, Signer: signer, Auth: a}), signer
	}

	t.Run("entity identity is forwarded", func(t *testing.T) {
		h, signer := build(t, userCatalog(aliceEntity, 200, nil))
		e := decodeEcho(t, do(h, "GET", "/app/x", nil))
		id, err := signer.Verify(e.Headers["X-Kigumi-Identity"][0], time.Now())
		if err != nil || id.Subject != "user:default/alice" || strings.Join(id.Groups, ",") != "group:default/dev,group:default/ops" || id.Name != "Alice A" || id.Email != "alice@example.com" {
			t.Errorf("%+v %v", id, err)
		}
	})
	t.Run("me links the user's page", func(t *testing.T) {
		h, _ := build(t, userCatalog(aliceEntity, 200, nil))
		var me meResponse
		if err := json.Unmarshal(do(h, "GET", "/_kigumi/me", nil).Body.Bytes(), &me); err != nil {
			t.Fatal(err)
		}
		if me.Profile == nil || *me.Profile != "/catalog/user/default/alice" {
			t.Errorf("profile = %v", me.Profile)
		}
	})
	t.Run("missing entity with guest off is 401 for api", func(t *testing.T) {
		h, _ := build(t, userCatalog(entityNotFound, 404, nil))
		rec := do(h, "GET", "/api/app/x", nil)
		if rec.Code != 401 || errCode(t, rec) != "unauthenticated" {
			t.Errorf("%d %s", rec.Code, rec.Body)
		}
	})
	t.Run("missing entity with guest off redirects ui to login", func(t *testing.T) {
		reg, signer := catalogSetup(t, idp, userCatalog(entityNotFound, 404, nil))
		a, _ := catalogAuth(reg)
		h := New(Options{Registry: reg, Signer: signer, Auth: a})
		rec := do(h, "GET", "/app/x", nil)
		if rec.Code != 302 || !strings.HasPrefix(rec.Header().Get("Location"), "/auth/login") {
			t.Errorf("%d %q", rec.Code, rec.Header().Get("Location"))
		}
	})
	t.Run("catalog down is 503", func(t *testing.T) {
		h, _ := build(t, userCatalog(`x`, 500, nil))
		for _, target := range []string{"/app/x", "/api/app/x"} {
			rec := do(h, "GET", target, nil)
			if rec.Code != 503 || errCode(t, rec) != "auth_unavailable" {
				t.Errorf("%s: %d %s", target, rec.Code, rec.Body)
			}
		}
	})
}
