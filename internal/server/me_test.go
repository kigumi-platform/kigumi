package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// meSetup builds an auth.v1 provider "idp" at /auth with the given ui section
// (nil for none); withAuth false leaves the provider out entirely. opts
// change core's options.
func meSetup(t *testing.T, guest bool, auth Authenticator, withAuth bool, ui *manifest.UI, opts ...func(*Options)) http.Handler {
	t.Helper()
	return meSetupWith(t, guest, auth, withAuth, ui, nil, opts...)
}

// meSetupWith is meSetup with idp's manifest changed by mutate.
func meSetupWith(t *testing.T, guest bool, auth Authenticator, withAuth bool, ui *manifest.UI, mutate func(*manifest.Manifest), opts ...func(*Options)) http.Handler {
	t.Helper()
	nodes := []graph.Node{{Name: "app", Mount: "/app"}}
	if withAuth {
		nodes = append(nodes, graph.Node{Name: "idp", Mount: "/auth", Provides: []string{"auth.v1"}})
	}
	g, err := graph.Resolve(nodes)
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	for _, n := range nodes {
		c, err := plugin.NewURLClient(n.Name, echoServer(t).URL, "tok-"+n.Name)
		if err != nil {
			t.Fatal(err)
		}
		m := &manifest.Manifest{Version: "1.0.0"}
		if n.Name == "idp" {
			m.UI = ui
			if mutate != nil {
				mutate(m)
			}
		}
		reg.Add(&registry.Entry{Name: n.Name, Mount: n.Mount, Manifest: m, Client: c, Token: "tok-" + n.Name})
		reg.SetHealth(n.Name, true, nil)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	o := Options{Registry: reg, Signer: signer, Auth: withGuest(auth, guest)}
	for _, f := range opts {
		f(&o)
	}
	return New(o)
}

// Core's version goes to signed-in users who are not guests, unless
// server.hideVersion; never to guests or anyone not signed in.
func TestMeVersion(t *testing.T) {
	ui := &manifest.UI{Entry: "/login", Logout: "/logout"}
	alice := staticAuth{&identity.Identity{Subject: "user:default/alice", IdP: "idp"}}
	version := func(o *Options) { o.Version = "v1.2.3" }
	for _, c := range []struct {
		name  string
		h     http.Handler
		shown bool
	}{
		{"user", meSetup(t, false, alice, true, ui, version), true},
		{"hidden", meSetup(t, false, alice, true, ui, version, func(o *Options) { o.HideVersion = true }), false},
		{"guest", meSetup(t, true, staticAuth{}, true, ui, version), false},
		{"anonymous", meSetup(t, false, staticAuth{}, true, ui, version), false},
		{"no version", meSetup(t, false, alice, true, ui), false},
	} {
		rec := do(c.h, "GET", "/_kigumi/me", nil)
		checkSpec("GET", "/_kigumi/me", rec)
		got := decodeMe(t, rec)
		if shown := got.Version != nil && *got.Version == "v1.2.3"; shown != c.shown || (!c.shown && strings.Contains(rec.Body.String(), `"version"`)) {
			t.Errorf("%s: version %v, want shown %v: %s", c.name, got.Version, c.shown, rec.Body)
		}
	}
}

func decodeMe(t *testing.T, rec *httptest.ResponseRecorder) meResponse {
	t.Helper()
	var got meResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %q: %v", rec.Body.String(), err)
	}
	return got
}

