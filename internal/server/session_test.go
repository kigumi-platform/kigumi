package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/session"
)

// sessionEnv is a registry with "sso", an auth provider whose sessions core
// keeps, "pw", one with its own cookie, whose /pw/signin starts its own
// session, and core's session store.
type sessionEnv struct {
	*multiEnv
	store *session.Store
	h     http.Handler
}

func sessionSetup(t *testing.T) *sessionEnv {
	t.Helper()
	pwPage := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pw/signin" {
			http.SetCookie(w, &http.Cookie{Name: "pw_s", Value: "x", Path: "/"})
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(echoed{r.Method, r.URL.Path, r.URL.RawQuery, r.Header})
	}
	m := multiSetup(t, false,
		authProv{name: "sso", auth: &manifest.Auth{Label: "SSO", Sessions: manifest.SessionsCore}, ui: &manifest.UI{Entry: "/start"}, answer: nullID},
		authProv{name: "pw", auth: &manifest.Auth{Label: "Password", Cookies: []string{"pw_s"}}, ui: &manifest.UI{Entry: "/login", Logout: "/logout"}, answer: userID("bob"), page: pwPage},
	)
	store, err := session.Open(filepath.Join(t.TempDir(), "sessions.json"), session.Policy{IdleTimeout: time.Hour, MaxAge: 24 * time.Hour, MaxPerUser: 5})
	if err != nil {
		t.Fatal(err)
	}
	h := New(Options{Registry: m.reg, Signer: m.signer, Auth: PluginAuth{Registry: m.reg, Sessions: store}, Sessions: store})
	return &sessionEnv{m, store, h}
}

// ticket asks for a ticket as plugin token's owner.
func (e *sessionEnv) ticket(token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/_kigumi/login/tickets", strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	checkSpec("POST", req.URL.Path, rec)
	return rec
}

func cookieOf(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	var found *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			found = c
		}
	}
	return found
}

// signIn goes through a sign-in through sso as sub and returns the session
// cookie, with hdr on each browser request.
func (e *sessionEnv) signIn(t *testing.T, sub string, hdr map[string]string) *http.Cookie {
	t.Helper()
	with := func(cookie string) map[string]string {
		out := map[string]string{"Cookie": cookie}
		for k, v := range hdr {
			out[k] = v
		}
		return out
	}
	rec := do(e.h, "GET", "/_kigumi/login?provider=sso&next=/app/x", with(""))
	loc, _ := url.Parse(rec.Header().Get("Location"))
	login := cookieOf(rec, loginCookie)
	if rec.Code != http.StatusFound || loc.Path != "/sso/start" || login == nil || !login.HttpOnly || login.Path != loginPath {
		t.Fatalf("start: %d %s %+v", rec.Code, loc, login)
	}
	rec = e.ticket("tok-sso", `{"login":"`+loc.Query().Get("login")+`","identity":{"sub":"`+sub+`","groups":["dev"]},"externalId":"sid-1"}`)
	var out struct{ Redirect string }
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("ticket: %d %s", rec.Code, rec.Body)
	}
	rec = do(e.h, "GET", out.Redirect, with(loginCookie+"="+login.Value))
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/app/x" {
		t.Fatalf("complete: %d %s %s", rec.Code, rec.Header().Get("Location"), rec.Body)
	}
	if c := cookieOf(rec, loginCookie); c == nil || c.MaxAge >= 0 {
		t.Errorf("login cookie not removed: %+v", c)
	}
	name := sessionCookie
	if hdr["X-Forwarded-Proto"] == "https" {
		name = secureSessionCookie
	}
	c := cookieOf(rec, name)
	if c == nil || !c.HttpOnly || c.Path != "/" || c.SameSite != http.SameSiteLaxMode || c.Secure != (name == secureSessionCookie) {
		t.Fatalf("session cookie %+v", c)
	}
	if pw := cookieOf(rec, "pw_s"); pw == nil || pw.MaxAge >= 0 {
		t.Errorf("the other provider's session not ended: %+v", pw)
	}
	return c
}

