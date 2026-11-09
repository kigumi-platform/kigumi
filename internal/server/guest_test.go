package server

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// staticAuth is an Authenticator that always returns id (nil means nobody logged in).
type staticAuth struct{ id *identity.Identity }

func (f staticAuth) Authenticate(*http.Request) (*identity.Identity, error) { return f.id, nil }

// guestAuth stands for inner followed by an anonymous auth provider answering
// {"guest": true}: a request inner does not recognise is the guest.
type guestAuth struct{ inner Authenticator }

func (g guestAuth) Authenticate(r *http.Request) (*identity.Identity, error) {
	id, err := g.inner.Authenticate(r)
	if id == nil && err == nil {
		gi := identity.Guest()
		gi.IdP = "guest"
		id = &gi
	}
	return id, err
}

// withGuest returns inner (nil means AnonymousAuth), wrapped in guestAuth
// when on.
func withGuest(inner Authenticator, on bool) Authenticator {
	if inner == nil {
		inner = AnonymousAuth{}
	}
	if !on {
		return inner
	}
	return guestAuth{inner}
}

// guestSetup builds "app" (mount /app, provides catalog.v1) and, when loginEntry
// is not "none", an auth.v1 provider "idp" at /auth whose UI entry is
// loginEntry (empty means no ui section).
func guestSetup(t *testing.T, guest bool, auth Authenticator, loginEntry string) (http.Handler, *identity.Signer) {
	t.Helper()
	nodes := []graph.Node{{Name: "app", Mount: "/app", Provides: []string{"catalog.v1"}}}
	if loginEntry != "none" {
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
		if n.Name == "idp" && loginEntry != "" {
			m.UI = &manifest.UI{Entry: loginEntry}
		}
		reg.Add(&registry.Entry{Name: n.Name, Mount: n.Mount, Manifest: m, Client: c, Token: "tok-" + n.Name})
		reg.SetHealth(n.Name, true, nil)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	return New(Options{Registry: reg, Signer: signer, Auth: withGuest(auth, guest)}), signer
}

// forwardedIdentity returns the identity the plugin received, or nil if the
// request arrived without X-Kigumi-Identity.
func forwardedIdentity(t *testing.T, signer *identity.Signer, h map[string][]string) *identity.Identity {
	t.Helper()
	tok := h["X-Kigumi-Identity"]
	if len(tok) == 0 {
		return nil
	}
	id, err := signer.Verify(tok[0], time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return &id
}

func TestGuestPolicy(t *testing.T) {
	const loginEntry = "/login"
	alice := &identity.Identity{Subject: "alice", Groups: []string{"dev"}}
	tests := []struct {
		name      string
		guest     bool
		auth      Authenticator
		entry     string // auth provider UI entry; "none" = no provider
		target    string
		wantCode  int
		wantErr   string // error code for JSON errors
		wantLoc   string // Location for redirects
		wantGuest bool   // forwarded identity is the guest
		wantNone  bool   // forwarded with no identity
	}{
		// "guest" stands for an anonymous provider answering {"guest": true} to
		// everyone the others leave out. Guest, no other provider.
		{name: "guest, no provider, ui", guest: true, auth: AnonymousAuth{}, entry: "none", target: "/app/x", wantCode: 200, wantGuest: true},
		{name: "guest, no provider, api", guest: true, auth: AnonymousAuth{}, entry: "none", target: "/api/app/x", wantCode: 200, wantGuest: true},
		// Guest after a provider with a login page.
		{name: "guest, provider, ui", guest: true, auth: staticAuth{}, entry: loginEntry, target: "/app/x", wantCode: 200, wantGuest: true},
		{name: "guest, provider, api", guest: true, auth: staticAuth{}, entry: loginEntry, target: "/api/app/x", wantCode: 200, wantGuest: true},
		{name: "guest, provider, capability", guest: true, auth: staticAuth{}, entry: loginEntry, target: "/api/_cap/catalog.v1/problems", wantCode: 200, wantGuest: true},
		{name: "guest, login page stays available", guest: true, auth: staticAuth{}, entry: loginEntry, target: "/auth/login", wantCode: 200, wantGuest: true},
		// No guest, no provider recognises anyone: fail closed.
		{name: "no guest, no provider, ui", auth: AnonymousAuth{}, entry: "none", target: "/app/x", wantCode: 401, wantErr: "unauthenticated"},
		{name: "no guest, no provider, api", auth: AnonymousAuth{}, entry: "none", target: "/api/app/x", wantCode: 401, wantErr: "unauthenticated"},
		// No guest, one provider with a login page.
		{name: "no guest, ui redirects to login", auth: staticAuth{}, entry: loginEntry, target: "/app/x", wantCode: 302, wantLoc: "/auth/login?next=%2Fapp%2Fx"},
		{name: "no guest, redirect keeps query", auth: staticAuth{}, entry: loginEntry, target: "/app/x?a=1&b=two%20words", wantCode: 302, wantLoc: "/auth/login?next=%2Fapp%2Fx%3Fa%3D1%26b%3Dtwo%2520words"},
		{name: "no guest, redirect from mount root", auth: staticAuth{}, entry: loginEntry, target: "/app", wantCode: 302, wantLoc: "/auth/login?next=%2Fapp"},
		{name: "no guest, entry without leading slash", auth: staticAuth{}, entry: "login.html", target: "/app", wantCode: 302, wantLoc: "/auth/login.html?next=%2Fapp"},
		{name: "no guest, entry with query", auth: staticAuth{}, entry: "/login?x=1", target: "/app", wantCode: 302, wantLoc: "/auth/login?x=1&next=%2Fapp"},
		{name: "no guest, provider without ui", auth: staticAuth{}, entry: "", target: "/app/x", wantCode: 401, wantErr: "unauthenticated"},
		{name: "no guest, api is 401", auth: staticAuth{}, entry: loginEntry, target: "/api/app/x", wantCode: 401, wantErr: "unauthenticated"},
		{name: "no guest, capability is 401", auth: staticAuth{}, entry: loginEntry, target: "/api/_cap/catalog.v1/problems", wantCode: 401, wantErr: "unauthenticated"},
		{name: "no guest, login page ui exempt", auth: staticAuth{}, entry: loginEntry, target: "/auth/login", wantCode: 200, wantNone: true},
		{name: "no guest, login page subpath exempt", auth: staticAuth{}, entry: loginEntry, target: "/auth/callback?code=1", wantCode: 200, wantNone: true},
		{name: "no guest, login api exempt", auth: staticAuth{}, entry: loginEntry, target: "/api/auth/session", wantCode: 200, wantNone: true},
		{name: "no guest, login page exempt without ui", auth: staticAuth{}, entry: "", target: "/auth/login", wantCode: 200, wantNone: true},
		// A logged-in user is never touched by the policy.
		{name: "logged in, guest off", auth: staticAuth{alice}, entry: loginEntry, target: "/app/x", wantCode: 200},
		{name: "logged in, guest on", guest: true, auth: staticAuth{alice}, entry: loginEntry, target: "/api/app/x", wantCode: 200},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, signer := guestSetup(t, tc.guest, tc.auth, tc.entry)
			rec := do(h, "GET", tc.target, nil)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d (%s), want %d", rec.Code, rec.Body, tc.wantCode)
			}
			switch {
			case tc.wantErr != "":
				if got := errCode(t, rec); got != tc.wantErr {
					t.Errorf("code = %q, want %q", got, tc.wantErr)
				}
			case tc.wantLoc != "":
				if got := rec.Header().Get("Location"); got != tc.wantLoc {
					t.Errorf("Location = %q, want %q", got, tc.wantLoc)
				}
				u, err := url.Parse(rec.Header().Get("Location"))
				if err != nil {
					t.Fatal(err)
				}
				if got := u.Query().Get("next"); got != mustRequestURI(t, tc.target) {
					t.Errorf("next decodes to %q, want %q", got, tc.target)
				}
			default:
				id := forwardedIdentity(t, signer, decodeEcho(t, rec).Headers)
				switch {
				case tc.wantNone:
					if id != nil {
						t.Errorf("forwarded identity %+v, want none", id)
					}
				case tc.wantGuest:
					if id == nil || id.Subject != "user:default/guest" || !id.Guest || len(id.Groups) != 1 || id.Groups[0] != "group:default/guest" {
						t.Errorf("forwarded identity %+v, want guest", id)
					}
				default:
					if id == nil || id.Subject != "alice" || id.Guest {
						t.Errorf("forwarded identity %+v, want alice", id)
					}
				}
			}
		})
	}
}

