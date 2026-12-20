package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/session"
)

// sessionsEnv is a registry with "sso", an auth provider whose sessions core
// keeps and which hears of sign-outs, a ui.v1 "shell" at /ui and "perm", a
// permission.v1 provider granting core.sessions.manage to admin only.
type sessionsEnv struct {
	h     http.Handler
	store *session.Store

	mu   sync.Mutex
	told []string // externalIds sso heard ended
}

func sessionsSetup(t *testing.T) *sessionsEnv {
	t.Helper()
	env := &sessionsEnv{}
	nodes := []graph.Node{
		{Name: "sso", Mount: "/sso", Provides: []string{"auth.v1"}},
		{Name: "shell", Mount: "/ui", Provides: []string{"ui.v1"}},
		{Name: "perm", Mount: "/perm", Provides: []string{"permission.v1"}},
	}
	g, err := graph.Resolve(nodes)
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	handlers := map[string]http.HandlerFunc{
		"sso": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == providerLogoutPath {
				var in map[string]string
				json.NewDecoder(r.Body).Decode(&in)
				env.mu.Lock()
				env.told = append(env.told, in["externalId"])
				env.mu.Unlock()
				io.WriteString(w, `{"redirect":null}`)
				return
			}
			io.WriteString(w, nullID)
		},
		"shell": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) },
		"perm": func(w http.ResponseWriter, r *http.Request) {
			id, err := signer.VerifyFor(r.Header.Get("X-Kigumi-Identity"), "perm", time.Now())
			var in struct{ Checks []struct{ Permission string } }
			json.NewDecoder(r.Body).Decode(&in)
			var res []map[string]bool
			for _, c := range in.Checks {
				res = append(res, map[string]bool{"allow": err == nil && id.Subject == "user:default/admin" && c.Permission == sessionsManage})
			}
			json.NewEncoder(w).Encode(map[string]any{"results": res})
		},
	}
	manifests := map[string]*manifest.Manifest{
		"sso":   {Auth: &manifest.Auth{Label: "Acme SSO", Sessions: manifest.SessionsCore, Logout: true}, UI: &manifest.UI{Entry: "/start"}},
		"shell": {UI: &manifest.UI{Entry: "/"}},
		"perm":  {},
	}
	for _, n := range nodes {
		srv := httptest.NewServer(handlers[n.Name])
		t.Cleanup(srv.Close)
		c, err := plugin.NewURLClient(n.Name, srv.URL, "tok-"+n.Name)
		if err != nil {
			t.Fatal(err)
		}
		reg.Add(&registry.Entry{Name: n.Name, Mount: n.Mount, Manifest: manifests[n.Name], Client: c, Token: "tok-" + n.Name})
		reg.SetHealth(n.Name, true, nil)
	}
	env.store, err = session.Open(filepath.Join(t.TempDir(), "sessions.json"), session.Policy{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour, MaxPerUser: 5})
	if err != nil {
		t.Fatal(err)
	}
	env.h = New(Options{Registry: reg, Signer: signer, Auth: PluginAuth{Registry: reg, Sessions: env.store}, Sessions: env.store,
		Permissions: NewPermissionChecker(reg, signer)})
	return env
}

// signIn starts a session for user through sso and returns its cookie
// header and id.
func (e *sessionsEnv) signIn(t *testing.T, user, externalID string) (map[string]string, string) {
	t.Helper()
	tok, x, err := e.store.Create("sso", session.Identity{Subject: "user:default/" + user}, externalID, time.Time{}, time.Time{}, "10.0.0.1", "Firefox", "")
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{"Cookie": sessionCookie + "=" + tok}, x.ID
}

func (e *sessionsEnv) call(t *testing.T, method, path string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	rec := do(e.h, method, path, hdr)
	checkSpec(method, strings.SplitN(path, "?", 2)[0], rec)
	return rec
}

type sessionsList struct {
	User   string        `json:"user"`
	Manage bool          `json:"manage"`
	Items  []sessionView `json:"items"`
}

func (e *sessionsEnv) list(t *testing.T, as map[string]string, query string) sessionsList {
	t.Helper()
	rec := e.call(t, "GET", sessionsPath+query, as)
	var out sessionsList
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("list%s: %d %s", query, rec.Code, rec.Body)
	}
	return out
}

