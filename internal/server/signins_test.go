package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/session"
)

// observed is one call an observer got.
type observed struct {
	path, caller, token string
	ev                  Signin
}

// observerSetup builds the observers "watch", which reports each call it
// gets, and "down", which is not up and must not be called.
func observerSetup(t *testing.T) (*SigninObservers, chan observed) {
	t.Helper()
	g, err := graph.Resolve([]graph.Node{
		{Name: "down", Provides: []string{signinObserverCapability}},
		{Name: "watch", Provides: []string{signinObserverCapability}},
	})
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	got := make(chan observed, 8)
	for _, name := range []string{"down", "watch"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			o := observed{path: r.URL.Path, caller: r.Header.Get("X-Kigumi-Caller"), token: r.Header.Get("Authorization")}
			if name == "down" || json.Unmarshal(b, &o.ev) != nil {
				o.path = "unexpected call to " + name + ": " + string(b)
			}
			got <- o
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(srv.Close)
		c, _ := plugin.NewURLClient(name, srv.URL, "tok-"+name)
		reg.Add(&registry.Entry{Name: name, Client: c, Token: "tok-" + name})
		reg.SetHealth(name, name == "watch", nil)
	}
	return NewSigninObservers(reg, nil), got
}

func next(t *testing.T, got chan observed) observed {
	t.Helper()
	select {
	case o := <-got:
		return o
	case <-time.After(5 * time.Second):
		t.Fatal("the observer was not told")
	}
	return observed{}
}

// A sign-in to a core session is told to each observer that is up, as core.
func TestSigninObserversToldOfSignIn(t *testing.T) {
	obs, got := observerSetup(t)
	e := sessionSetup(t)
	e.h = New(Options{Registry: e.reg, Signer: e.signer, Auth: PluginAuth{Registry: e.reg, Sessions: e.store}, Sessions: e.store, Observers: obs})

	rec := do(e.h, "GET", "/_kigumi/login?provider=sso&next=/app/x", nil)
	loc, _ := url.Parse(rec.Header().Get("Location"))
	login := cookieOf(rec, loginCookie)
	rec = e.ticket("tok-sso", `{"login":"`+loc.Query().Get("login")+`","identity":{"sub":"carol","groups":["dev"],"name":"Carol","email":"carol@example.com","idpSubject":"0a1b-2c"}}`)
	var out struct{ Redirect string }
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("ticket: %d %s", rec.Code, rec.Body)
	}
	if rec := do(e.h, "GET", out.Redirect, map[string]string{"Cookie": loginCookie + "=" + login.Value}); rec.Code != http.StatusSeeOther {
		t.Fatalf("complete: %d %s", rec.Code, rec.Body)
	}

	o := next(t, got)
	if o.path != signinsPath || o.caller != coreCaller || o.token != "Bearer tok-watch" {
		t.Fatalf("%+v", o)
	}
	ev := o.ev
	if ev.Event != "signin" || ev.Provider != "sso" || ev.User != "user:default/carol" || strings.Join(ev.Groups, ",") != "group:default/dev" ||
		ev.Name != "Carol" || ev.Email != "carol@example.com" || ev.IdPSubject != "0a1b-2c" || time.Since(ev.At) > time.Minute {
		t.Errorf("%+v", ev)
	}
	select {
	case o := <-got:
		t.Errorf("told twice: %+v", o)
	case <-time.After(100 * time.Millisecond):
	}
}

// Without observers nothing is told, and groups are never null.
func TestSigninObserversTell(t *testing.T) {
	var none *SigninObservers
	none.tell("signin", "sso", session.Identity{Subject: "user:default/carol"}) // must not panic

	obs, got := observerSetup(t)
	obs.tell("revalidate", "sso", session.Identity{Subject: "user:default/carol"})
	if o := next(t, got); o.ev.Event != "revalidate" || o.ev.Groups == nil {
		t.Errorf("%+v", o)
	}

	for range maxSigninsInFlight {
		obs.inFlight <- struct{}{}
	}
	obs.tell("signin", "sso", session.Identity{Subject: "user:default/carol"}) // dropped, not blocked
	select {
	case o := <-got:
		t.Errorf("told while full: %+v", o)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestCheckIdPSubject(t *testing.T) {
	for s, ok := range map[string]bool{
		"":                       true,
		"00u1abcd":               true,
		"a|b@c":                  true,
		strings.Repeat("x", 256): true,
		strings.Repeat("x", 257): false,
		"line\nbreak":            false,
	} {
		if err := checkIdPSubject(s); (err == nil) != ok {
			t.Errorf("%q: %v", s, err)
		}
	}
}

// A session check that confirms a sign-in is told as revalidate, with the
// identity the provider answered.
func TestSigninObserversToldOfRevalidation(t *testing.T) {
	check := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != sessionPath {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `{"identity":{"sub":"alice","groups":["ops"],"idpSubject":"s-1"}}`)
	}
	const every = 50 * time.Millisecond
	obs, got := observerSetup(t)
	e := sessionSetupWith(t, func(a *manifest.Auth) { a.Revalidate = every.String() }, check)
	e.h = New(Options{Registry: e.reg, Signer: e.signer, Auth: PluginAuth{Registry: e.reg, Sessions: e.store, Observers: obs}, Sessions: e.store, Observers: obs})
	c := e.signIn(t, "alice", nil)
	if o := next(t, got); o.ev.Event != "signin" {
		t.Fatalf("%+v", o)
	}
	time.Sleep(every)
	if rec := do(e.h, "GET", "/app/x", map[string]string{"Cookie": c.Name + "=" + c.Value}); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if ev := next(t, got).ev; ev.Event != "revalidate" || ev.User != "user:default/alice" || strings.Join(ev.Groups, ",") != "group:default/ops" || ev.IdPSubject != "s-1" {
		t.Errorf("%+v", ev)
	}
}