func mustRequestURI(t *testing.T, target string) string {
	t.Helper()
	u, err := url.ParseRequestURI(target)
	if err != nil {
		t.Fatal(err)
	}
	return u.RequestURI()
}

func TestProviderIdentityIsNeverGuest(t *testing.T) {
	// Only {"guest": true} makes a guest: an identity claiming guest: true,
	// or merely named "guest", is an ordinary user.
	for _, body := range []string{
		`{"identity":{"sub":"guest","groups":["guest"]}}`,
		`{"identity":{"sub":"mallory","guest":true}}`,
		`{"identity":{"sub":"guest","groups":["guest"],"guest":true,"idp":"other"}}`,
		`{"guest":false,"identity":{"sub":"guest"}}`,
	} {
		reg, signer := authSetup(t, reply(body, 200))
		h := New(Options{Registry: reg, Signer: signer, Auth: PluginAuth{Registry: reg}})
		got := forwardedIdentity(t, signer, decodeEcho(t, do(h, "GET", "/app/x", map[string]string{"Authorization": "Bearer x"})).Headers)
		if got == nil || got.Guest || got.IdP != "idp" || got.Subject == "user:default/guest" && len(got.Groups) == 1 && got.Groups[0] != "group:default/guest" {
			t.Errorf("%s forwarded as %+v", body, got)
		}
	}
}
