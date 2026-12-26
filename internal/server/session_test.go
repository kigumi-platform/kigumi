package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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
	store *session.File
	h     http.Handler
}

func sessionSetup(t *testing.T) *sessionEnv {
	return sessionSetupWith(t, nil, nil)
}

// sessionSetupWith is sessionSetup with sso's auth section changed by edit,
// and page serving sso's other paths, such as its auth.v1 calls.
func sessionSetupWith(t *testing.T, edit func(*manifest.Auth), page http.HandlerFunc) *sessionEnv {
	t.Helper()
	pwPage := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pw/signin" {
			http.SetCookie(w, &http.Cookie{Name: "pw_s", Value: "x", Path: "/"})
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(echoed{r.Method, r.URL.Path, r.URL.RawQuery, r.Header})
	}
	sso := &manifest.Auth{Label: "SSO", Sessions: manifest.SessionsCore}
	if edit != nil {
		edit(sso)
	}
	m := multiSetup(t, false,
		authProv{name: "sso", auth: sso, ui: &manifest.UI{Entry: "/start"}, answer: nullID, page: page},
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

	if text := scrape(t, e.h); !strings.Contains(text, "kigumi_sessions_active 1\n") {
		t.Error("the session is not counted")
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
	if _, ok, _ := e.store.Lookup(c.Value); ok {
		t.Error("the session outlived sign-out")
	}
	if rec := do(e.h, "GET", "/api/app/x", map[string]string{"Cookie": c.Name + "=" + c.Value}); rec.Code != http.StatusUnauthorized {
		t.Errorf("after sign-out: %d", rec.Code)
	}
	text := scrape(t, e.h)
	for _, want := range []string{`kigumi_auth_signins_total{provider="sso",result="success"} 1`, "kigumi_sessions_active 0",
		`kigumi_auth_signins_total{provider="sso",result="error"} 0`} { // from 0, for an increase() alert
		if !strings.Contains(text, want) {
			t.Errorf("missing %s", want)
		}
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

	text := scrape(t, e.h)
	for _, want := range []string{
		`kigumi_auth_signins_total{provider="sso",result="refused"} 3`,     // three bad identities
		`kigumi_auth_signins_total{provider="unknown",result="refused"} 2`, // a ticket from another browser
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %s in\n%s", want, text)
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
	if _, ok, _ := e.store.Lookup(c.Value); ok {
		t.Error("core session kept after another sign-in")
	}
	// So does its sign-out.
	c = e.signIn(t, "alice", nil)
	do(e.h, "POST", "/pw/logout", map[string]string{"Cookie": c.Name + "=" + c.Value})
	if _, ok, _ := e.store.Lookup(c.Value); ok {
		t.Error("core session kept after the provider's sign-out")
	}

	// A session of a provider no longer in the graph ends.
	token, _, err := e.store.Create("gone", session.Identity{Subject: "user:default/alice"}, "", time.Time{}, time.Time{}, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if rec := do(e.h, "GET", "/api/app/x", map[string]string{"Cookie": sessionCookie + "=" + token}); rec.Code != http.StatusUnauthorized {
		t.Errorf("session of a removed provider: %d", rec.Code)
	}
	if _, ok, _ := e.store.Lookup(token); ok {
		t.Error("session of a removed provider kept")
	}
}

func TestCoreSessionRevalidate(t *testing.T) {
	var (
		mu     sync.Mutex
		answer = `{"identity":{"sub":"alice","groups":["ops"]}}`
		got    map[string]string
	)
	set := func(a string) { mu.Lock(); answer = a; mu.Unlock() }
	check := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != sessionPath {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		json.NewDecoder(r.Body).Decode(&got)
		if answer == "" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, answer)
	}
	const every = 100 * time.Millisecond
	e := sessionSetupWith(t, func(a *manifest.Auth) { a.Revalidate = every.String() }, check)
	c := e.signIn(t, "alice", nil)
	cookie := map[string]string{"Cookie": c.Name + "=" + c.Value}
	groups := func() string {
		t.Helper()
		rec := do(e.h, "GET", "/app/x", cookie)
		if rec.Code != 200 {
			return strconv.Itoa(rec.Code)
		}
		id, err := e.signer.VerifyFor(decodeEcho(t, rec).Headers["X-Kigumi-Identity"][0], "app", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(id.Groups, ",")
	}
	if g := groups(); g != "group:default/dev" {
		t.Fatalf("before revalidation: %s", g)
	}
	time.Sleep(every)
	if g := groups(); g != "group:default/ops" {
		t.Errorf("after revalidation: %s", g)
	}
	mu.Lock()
	if got["sub"] != "user:default/alice" || got["externalId"] != "sid-1" {
		t.Errorf("session check sent %v", got)
	}
	mu.Unlock()

	// A provider that cannot answer leaves the session as it was, for up to
	// twice the interval.
	set("")
	time.Sleep(every)
	if g := groups(); g != "group:default/ops" {
		t.Errorf("provider failing, within the grace: %s", g)
	}
	time.Sleep(every)
	if g := groups(); g != "503" {
		t.Errorf("provider failing, past the grace: %s", g)
	}
	// Another user, or a malformed answer, counts as no answer.
	for _, a := range []string{`{"identity":{"sub":"bob"}}`, `{}`, `{"identity":{"sub":"alice","groups":["user:x"]}}`} {
		set(a)
		if g := groups(); g != "503" {
			t.Errorf("answer %s: %s", a, g)
		}
	}
	set(`{"identity":{"sub":"alice"}}`)
	if g := groups(); g != "" {
		t.Errorf("answered again: %q", g)
	}

	// The provider ends it.
	set(`{"identity":null}`)
	time.Sleep(every)
	if g := groups(); g != "401" && g != "302" {
		t.Errorf("ended at the provider: %s", g)
	}
	if _, ok, _ := e.store.Lookup(c.Value); ok {
		t.Error("session kept after the provider ended it")
	}
}

func TestCoreSessionLogoutTellsProvider(t *testing.T) {
	var (
		mu     sync.Mutex
		answer = `{"redirect":"https://idp.example/logout?id_token_hint=x"}`
		got    []map[string]string
	)
	page := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != providerLogoutPath {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		var in map[string]string
		json.NewDecoder(r.Body).Decode(&in)
		got = append(got, in)
		if answer == "" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, answer)
	}
	e := sessionSetupWith(t, func(a *manifest.Auth) { a.Logout = true }, page)
	logout := func() string {
		t.Helper()
		c := e.signIn(t, "alice", nil)
		rec := do(e.h, "POST", "/_kigumi/logout", map[string]string{"Cookie": c.Name + "=" + c.Value, "Sec-Fetch-Site": "same-origin"})
		checkSpec("POST", "/_kigumi/logout", rec)
		if rec.Code != http.StatusSeeOther {
			t.Fatalf("logout: %d", rec.Code)
		}
		if _, ok, _ := e.store.Lookup(c.Value); ok {
			t.Error("the session outlived the sign-out")
		}
		return rec.Header().Get("Location")
	}
	if to := logout(); to != "https://idp.example/logout?id_token_hint=x" {
		t.Errorf("to %s", to)
	}
	mu.Lock()
	if len(got) != 1 || got[0]["sub"] != "user:default/alice" || got[0]["externalId"] != "sid-1" {
		t.Errorf("told %v", got)
	}
	mu.Unlock()
	for a, want := range map[string]string{
		`{"redirect":null}`:                       "/",
		`{"redirect":"/bye"}`:                     "/bye",
		`{"redirect":"http://127.0.0.1:5556/x"}`:  "http://127.0.0.1:5556/x",
		`{"redirect":"http://idp.example/x"}`:     "/",
		`{"redirect":"//evil.example"}`:           "/",
		`{"redirect":"javascript:alert(1)"}`:      "/",
		`{"redirect":"https://u:p@idp.example/"}`: "/",
		`{}`: "/",
		``:   "/",
	} {
		mu.Lock()
		answer = a
		mu.Unlock()
		if to := logout(); to != want {
			t.Errorf("answer %q: to %s, want %s", a, to, want)
		}
	}
}

func TestCoreSessionLogoutNotTold(t *testing.T) {
	told := false
	e := sessionSetupWith(t, nil, func(w http.ResponseWriter, r *http.Request) { told = true; http.NotFound(w, r) })
	c := e.signIn(t, "alice", nil)
	rec := do(e.h, "POST", "/_kigumi/logout", map[string]string{"Cookie": c.Name + "=" + c.Value})
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" || told {
		t.Errorf("%d %s told=%v", rec.Code, rec.Header().Get("Location"), told)
	}
}

func TestCoreSessionsEnd(t *testing.T) {
	e := sessionSetup(t)
	c := e.signIn(t, "alice", nil)
	end := func(token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", sessionsEndPath, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		e.h.ServeHTTP(rec, req)
		checkSpec("POST", sessionsEndPath, rec)
		return rec
	}
	for _, x := range []struct {
		token, body string
		code        int
	}{
		{"", `{"externalId":"sid-1"}`, 401},
		{"tok-app", `{"externalId":"sid-1"}`, 403},
		{"tok-pw", `{"externalId":"sid-1"}`, 403},
		{"tok-sso", `{}`, 400},
		{"tok-sso", `{"externalId":"sid-1","sub":"x"}`, 400},
		{"tok-sso", `{"externalId":"other"}`, 200},
	} {
		if rec := end(x.token, x.body); rec.Code != x.code {
			t.Errorf("%s %s: %d %s", x.token, x.body, rec.Code, rec.Body)
		}
	}
	if _, ok, _ := e.store.Lookup(c.Value); !ok {
		t.Fatal("ended by a refused call")
	}
	if rec := end("tok-sso", `{"externalId":"sid-1"}`); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"ended":1}` {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if _, ok, _ := e.store.Lookup(c.Value); ok {
		t.Error("alive after the provider ended it")
	}
}