func with(h map[string]string, k, v string) map[string]string {
	out := map[string]string{k: v}
	for a, b := range h {
		out[a] = b
	}
	return out
}

func TestSessionsList(t *testing.T) {
	e := sessionsSetup(t)
	alice, mine := e.signIn(t, "alice", "a1")
	_, other := e.signIn(t, "alice", "a2")
	e.signIn(t, "bob", "b1")
	admin, _ := e.signIn(t, "admin", "x")

	got := e.list(t, alice, "")
	if got.User != "user:default/alice" || got.Manage || len(got.Items) != 2 {
		t.Fatalf("%+v", got)
	}
	for _, it := range got.Items {
		if it.Current != (it.ID == mine) || it.Provider != "sso" || it.ProviderLabel != "Acme SSO" || it.IP != "10.0.0.1" || it.UserAgent != "Firefox" {
			t.Errorf("item %+v", it)
		}
		if it.ID != mine && it.ID != other {
			t.Errorf("not alice's: %+v", it)
		}
	}
	if got := e.list(t, alice, "?user=alice"); len(got.Items) != 2 {
		t.Errorf("own by ref: %+v", got)
	}
	if rec := e.call(t, "GET", sessionsPath+"?user=bob", alice); rec.Code != http.StatusForbidden {
		t.Errorf("another user's: %d", rec.Code)
	}
	if rec := e.call(t, "GET", sessionsPath+"?user=group:default/dev", alice); rec.Code != http.StatusBadRequest {
		t.Errorf("not a user: %d", rec.Code)
	}
	if got := e.list(t, admin, "?user=bob"); !got.Manage || got.User != "user:default/bob" || len(got.Items) != 1 || got.Items[0].Current {
		t.Errorf("admin: %+v", got)
	}
	if rec := e.call(t, "GET", sessionsPath, nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous: %d", rec.Code)
	}
}

