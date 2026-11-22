package server

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

// reauthEnv is sessionSetup with sso honouring reauth=1 (unless noReauth)
// and sign-ins recent for 15 minutes.
func reauthEnv(t *testing.T, noReauth bool) *sessionEnv {
	e := sessionSetupWith(t, func(a *manifest.Auth) { a.Reauth = !noReauth }, nil)
	const recent = 15 * time.Minute
	e.h = New(Options{Registry: e.reg, Signer: e.signer, Auth: PluginAuth{Registry: e.reg, Sessions: e.store, RecentSignIn: recent}, Sessions: e.store, RecentSignIn: recent})
	return e
}

// signInAt goes through a sign-in started at start (a path with query) as
// alice, the provider saying authTime (raw JSON, or "" for none), and
// answers the last response and the session cookie, if any.
func (e *sessionEnv) signInAt(t *testing.T, start, authTime, cookie string) (*http.Response, *http.Cookie) {
	t.Helper()
	rec := do(e.h, "GET", start, map[string]string{"Cookie": cookie})
	loc, _ := url.Parse(rec.Header().Get("Location"))
	login := cookieOf(rec, loginCookie)
	if rec.Code != http.StatusFound || login == nil {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	body := `{"login":"` + loc.Query().Get("login") + `","identity":{"sub":"alice"}`
	if authTime != "" {
		body += `,"authTime":` + authTime
	}
	rec = e.ticket("tok-sso", body+"}")
	var out struct{ Redirect string }
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("ticket: %d %s", rec.Code, rec.Body)
	}
	rec = do(e.h, "GET", out.Redirect, map[string]string{"Cookie": strings.TrimPrefix(cookie+"; ", "; ") + loginCookie + "=" + login.Value})
	return rec.Result(), cookieOf(rec, sessionCookie)
}

func meOf(t *testing.T, e *sessionEnv, c *http.Cookie) meUser {
	t.Helper()
	var out struct{ User meUser }
	rec := do(e.h, "GET", "/_kigumi/me", map[string]string{"Cookie": c.Name + "=" + c.Value})
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.User
}

func TestReauth(t *testing.T) {
	e := reauthEnv(t, false)
	old := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	// A sign-in through the identity provider's own session, an hour after
	// the user proved who they are, is not recent.
	resp, c := e.signInAt(t, "/_kigumi/login?provider=sso&next=/app/x", `"`+old.Format(time.RFC3339)+`"`, "")
	if resp.StatusCode != http.StatusSeeOther || c == nil {
		t.Fatalf("sign-in: %d", resp.StatusCode)
	}
	if u := meOf(t, e, c); u.RecentSignIn || u.AuthTime == nil || !u.AuthTime.Equal(old) {
		t.Errorf("me: %+v", u)
	}
	// Plugins get auth_time and recentSignIn in the identity.
	rec := do(e.h, "GET", "/app/x", map[string]string{"Cookie": c.Name + "=" + c.Value})
	id, err := e.signer.Verify(decodeEcho(t, rec).Headers["X-Kigumi-Identity"][0], time.Now())
	if err != nil || !id.AuthTime.Equal(old) || id.RecentSignIn {
		t.Errorf("identity %+v %v", id, err)
	}

	// /_kigumi/reauth sends the browser through the session's plugin with
	// reauth=1, which the plugin's page gets.
	rec = do(e.h, "GET", "/_kigumi/reauth?next=/tokens/", map[string]string{"Cookie": c.Name + "=" + c.Value})
	loc := rec.Header().Get("Location")
	if rec.Code != http.StatusFound || loc != "/_kigumi/login?next=%2Ftokens%2F&provider=sso&reauth=1" {
		t.Fatalf("reauth: %d %s", rec.Code, loc)
	}
	rec = do(e.h, "GET", loc, nil)
	if l, _ := url.Parse(rec.Header().Get("Location")); l.Path != "/sso/start" || l.Query().Get("reauth") != "1" || l.Query().Has("loginHint") {
		t.Errorf("to the plugin: %s", l)
	}
	// From the session's browser, the plugin also gets the user's name as
	// it knows them, to fill in.
	rec = do(e.h, "GET", loc, map[string]string{"Cookie": c.Name + "=" + c.Value})
	if l, _ := url.Parse(rec.Header().Get("Location")); l.Query().Get("loginHint") != "alice" {
		t.Errorf("hint: %s", l)
	}
	// Signed in again: recent, and on to next.
	resp, c2 := e.signInAt(t, loc, "", c.Name+"="+c.Value)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/tokens/" || c2 == nil {
		t.Fatalf("again: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if u := meOf(t, e, c2); !u.RecentSignIn {
		t.Errorf("me after reauth: %+v", u)
	}
	rec = do(e.h, "GET", "/app/x", map[string]string{"Cookie": c2.Name + "=" + c2.Value})
	if id, _ := e.signer.Verify(decodeEcho(t, rec).Headers["X-Kigumi-Identity"][0], time.Now()); !id.RecentSignIn {
		t.Errorf("identity after reauth %+v", id)
	}
	// A reauth the identity provider did not ask the user for stops, rather
	// than sending the browser round again.
	resp, _ = e.signInAt(t, loc, `"`+old.Format(time.RFC3339)+`"`, c2.Name+"="+c2.Value)
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("not recent: %d", resp.StatusCode)
	}

	// reauth=1 is not passed to a plugin that does not declare it.
	if rec := do(reauthEnv(t, true).h, "GET", "/_kigumi/login?provider=sso&reauth=1", nil); strings.Contains(rec.Header().Get("Location"), "reauth") {
		t.Errorf("passed on: %s", rec.Header().Get("Location"))
	}
	// A future authTime is refused.
	rec = do(e.h, "GET", "/_kigumi/login?provider=sso", nil)
	l, _ := url.Parse(rec.Header().Get("Location"))
	if rec := e.ticket("tok-sso", `{"login":"`+l.Query().Get("login")+`","identity":{"sub":"alice"},"authTime":"`+time.Now().Add(time.Hour).Format(time.RFC3339)+`"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("future authTime: %d", rec.Code)
	}
}

func TestReauthRefused(t *testing.T) {
	e := reauthEnv(t, false)
	if rec := do(e.h, "GET", "/_kigumi/reauth", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("no session: %d", rec.Code)
	}
	e = reauthEnv(t, true)
	_, c := e.signInAt(t, "/_kigumi/login?provider=sso", "", "")
	rec := do(e.h, "GET", "/_kigumi/reauth?next=/x", map[string]string{"Cookie": c.Name + "=" + c.Value})
	if rec.Code != http.StatusConflict || errCode(t, rec) != "reauth_unsupported" {
		t.Errorf("unsupported: %d %s", rec.Code, rec.Body)
	}
	// A fresh sign-in with no authTime is recent; an API token never is.
	if u := meOf(t, e, c); !u.RecentSignIn {
		t.Errorf("fresh sign-in: %+v", u)
	}
}
