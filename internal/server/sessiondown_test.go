package server

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/session"
)

// downStore is a session store that can be away.
type downStore struct {
	session.Store
	down bool
}

func (d *downStore) Lookup(t string) (*session.Session, bool, error) {
	if d.down {
		return nil, false, session.ErrUnavailable
	}
	return d.Store.Lookup(t)
}
func (d *downStore) Delete(t string) (*session.Session, error) {
	if d.down {
		return nil, session.ErrUnavailable
	}
	return d.Store.Delete(t)
}
func (d *downStore) Create(p string, id session.Identity, x string, a, b time.Time, ip, ua, r string) (string, *session.Session, error) {
	if d.down {
		return "", nil, session.ErrUnavailable
	}
	return d.Store.Create(p, id, x, a, b, ip, ua, r)
}

type downLogins struct {
	session.Logins
	down bool
}

func (d *downLogins) Start(p, n string, r bool) (string, string, error) {
	if d.down {
		return "", "", session.ErrUnavailable
	}
	return d.Logins.Start(p, n, r)
}
func (d *downLogins) Redeem(t, s string) (*session.Login, error) {
	if d.down {
		return nil, session.ErrUnavailable
	}
	return d.Logins.Redeem(t, s)
}

// TestSessionStoreDown has nobody signed out, or told so, while sessions
// cannot be read.
func TestSessionStoreDown(t *testing.T) {
	e := sessionSetup(t)
	st, lo := &downStore{Store: e.store}, &downLogins{Logins: session.NewLogins()}
	e.h = New(Options{Registry: e.reg, Signer: e.signer, Auth: PluginAuth{Registry: e.reg, Sessions: st}, Sessions: st, Logins: lo})
	c := e.signIn(t, "carol", nil)
	html := map[string]string{"Cookie": c.Name + "=" + c.Value, "Accept": "text/html"}
	loggedIn := do(e.h, "GET", "/_kigumi/login?provider=sso&next=/app/x", map[string]string{})
	login := cookieOf(loggedIn, loginCookie)

	st.down, lo.down = true, true
	for _, x := range []struct{ method, path string }{{"GET", "/app/x"}, {"POST", "/_kigumi/logout"}, {"GET", "/_kigumi/login?provider=sso"}, {"GET", "/_kigumi/reauth"}} {
		rec := do(e.h, x.method, x.path, html)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "Sign-in is not available right now") {
			t.Errorf("%s %s: %d %s", x.method, x.path, rec.Code, rec.Body)
		}
		if len(rec.Result().Cookies()) != 0 {
			t.Errorf("%s %s changes cookies: %v", x.method, x.path, rec.Result().Cookies())
		}
	}
	if rec := do(e.h, "GET", "/_kigumi/me", map[string]string{"Cookie": c.Name + "=" + c.Value}); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "auth_unavailable") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	// A sign-in on its way back keeps its cookie, and goes on later.
	loc, _ := url.Parse(loggedIn.Header().Get("Location"))
	lo.down = false
	rec := e.ticket("tok-sso", `{"login":"`+loc.Query().Get("login")+`","identity":{"sub":"carol"}}`)
	redirect := strings.Split(strings.Split(rec.Body.String(), `"redirect":"`)[1], `"`)[0]
	lo.down = true
	with := map[string]string{"Cookie": loginCookie + "=" + login.Value, "Accept": "text/html"}
	if rec := do(e.h, "GET", redirect, with); rec.Code != http.StatusServiceUnavailable || len(rec.Result().Cookies()) != 0 {
		t.Errorf("%d %v", rec.Code, rec.Result().Cookies())
	}
	st.down, lo.down = false, false
	if rec := do(e.h, "GET", redirect, with); rec.Code != http.StatusSeeOther {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if rec := do(e.h, "GET", "/_kigumi/me", map[string]string{"Cookie": c.Name + "=" + c.Value}); rec.Code != http.StatusOK {
		t.Errorf("signed out by an outage: %d", rec.Code)
	}
}
