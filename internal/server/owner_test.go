package server

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/session"
)

func TestDelegatedCredentialOwner(t *testing.T) {
	type rig struct {
		auth  PluginAuth
		env   *multiEnv
		clock time.Time
		store *session.File
		mu    sync.Mutex
		user  string // the basic provider's answer to auth.v1 user; "" answers 500
		calls int
	}
	setup := func(t *testing.T, lookup bool) *rig {
		t.Helper()
		g := &rig{user: `{"identity":{"sub":"alice","groups":["ops"]}}`}
		page := func(w http.ResponseWriter, r *http.Request) {
			g.mu.Lock()
			defer g.mu.Unlock()
			if r.URL.Path != userPath {
				http.NotFound(w, r)
				return
			}
			g.calls++
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			if g.user == "" || in["sub"] != "user:default/alice" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Write([]byte(g.user))
		}
		env := multiSetup(t, false,
			authProv{name: "tok", auth: &manifest.Auth{Label: "T"}, answer: `{"identity":{"sub":"alice","groups":["stale"],"delegated":true,"credential":"t1"}}`},
			authProv{name: "basic", auth: &manifest.Auth{Label: "B", Cookies: []string{"sb"}, Lookup: lookup}, answer: `{"identity":{"sub":"alice","groups":["dev"],"name":"Alice"}}`, page: page})
		store, err := session.Open(filepath.Join(t.TempDir(), "sessions.json"), session.Policy{IdleTimeout: time.Hour, MaxAge: time.Hour, MaxPerUser: 5})
		if err != nil {
			t.Fatal(err)
		}
		g.store, g.env, g.clock = store, env, time.Now()
		g.auth = PluginAuth{Registry: env.reg, Sessions: store, OwnerMaxIdle: 30 * 24 * time.Hour, OwnerRefresh: time.Hour,
			now: func() time.Time { return g.clock }}
		return g
	}
	browser := func(t *testing.T, g *rig) {
		t.Helper()
		if id, err := g.auth.Authenticate(authReq(map[string]string{"Cookie": "sb=1"})); err != nil || id == nil || id.Delegated {
			t.Fatalf("browser: %+v %v", id, err)
		}
	}
	token := func(g *rig) (groups []string, name string, err error) {
		id, err := g.auth.Authenticate(authReq(map[string]string{"Authorization": "Bearer t"}))
		if id != nil {
			if !id.Delegated || id.Credential != "t1" {
				return nil, "", err
			}
			return id.Groups, id.Name, err
		}
		return nil, "", err
	}
	code := func(err error) string {
		if ce, ok := err.(*credentialError); ok {
			return ce.code
		}
		return ""
	}
	// age moves the clock on by d.
	age := func(t *testing.T, g *rig, d time.Duration) {
		t.Helper()
		g.clock = g.clock.Add(d)
	}

	t.Run("owner never seen", func(t *testing.T) {
		g := setup(t, false)
		if _, _, err := token(g); code(err) != "reauthentication_required" {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("owner's groups now, not the credential's", func(t *testing.T) {
		g := setup(t, false)
		browser(t, g)
		groups, name, err := token(g)
		if err != nil || !slices.Equal(groups, []string{"group:default/dev"}) || name != "Alice" {
			t.Fatalf("%v %q %v", groups, name, err)
		}
		if u, _, _ := g.store.User("user:default/alice"); u.Provider != "basic" {
			t.Errorf("token use counted as a sign-in: %+v", u)
		}
	})
	t.Run("idle owner", func(t *testing.T) {
		g := setup(t, false)
		browser(t, g)
		age(t, g, 31*24*time.Hour)
		if _, _, err := token(g); code(err) != "reauthentication_required" {
			t.Fatalf("err %v", err)
		}
		browser(t, g)
		if _, _, err := token(g); err != nil {
			t.Fatalf("after sign-in: %v", err)
		}
		g.auth.OwnerMaxIdle = 0
		age(t, g, 365*24*time.Hour)
		if _, _, err := token(g); err != nil {
			t.Fatalf("never idle: %v", err)
		}
	})
	t.Run("lookup refreshes groups and keeps the owner active", func(t *testing.T) {
		g := setup(t, true)
		browser(t, g)
		if _, _, err := token(g); err != nil || g.calls != 0 {
			t.Fatalf("fresh: %v, %d lookups", err, g.calls)
		}
		age(t, g, 31*24*time.Hour)
		groups, _, err := token(g)
		if err != nil || !slices.Equal(groups, []string{"group:default/ops"}) || g.calls != 1 {
			t.Fatalf("%v %v, %d lookups", groups, err, g.calls)
		}
		if _, _, err := token(g); err != nil || g.calls != 1 {
			t.Errorf("asked again within ownerRefresh: %v, %d lookups", err, g.calls)
		}
	})
	t.Run("lookup: owner gone", func(t *testing.T) {
		g := setup(t, true)
		browser(t, g)
		age(t, g, 2*time.Hour)
		g.user = `{"identity":null}`
		if _, _, err := token(g); code(err) != "reauthentication_required" {
			t.Fatalf("err %v", err)
		}
		if _, ok, _ := g.store.User("user:default/alice"); ok {
			t.Error("gone owner still known")
		}
		if _, _, err := token(g); code(err) != "reauthentication_required" {
			t.Errorf("again: %v", err)
		}
	})
	t.Run("lookup fails: what core knows, until ownerMaxIdle", func(t *testing.T) {
		g := setup(t, true)
		browser(t, g)
		g.user = ""
		age(t, g, 2*time.Hour)
		if groups, _, err := token(g); err != nil || !slices.Equal(groups, []string{"group:default/dev"}) {
			t.Fatalf("%v %v", groups, err)
		}
		if g.calls != 1 {
			t.Fatalf("%d lookups", g.calls)
		}
		token(g)
		if g.calls != 1 {
			t.Errorf("a failed lookup was retried within ownerRefresh: %d lookups", g.calls)
		}
		g.user = `{"identity":{"sub":"bob"}}`
		age(t, g, 2*time.Hour)
		if groups, _, err := token(g); err != nil || !slices.Equal(groups, []string{"group:default/dev"}) || g.calls != 2 {
			t.Fatalf("answer for another user taken: %v %v, %d lookups", groups, err, g.calls)
		}
		g.user = ""
		age(t, g, 31*24*time.Hour)
		if _, _, err := token(g); code(err) != "reauthentication_required" {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("lookup cannot say: what core knows, until ownerMaxIdle", func(t *testing.T) {
		g := setup(t, true)
		browser(t, g)
		g.user = `{"unknown":true}`
		age(t, g, 2*time.Hour)
		if groups, _, err := token(g); err != nil || !slices.Equal(groups, []string{"group:default/dev"}) || g.calls != 1 {
			t.Fatalf("%v %v, %d lookups", groups, err, g.calls)
		}
		token(g)
		if g.calls != 1 {
			t.Errorf("asked again within ownerRefresh: %d lookups", g.calls)
		}
		age(t, g, 30*24*time.Hour)
		if _, _, err := token(g); code(err) != "reauthentication_required" || g.calls != 2 {
			t.Fatalf("err %v, %d lookups", err, g.calls)
		}
	})
	t.Run("401 at the edge", func(t *testing.T) {
		g := setup(t, false)
		rec := do(New(Options{Registry: g.auth.Registry, Signer: g.env.signer, Auth: g.auth}), "GET", "/api/app/x", map[string]string{"Authorization": "Bearer t"})
		if rec.Code != 401 || errCode(t, rec) != "reauthentication_required" {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	})
}