func TestCoreSessionSignIn(t *testing.T) {
	e := sessionSetup(t)
	var me meResponse
	json.Unmarshal(do(e.h, "GET", "/_kigumi/me", nil).Body.Bytes(), &me)
	if len(me.Logins) != 2 || me.Logins[0].Href != "/_kigumi/login?provider=sso" || me.Logins[1].Href != "/pw/login" {
		t.Fatalf("logins %+v", me.Logins)
	}

	c := e.signIn(t, "alice", nil)
	cookie := map[string]string{"Cookie": c.Name + "=" + c.Value + "; pw_s=1"}
	rec := do(e.h, "GET", "/app/x", cookie)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got := decodeEcho(t, rec)
	if strings.Contains(strings.Join(got.Headers["Cookie"], ";"), c.Value) {
		t.Error("the session cookie reached a plugin")
	}
	id, err := e.signer.VerifyFor(got.Headers["X-Kigumi-Identity"][0], "app", time.Now())
	if err != nil || id.Subject != "user:default/alice" || len(id.Groups) != 1 || id.Groups[0] != "group:default/dev" || id.IdP != "sso" {
		t.Fatalf("%+v %v", id, err)
	}
	if asked := e.asked(); len(asked) > 0 {
		t.Errorf("providers asked despite a session: %v", asked)
	}

	me = meResponse{}
	json.Unmarshal(do(e.h, "GET", "/_kigumi/me", cookie).Body.Bytes(), &me)
	if me.User == nil || me.User.Sub != "user:default/alice" || me.Logout == nil || *me.Logout != "/_kigumi/logout" {
		t.Fatalf("me %+v", me)
	}

	// Signing out ends it, from this site only.
	if rec := do(e.h, "POST", "/_kigumi/logout", map[string]string{"Cookie": cookie["Cookie"], "Sec-Fetch-Site": "cross-site"}); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site sign-out: %d", rec.Code)
	}
	if rec := do(e.h, "POST", "/_kigumi/logout", map[string]string{"Cookie": cookie["Cookie"], "Origin": "https://evil.example"}); rec.Code != http.StatusForbidden {
		t.Errorf("foreign Origin sign-out: %d", rec.Code)
	}
	rec = do(e.h, "POST", "/_kigumi/logout", map[string]string{"Cookie": cookie["Cookie"], "Sec-Fetch-Site": "same-origin", "Origin": "http://example.com"})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("sign-out: %d", rec.Code)
	}
	if x := cookieOf(rec, sessionCookie); x == nil || x.MaxAge >= 0 {
		t.Errorf("session cookie not removed: %+v", x)
	}
	if _, ok := e.store.Lookup(c.Value); ok {
		t.Error("the session outlived sign-out")
	}
	if rec := do(e.h, "GET", "/api/app/x", map[string]string{"Cookie": c.Name + "=" + c.Value}); rec.Code != http.StatusUnauthorized {
		t.Errorf("after sign-out: %d", rec.Code)
	}
}