func TestMe(t *testing.T) {
	t.Run("logged in", func(t *testing.T) {
		auth := staticAuth{&identity.Identity{
			Subject: "user:default/alice", Name: "Alice", Email: "alice@example.com", Picture: "data:image/png;base64,AAAA",
			Groups: []string{"group:default/admins"}, IdP: "idp",
		}}
		h := meSetup(t, false, auth, true, &manifest.UI{Entry: "/login", Logout: "/logout"})
		rec := do(h, "GET", "/_kigumi/me", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		got := decodeMe(t, rec)
		u := got.User
		if u == nil || u.Sub != "user:default/alice" || u.Name != "Alice" || u.Email != "alice@example.com" || u.Picture != "data:image/png;base64,AAAA" || u.Guest ||
			len(u.Groups) != 1 || u.Groups[0] != "group:default/admins" {
			t.Errorf("user = %+v", u)
		}
		if got.Login == nil || *got.Login != "/auth/login" {
			t.Errorf("login = %v", got.Login)
		}
		if got.Logout == nil || *got.Logout != "/auth/logout" {
			t.Errorf("logout = %v", got.Logout)
		}
	})

	t.Run("no groups is an empty array", func(t *testing.T) {
		h := meSetup(t, false, staticAuth{&identity.Identity{Subject: "user:default/bob"}}, true, &manifest.UI{Entry: "/login", Logout: "/logout"})
		rec := do(h, "GET", "/_kigumi/me", nil)
		if !strings.Contains(rec.Body.String(), `"groups":[]`) {
			t.Errorf("body = %s", rec.Body.String())
		}
	})

	t.Run("logout only when logged in", func(t *testing.T) {
		h := meSetup(t, false, staticAuth{}, true, &manifest.UI{Entry: "/login", Logout: "/logout"})
		if got := decodeMe(t, do(h, "GET", "/_kigumi/me", nil)); got.Logout != nil {
			t.Errorf("logout = %v", *got.Logout)
		}
	})

	t.Run("anonymous", func(t *testing.T) {
		h := meSetup(t, false, staticAuth{}, true, &manifest.UI{Entry: "/login", Logout: "/logout"})
		rec := do(h, "GET", "/_kigumi/me", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), `"user":null`) {
			t.Errorf("body = %s", rec.Body.String())
		}
		if got := decodeMe(t, rec); got.Login == nil || *got.Login != "/auth/login" {
			t.Errorf("login = %v", got.Login)
		}
	})

	t.Run("guest", func(t *testing.T) {
		h := meSetup(t, true, staticAuth{}, true, &manifest.UI{Entry: "/login", Logout: "/logout"})
		got := decodeMe(t, do(h, "GET", "/_kigumi/me", nil))
		if got.User == nil || !got.User.Guest || got.User.Sub != identity.Guest().Subject {
			t.Errorf("user = %+v", got.User)
		}
		if got.Logout != nil { // the guest provider has no logout
			t.Errorf("logout = %v", *got.Logout)
		}
	})

	t.Run("auth provider without ui", func(t *testing.T) {
		h := meSetup(t, false, staticAuth{}, true, nil)
		got := decodeMe(t, do(h, "GET", "/_kigumi/me", nil))
		if got.Login != nil || got.Logout != nil {
			t.Errorf("login = %v, logout = %v", got.Login, got.Logout)
		}
	})

	t.Run("no auth provider", func(t *testing.T) {
		h := meSetup(t, true, staticAuth{}, false, nil)
		got := decodeMe(t, do(h, "GET", "/_kigumi/me", nil))
		if got.Login != nil || got.Logout != nil {
			t.Errorf("login = %v, logout = %v", got.Login, got.Logout)
		}
	})

	t.Run("pages that are no sign-in page", func(t *testing.T) {
		no := false
		h := meSetupWith(t, false, staticAuth{}, true, &manifest.UI{Entry: "/"}, func(m *manifest.Manifest) {
			m.Auth = &manifest.Auth{Label: "Tokens", Login: &no}
		})
		got := decodeMe(t, do(h, "GET", "/_kigumi/me", nil))
		if len(got.Logins) != 0 || got.Login != nil {
			t.Errorf("logins = %+v, login = %v", got.Logins, got.Login)
		}
	})

	t.Run("ui without logout", func(t *testing.T) {
		h := meSetup(t, false, staticAuth{&identity.Identity{Subject: "user:default/bob", IdP: "idp"}}, true, &manifest.UI{Entry: "/login"})
		got := decodeMe(t, do(h, "GET", "/_kigumi/me", nil))
		if got.Login == nil || got.Logout != nil {
			t.Errorf("login = %v, logout = %v", got.Login, got.Logout)
		}
	})

	t.Run("auth unavailable", func(t *testing.T) {
		h := meSetup(t, true, failAuth{}, true, &manifest.UI{Entry: "/login", Logout: "/logout"})
		rec := do(h, "GET", "/_kigumi/me", nil)
		if rec.Code != http.StatusServiceUnavailable || errCode(t, rec) != "auth_unavailable" {
			t.Errorf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("only GET", func(t *testing.T) {
		h := meSetup(t, true, staticAuth{}, true, &manifest.UI{Entry: "/login", Logout: "/logout"})
		if rec := do(h, "POST", "/_kigumi/me", nil); rec.Code != http.StatusNotFound {
			t.Errorf("status = %d", rec.Code)
		}
	})

	t.Run("no-store", func(t *testing.T) {
		h := meSetup(t, true, staticAuth{}, true, &manifest.UI{Entry: "/login", Logout: "/logout"})
		if cc := do(h, "GET", "/_kigumi/me", nil).Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("Cache-Control = %q", cc)
		}
	})
}