// The list names the user from their latest session, and links no profile
// when users do not come from the catalog.
func TestSessionsListNameAndProfile(t *testing.T) {
	e := sessionsSetup(t)
	admin, _ := e.signIn(t, "admin", "x")
	if _, _, err := e.store.Create("sso", session.Identity{Subject: "user:default/carol", Name: "Carol Example"}, "c1", time.Time{}, time.Time{}, "", "", ""); err != nil {
		t.Fatal(err)
	}
	rec := e.call(t, "GET", sessionsPath+"?user=carol", admin)
	var got struct {
		Name    string  `json:"name"`
		Profile *string `json:"profile"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Name != "Carol Example" || got.Profile != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestSessionsEnd(t *testing.T) {
	e := sessionsSetup(t)
	alice, mine := e.signIn(t, "alice", "a1")
	_, other := e.signIn(t, "alice", "a2")
	_, bobs := e.signIn(t, "bob", "b1")
	admin, _ := e.signIn(t, "admin", "x")

	if rec := e.call(t, "DELETE", sessionsPath+"/"+other, with(alice, "Sec-Fetch-Site", "cross-site")); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site: %d", rec.Code)
	}
	if rec := e.call(t, "DELETE", sessionsPath+"/"+other, with(alice, "Sec-Fetch-Site", "same-origin")); rec.Code != http.StatusNoContent || cookieOf(rec, sessionCookie) != nil {
		t.Fatalf("own other: %d %v", rec.Code, rec.Result().Cookies())
	}
	if l := e.list(t, alice, ""); len(l.Items) != 1 || l.Items[0].ID != mine {
		t.Errorf("after: %+v", l)
	}
	// Another user's session is none to alice, and the admin's to end.
	if rec := e.call(t, "DELETE", sessionsPath+"/"+bobs, alice); rec.Code != http.StatusNotFound {
		t.Errorf("bob's as alice: %d", rec.Code)
	}
	if rec := e.call(t, "DELETE", sessionsPath+"/"+bobs, admin); rec.Code != http.StatusNoContent {
		t.Errorf("bob's as admin: %d", rec.Code)
	}
	if rec := e.call(t, "DELETE", sessionsPath+"/nope", alice); rec.Code != http.StatusNotFound {
		t.Errorf("unknown: %d", rec.Code)
	}
	// Ending the current session signs this browser out.
	rec := e.call(t, "DELETE", sessionsPath+"/"+mine, alice)
	if c := cookieOf(rec, sessionCookie); rec.Code != http.StatusNoContent || c == nil || c.MaxAge >= 0 {
		t.Fatalf("current: %d %+v", rec.Code, c)
	}
	if rec := e.call(t, "GET", sessionsPath, alice); rec.Code != http.StatusUnauthorized {
		t.Errorf("signed out still lists: %d", rec.Code)
	}
	e.mu.Lock()
	if strings.Join(e.told, ",") != "a2,b1,a1" {
		t.Errorf("sso heard of %v", e.told)
	}
	e.mu.Unlock()
}

func TestSessionsEndAll(t *testing.T) {
	e := sessionsSetup(t)
	alice, _ := e.signIn(t, "alice", "a1")
	e.signIn(t, "alice", "a2")
	bob, _ := e.signIn(t, "bob", "b1")
	e.signIn(t, "bob", "b2")
	admin, _ := e.signIn(t, "admin", "x")

	if rec := e.call(t, "DELETE", sessionsPath, alice); rec.Code != http.StatusBadRequest {
		t.Errorf("no user: %d", rec.Code)
	}
	if rec := e.call(t, "DELETE", sessionsPath+"?user=bob", alice); rec.Code != http.StatusForbidden {
		t.Errorf("bob's as alice: %d", rec.Code)
	}
	rec := e.call(t, "DELETE", sessionsPath+"?user=bob", admin)
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"ended":2}` {
		t.Fatalf("as admin: %d %s", rec.Code, rec.Body)
	}
	if rec := e.call(t, "GET", sessionsPath, bob); rec.Code != http.StatusUnauthorized {
		t.Errorf("bob still signed in: %d", rec.Code)
	}
	// Signing out everywhere, this browser included.
	rec = e.call(t, "DELETE", sessionsPath+"?user=user:default/alice", alice)
	if c := cookieOf(rec, sessionCookie); rec.Code != 200 || c == nil || c.MaxAge >= 0 {
		t.Fatalf("own: %d %s %+v", rec.Code, rec.Body, c)
	}
	e.mu.Lock()
	if len(e.told) != 4 {
		t.Errorf("sso heard of %v", e.told)
	}
	e.mu.Unlock()
}

func TestSessionsMeAndPermissions(t *testing.T) {
	e := sessionsSetup(t)
	alice, _ := e.signIn(t, "alice", "a1")
	var me meResponse
	json.Unmarshal(do(e.h, "GET", "/_kigumi/me", alice).Body.Bytes(), &me)
	if me.Sessions == nil || *me.Sessions != "/ui/sessions" {
		t.Errorf("me.sessions %v", me.Sessions)
	}
	if me.Settings == nil || *me.Settings != "/ui/settings" {
		t.Errorf("me.settings %v", me.Settings)
	}
	me = meResponse{}
	json.Unmarshal(do(e.h, "GET", "/_kigumi/me", nil).Body.Bytes(), &me)
	if me.User != nil || me.Sessions != nil || me.Settings != nil {
		t.Errorf("anonymous me %+v", me)
	}
	rec := do(e.h, "GET", "/_kigumi/permissions", map[string]string{"Authorization": "Bearer tok-perm"})
	if !strings.Contains(rec.Body.String(), `"name":"core.sessions.manage"`) {
		t.Errorf("permissions %s", rec.Body)
	}
}

func TestSessionsOff(t *testing.T) {
	m := multiSetup(t, true, authProv{name: "pw", auth: &manifest.Auth{Label: "pw", Cookies: []string{"pw_s"}}, ui: &manifest.UI{Entry: "/login"}, answer: userID("bob")})
	h := m.handler()
	if rec := do(h, "GET", sessionsPath, map[string]string{"Cookie": "pw_s=x"}); rec.Code != http.StatusNotFound {
		t.Errorf("list: %d", rec.Code)
	}
	var me meResponse
	json.Unmarshal(do(h, "GET", "/_kigumi/me", map[string]string{"Cookie": "pw_s=x"}).Body.Bytes(), &me)
	if me.User == nil || me.Sessions != nil {
		t.Errorf("me %+v", me)
	}
}