func TestCoreSessionTickets(t *testing.T) {
	e := sessionSetup(t)
	start := func() string {
		loc, _ := url.Parse(do(e.h, "GET", "/_kigumi/login?provider=sso", nil).Header().Get("Location"))
		return loc.Query().Get("login")
	}
	id := start()
	for _, tt := range []struct {
		token, body string
		status      int
	}{
		{"", `{"login":"` + id + `","identity":{"sub":"alice"}}`, 401},
		{"tok-pw", `{"login":"` + id + `","identity":{"sub":"alice"}}`, 403}, // keeps its own sessions
		{"tok-app", `{"login":"` + id + `","identity":{"sub":"alice"}}`, 403},
		{"tok-sso", `{"login":"` + id + `","identity":{"sub":"group:default/x"}}`, 400},
		{"tok-sso", `{"login":"` + id + `","identity":{"sub":"alice","groups":["user:bob"]}}`, 400},
		{"tok-sso", `{"login":"` + id + `","identity":{}}`, 400},
		{"tok-sso", `{"login":"` + id + `","identity":{"sub":"alice"},"notAfter":"2001-01-01T00:00:00Z"}`, 400},
		{"tok-sso", `{"login":"` + id + `","identity":{"sub":"alice"},"extra":1}`, 400},
		{"tok-sso", `{"login":"nope","identity":{"sub":"alice"}}`, 404},
		{"tok-sso", `{"login":"` + id + `","identity":{"sub":"alice"}}`, 201},
		{"tok-sso", `{"login":"` + id + `","identity":{"sub":"alice"}}`, 404}, // one ticket per sign-in
	} {
		if rec := e.ticket(tt.token, tt.body); rec.Code != tt.status {
			t.Errorf("%s %s: %d %s", tt.token, tt.body, rec.Code, rec.Body)
		}
	}

	// A ticket from another browser's sign-in fails, and is spent.
	rec := e.ticket("tok-sso", `{"login":"`+start()+`","identity":{"sub":"alice"}}`)
	var out struct{ Redirect string }
	json.Unmarshal(rec.Body.Bytes(), &out)
	for _, cookie := range []string{"", loginCookie + "=someone-else"} {
		rec := do(e.h, "GET", out.Redirect, map[string]string{"Cookie": cookie})
		if rec.Code != http.StatusBadRequest || cookieOf(rec, sessionCookie) != nil {
			t.Errorf("cookie %q: %d", cookie, rec.Code)
		}
	}

	// Only providers whose sessions core keeps start sign-ins here.
	for _, p := range []string{"pw", "app", "nope", ""} {
		if rec := do(e.h, "GET", "/_kigumi/login?provider="+p, nil); rec.Code != http.StatusNotFound {
			t.Errorf("provider %q: %d", p, rec.Code)
		}
	}
	// next stays on this site.
	for next, want := range map[string]string{"//evil.example/x": "/", "https://evil.example": "/", "/\\evil": "/", "/docs/?a=1": "/docs/?a=1"} {
		rec := do(e.h, "GET", "/_kigumi/login?provider=sso&next="+url.QueryEscape(next), nil)
		loc, _ := url.Parse(rec.Header().Get("Location"))
		lid, secret := loc.Query().Get("login"), cookieOf(rec, loginCookie).Value
		rec = e.ticket("tok-sso", `{"login":"`+lid+`","identity":{"sub":"alice"}}`)
		json.Unmarshal(rec.Body.Bytes(), &out)
		if rec := do(e.h, "GET", out.Redirect, map[string]string{"Cookie": loginCookie + "=" + secret}); rec.Header().Get("Location") != want {
			t.Errorf("next %q: to %q, want %q", next, rec.Header().Get("Location"), want)
		}
	}
}

func TestCoreSessionHTTPS(t *testing.T) {
	e := sessionSetup(t)
	https := map[string]string{"X-Forwarded-Proto": "https"}
	c := e.signIn(t, "alice", https)
	if rec := do(e.h, "GET", "/api/app/x", map[string]string{"Cookie": secureSessionCookie + "=" + c.Value, "X-Forwarded-Proto": "https"}); rec.Code != 200 {
		t.Errorf("__Host- cookie over https: %d", rec.Code)
	}
	// Over https a cookie without the prefix, which another site on the
	// domain could have set, does not count.
	if rec := do(e.h, "GET", "/api/app/x", map[string]string{"Cookie": sessionCookie + "=" + c.Value, "X-Forwarded-Proto": "https"}); rec.Code != http.StatusUnauthorized {
		t.Errorf("plain cookie over https: %d", rec.Code)
	}
}

func TestCoreSessionEndsWithOthers(t *testing.T) {
	e := sessionSetup(t)
	// Signing in through a provider with its own sessions ends core's.
	c := e.signIn(t, "alice", nil)
	rec := do(e.h, "GET", "/pw/signin", map[string]string{"Cookie": c.Name + "=" + c.Value})
	if x := cookieOf(rec, sessionCookie); x == nil || x.MaxAge >= 0 {
		t.Errorf("core session cookie kept: %+v", x)
	}
	if _, ok := e.store.Lookup(c.Value); ok {
		t.Error("core session kept after another sign-in")
	}
	// So does its sign-out.
	c = e.signIn(t, "alice", nil)
	do(e.h, "POST", "/pw/logout", map[string]string{"Cookie": c.Name + "=" + c.Value})
	if _, ok := e.store.Lookup(c.Value); ok {
		t.Error("core session kept after the provider's sign-out")
	}

	// A session of a provider no longer in the graph ends.
	token, _, err := e.store.Create("gone", session.Identity{Subject: "user:default/alice"}, "", time.Time{}, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if rec := do(e.h, "GET", "/api/app/x", map[string]string{"Cookie": sessionCookie + "=" + token}); rec.Code != http.StatusUnauthorized {
		t.Errorf("session of a removed provider: %d", rec.Code)
	}
	if _, ok := e.store.Lookup(token); ok {
		t.Error("session of a removed provider kept")
	}
}
