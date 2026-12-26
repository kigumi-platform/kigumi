package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// accountEnv is a registry with "tokens", an auth plugin that hands over
// service accounts, "basic", one that may not, a catalog "cat" holding
// entities, and an "app" echo plugin.
type accountEnv struct {
	reg    *registry.Registry
	signer *identity.Signer

	mu       sync.Mutex
	answer   map[string]string // authenticate answer by plugin
	entities map[string]string // catalog entity bodies by kind/ns/name; missing is 404
	down     bool              // the catalog answers 500
	partial  bool              // missing is 503 not_complete: the catalog has not read every source
	seen     string            // the X-Kigumi-Identity of the catalog's last call
}

func (e *accountEnv) set(f func(*accountEnv)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	f(e)
}

const deployBot = `{"kind":"ServiceAccount","metadata":{"name":"deploy-bot","title":"Deploy bot"},
  "relations":[{"type":"ownedBy","targetRef":"group:default/dev"},{"type":"memberOf","targetRef":"group:default/deployers"},{"type":"memberOf","targetRef":"group:default/dev"}]}`

func accountSetup(t *testing.T, tokens *manifest.Auth) *accountEnv {
	t.Helper()
	env := &accountEnv{
		answer:   map[string]string{"tokens": `{"identity":{"sub":"serviceaccount:default/deploy-bot","credential":"t1"}}`, "basic": `{"identity":null}`},
		entities: map[string]string{"serviceaccount/default/deploy-bot": deployBot, "group/default/dev": `{"kind":"Group"}`},
	}
	g, err := graph.Resolve([]graph.Node{
		{Name: "app", Mount: "/app"},
		{Name: "basic", Provides: []string{"auth.v1"}, Mount: "/basic"},
		{Name: "tokens", Provides: []string{"auth.v1"}, Mount: "/tokens"},
		{Name: "cat", Provides: []string{"catalog.v1"}, Mount: "/catalog"},
	})
	if err != nil {
		t.Fatal(err)
	}
	env.reg = registry.New(g)
	add := func(name, mount string, m *manifest.Manifest, h http.HandlerFunc) {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		c, _ := plugin.NewURLClient(name, srv.URL, "tok-"+name)
		env.reg.Add(&registry.Entry{Name: name, Mount: mount, Client: c, Token: "tok-" + name, Manifest: m})
		env.reg.SetHealth(name, true, nil)
	}
	auth := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			env.mu.Lock()
			body := env.answer[name]
			env.mu.Unlock()
			_, _ = w.Write([]byte(body))
		}
	}
	appClient, _ := plugin.NewURLClient("app", echoServer(t).URL, "tok-app")
	env.reg.Add(&registry.Entry{Name: "app", Mount: "/app", Client: appClient, Token: "tok-app"})
	env.reg.SetHealth("app", true, nil)
	add("basic", "/basic", &manifest.Manifest{Version: "1.0.0", Auth: &manifest.Auth{Label: "Basic"}}, auth("basic"))
	add("tokens", "/tokens", &manifest.Manifest{Version: "1.0.0", Auth: tokens}, auth("tokens"))
	add("cat", "/catalog", &manifest.Manifest{Version: "1.0.0"}, func(w http.ResponseWriter, r *http.Request) {
		env.mu.Lock()
		defer env.mu.Unlock()
		env.seen = r.Header.Get("X-Kigumi-Identity")
		body, ok := env.entities[strings.TrimPrefix(r.URL.Path, catalogEntities)]
		switch {
		case env.down:
			w.WriteHeader(500)
		case !ok && env.partial:
			w.WriteHeader(503)
			_, _ = w.Write([]byte(entityNotComplete))
		case !ok:
			w.WriteHeader(404)
			_, _ = w.Write([]byte(entityNotFound))
		default:
			_, _ = w.Write([]byte(body))
		}
	})
	if env.signer, err = identity.GenerateSigner(); err != nil {
		t.Fatal(err)
	}
	return env
}

func (e *accountEnv) auth() PluginAuth {
	return PluginAuth{Registry: e.reg, Accounts: NewCatalogResolver(e.reg)}
}

func withToken(r *http.Request) *http.Request {
	r.Header.Set("Authorization", "Bearer kgm_x")
	return r
}

var accountsOn = &manifest.Auth{Label: "Tokens", ServiceAccounts: true}

// The plugin that hands over service accounts names one; core takes the
// rest from its entity, and lets nobody in once the entity, or its owner,
// is gone.
func TestServiceAccountAuthenticate(t *testing.T) {
	env := accountSetup(t, accountsOn)
	get := func() (*identity.Identity, error) {
		t.Helper()
		return env.auth().Authenticate(withToken(httptest.NewRequest("GET", "/app/x", nil)))
	}
	id, err := get()
	if err != nil || id == nil {
		t.Fatalf("%v %v", id, err)
	}
	if id.Subject != "serviceaccount:default/deploy-bot" || !id.ServiceAccount() || id.Name != "Deploy bot" || id.IdP != "tokens" ||
		id.Credential != "t1" || !slices.Equal(id.Groups, []string{"group:default/deployers", "group:default/dev"}) {
		t.Errorf("identity %+v", id)
	}

	for name, f := range map[string]func(*accountEnv){
		"no entity":  func(e *accountEnv) { delete(e.entities, "serviceaccount/default/deploy-bot") },
		"owner gone": func(e *accountEnv) { delete(e.entities, "group/default/dev") },
		"nobody owns it": func(e *accountEnv) {
			e.entities["serviceaccount/default/deploy-bot"] = `{"kind":"ServiceAccount","relations":[]}`
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := accountSetup(t, accountsOn)
			env.set(f)
			if id, err := env.auth().Authenticate(withToken(httptest.NewRequest("GET", "/app/x", nil))); id != nil || err != nil {
				t.Errorf("%+v %v", id, err)
			}
		})
	}
	// A catalog that has not read every source cannot say an entity is
	// gone: the account is unavailable, not unknown, and that is not kept.
	for name, f := range map[string]func(*accountEnv){
		"no entity yet": func(e *accountEnv) { delete(e.entities, "serviceaccount/default/deploy-bot") },
		"no owner yet":  func(e *accountEnv) { delete(e.entities, "group/default/dev") },
	} {
		t.Run(name, func(t *testing.T) {
			env := accountSetup(t, accountsOn)
			env.set(func(e *accountEnv) { e.partial = true; f(e) })
			a := env.auth()
			if id, err := a.Authenticate(withToken(httptest.NewRequest("GET", "/app/x", nil))); id != nil || !errors.Is(err, ErrAuthUnavailable) {
				t.Errorf("%+v %v", id, err)
			}
			env.set(func(e *accountEnv) {
				e.entities["serviceaccount/default/deploy-bot"], e.entities["group/default/dev"] = deployBot, `{"kind":"Group"}`
			})
			if id, err := a.Authenticate(withToken(httptest.NewRequest("GET", "/app/x", nil))); id == nil || err != nil {
				t.Errorf("once read: %+v %v", id, err)
			}
		})
	}
	t.Run("catalog down fails closed", func(t *testing.T) {
		env := accountSetup(t, accountsOn)
		env.set(func(e *accountEnv) { e.down = true })
		if id, err := env.auth().Authenticate(withToken(httptest.NewRequest("GET", "/app/x", nil))); id != nil || err == nil {
			t.Errorf("%+v %v", id, err)
		}
	})
	for name, answer := range map[string]string{
		"groups":    `{"identity":{"sub":"serviceaccount:default/deploy-bot","groups":["admins"]}}`,
		"name":      `{"identity":{"sub":"serviceaccount:default/deploy-bot","name":"Root"}}`,
		"delegated": `{"identity":{"sub":"serviceaccount:default/deploy-bot","delegated":true}}`,
		"namespace": `{"identity":{"sub":"serviceaccount:team-a/deploy-bot"}}`,
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			env := accountSetup(t, accountsOn)
			env.set(func(e *accountEnv) { e.answer["tokens"] = answer })
			if id, err := env.auth().Authenticate(withToken(httptest.NewRequest("GET", "/app/x", nil))); id != nil || err == nil {
				t.Errorf("%+v %v", id, err)
			}
		})
	}
}

// Only one plugin hands over service accounts: one that says so, without
// an identity prefix, and alone in saying so.
func TestServiceAccountSource(t *testing.T) {
	t.Run("a plugin that does not say so", func(t *testing.T) {
		env := accountSetup(t, accountsOn)
		env.set(func(e *accountEnv) { e.answer["basic"] = `{"identity":{"sub":"serviceaccount:default/deploy-bot"}}` })
		if id, err := env.auth().Authenticate(withToken(httptest.NewRequest("GET", "/app/x", nil))); id != nil || err == nil {
			t.Errorf("%+v %v", id, err)
		}
	})
	t.Run("two plugins say so", func(t *testing.T) {
		env := accountSetup(t, accountsOn)
		basic, _ := env.reg.Get("basic")
		basic.Manifest.Auth.ServiceAccounts = true
		if _, err := env.auth().Authenticate(withToken(httptest.NewRequest("GET", "/app/x", nil))); err == nil || !strings.Contains(err.Error(), "only one may") {
			t.Errorf("%v", err)
		}
	})
	t.Run("a prefixed plugin", func(t *testing.T) {
		env := accountSetup(t, accountsOn)
		a := env.auth()
		a.Settings = withSettings(a.Settings, func(s *PluginSettings) { s.IdentityPrefixes = IdentityPrefixes{"tokens": "bots"} })
		if id, err := a.Authenticate(withToken(httptest.NewRequest("GET", "/app/x", nil))); id != nil || err == nil {
			t.Errorf("%+v %v", id, err)
		}
	})
	t.Run("without a catalog", func(t *testing.T) {
		env := accountSetup(t, accountsOn)
		if id, err := (PluginAuth{Registry: env.reg}).Authenticate(withToken(httptest.NewRequest("GET", "/app/x", nil))); id != nil || err == nil {
			t.Errorf("%+v %v", id, err)
		}
	})
	t.Run("a service account never signs in", func(t *testing.T) {
		if _, err := sessionIdentity(t.Context(), providerIdentity{Subject: "serviceaccount:default/deploy-bot"}, identityLane{}, nil, "basic"); err == nil {
			t.Error("a service account got a session")
		}
	})
}

// The plugin that hands over service accounts gets an account's identity,
// to ask other plugins about it; no other plugin may.
func TestServiceIdentityEndpoint(t *testing.T) {
	env := accountSetup(t, accountsOn)
	h := New(Options{Registry: env.reg, Signer: env.signer, Auth: env.auth()})
	ask := func(token, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", serviceIdentitiesPath, strings.NewReader(body))
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		checkSpec("POST", serviceIdentitiesPath, rec)
		return rec
	}
	rec := ask("tok-tokens", `{"sub":"serviceaccount:default/deploy-bot"}`)
	var out struct {
		Identity string  `json:"identity"`
		Account  account `json:"account"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if out.Account.Owner != "group:default/dev" || out.Account.Name != "Deploy bot" || len(out.Account.Groups) != 2 {
		t.Errorf("account %+v", out.Account)
	}
	id, err := env.signer.VerifyFor(out.Identity, "tokens", time.Now())
	if err != nil || id.Subject != "serviceaccount:default/deploy-bot" || !slices.Equal(id.Groups, out.Account.Groups) {
		t.Errorf("identity %+v %v", id, err)
	}
	if _, err := env.signer.VerifyFor(out.Identity, "app", time.Now()); err == nil {
		t.Error("identity valid for another plugin")
	}
	for _, c := range []struct {
		token, body string
		code        int
	}{
		{"", `{"sub":"serviceaccount:default/deploy-bot"}`, 401},
		{"tok-basic", `{"sub":"serviceaccount:default/deploy-bot"}`, 403},
		{"tok-tokens", `{"sub":"user:default/alice"}`, 400},
		{"tok-tokens", `{"sub":"serviceaccount:team-a/deploy-bot"}`, 400},
		{"tok-tokens", `{"sub":"serviceaccount:default/deploy-bot","x":1}`, 400},
		{"tok-tokens", `{"sub":"serviceaccount:default/nobody"}`, 404},
	} {
		if rec := ask(c.token, c.body); rec.Code != c.code {
			t.Errorf("%s %s: %d %s", c.token, c.body, rec.Code, rec.Body)
		}
	}
}

// A plugin kigumi.yml binds a service account to gets that account's
// identity, signed for itself, and no other account's; an unbound plugin
// gets none.
func TestServiceIdentityBound(t *testing.T) {
	env := accountSetup(t, accountsOn)
	env.entities["serviceaccount/default/other-bot"] = deployBot
	auth := env.auth()
	auth.Settings = withSettings(auth.Settings, func(s *PluginSettings) {
		s.BoundAccounts = map[string]string{"app": "serviceaccount:default/deploy-bot"}
	})
	h := New(Options{Registry: env.reg, Signer: env.signer, Auth: auth})
	ask := func(token, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", serviceIdentitiesPath, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		checkSpec("POST", serviceIdentitiesPath, rec)
		return rec
	}
	rec := ask("tok-app", `{"sub":"serviceaccount:default/deploy-bot"}`)
	var out struct {
		Identity string `json:"identity"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if id, err := env.signer.VerifyFor(out.Identity, "app", time.Now()); err != nil || id.Subject != "serviceaccount:default/deploy-bot" {
		t.Errorf("identity %+v %v", id, err)
	}
	for _, c := range []struct {
		token, body string
		code        int
	}{
		{"tok-app", `{}`, 200},    // its own, unnamed
		{"tok-tokens", `{}`, 400}, // the auth plugin names one
		{"tok-app", `{"sub":"serviceaccount:default/other-bot"}`, 403},    // not its account
		{"tok-app", `{"sub":"serviceaccount:default/nobody"}`, 403},       // nor one that is not there
		{"tok-basic", `{"sub":"serviceaccount:default/deploy-bot"}`, 403}, // not bound
		{"tok-tokens", `{"sub":"serviceaccount:default/other-bot"}`, 200}, // the auth plugin still may ask for any
	} {
		if rec := ask(c.token, c.body); rec.Code != c.code {
			t.Errorf("%s %s: %d %s", c.token, c.body, rec.Code, rec.Body)
		}
	}
}

// A plugin kigumi.yml lets assume accounts gets one whose entity names it
// in spec.assumableBy, saying what for: both keys, the operator's and the
// owner's.
func TestServiceIdentityAssume(t *testing.T) {
	env := accountSetup(t, accountsOn)
	env.entities["serviceaccount/default/ci-builder"] = `{"kind":"ServiceAccount","metadata":{"name":"ci-builder"},"spec":{"assumableBy":["app","other"]},
  "relations":[{"type":"ownedBy","targetRef":"group:default/dev"}]}`
	env.entities["serviceaccount/default/private-bot"] = deployBot // names no plugin
	auth := env.auth()
	auth.Settings = withSettings(auth.Settings, func(s *PluginSettings) { s.AssumeAccounts = map[string]bool{"app": true} })
	h := New(Options{Registry: env.reg, Signer: env.signer, Auth: auth})
	ask := func(token, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", serviceIdentitiesPath, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		checkSpec("POST", serviceIdentitiesPath, rec)
		return rec
	}
	rec := ask("tok-app", `{"sub":"serviceaccount:default/ci-builder","for":"workflow:default/build"}`)
	var out struct {
		Identity string `json:"identity"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if id, err := env.signer.VerifyFor(out.Identity, "app", time.Now()); err != nil || id.Subject != "serviceaccount:default/ci-builder" {
		t.Errorf("identity %+v %v", id, err)
	}
	for _, c := range []struct {
		token, body string
		code        int
	}{
		{"tok-app", `{"sub":"serviceaccount:default/ci-builder"}`, 400},                                 // what for?
		{"tok-app", `{"sub":"serviceaccount:default/ci-builder","for":"not a ref"}`, 400},               // for is a ref
		{"tok-app", `{"sub":"serviceaccount:default/private-bot","for":"workflow:default/build"}`, 403}, // its owner did not say yes
		{"tok-app", `{"sub":"serviceaccount:default/nobody","for":"workflow:default/build"}`, 404},
		{"tok-app", `{}`, 400}, // no account of its own to fall back to
		{"tok-basic", `{"sub":"serviceaccount:default/ci-builder","for":"workflow:default/build"}`, 403}, // kigumi.yml did not say yes
	} {
		if rec := ask(c.token, c.body); rec.Code != c.code {
			t.Errorf("%s %s: %d %s", c.token, c.body, rec.Code, rec.Body)
		}
	}
	// Taken out of assumableBy, it is refused once core reads the entity again.
	env.set(func(e *accountEnv) {
		e.entities["serviceaccount/default/ci-builder"] = strings.Replace(e.entities["serviceaccount/default/ci-builder"], `"app",`, "", 1)
	})
	auth.Accounts = NewCatalogResolver(env.reg)
	h = New(Options{Registry: env.reg, Signer: env.signer, Auth: auth})
	if rec := ask("tok-app", `{"sub":"serviceaccount:default/ci-builder","for":"workflow:default/build"}`); rec.Code != 403 {
		t.Errorf("after taken out: %d %s", rec.Code, rec.Body)
	}
}

// /_kigumi/me says a service account is one, links its entity and offers
// no sessions page.
func TestMeServiceAccount(t *testing.T) {
	env := accountSetup(t, accountsOn)
	h := New(Options{Registry: env.reg, Signer: env.signer, Auth: env.auth()})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, withToken(httptest.NewRequest("GET", "/_kigumi/me", nil)))
	checkSpec("GET", "/_kigumi/me", rec)
	var me struct {
		User struct {
			Sub            string `json:"sub"`
			ServiceAccount bool   `json:"serviceAccount"`
		} `json:"user"`
		Profile  *string `json:"profile"`
		Sessions *string `json:"sessions"`
		Settings *string `json:"settings"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &me) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if !me.User.ServiceAccount || me.Profile == nil || *me.Profile != "/catalog/serviceaccount/default/deploy-bot" || me.Sessions != nil || me.Settings != nil {
		t.Errorf("me %s", rec.Body)
	}
}

// A plugin kigumi.yml binds an account to makes its calls for no user as
// the account: core attaches its identity, and refuses the call while the
// account cannot be told.
func TestBoundAccountCalls(t *testing.T) {
	env := accountSetup(t, accountsOn)
	app, _ := env.reg.Get("app")
	app.Requires = []string{"catalog.v1"}
	auth := env.auth()
	auth.Settings = withSettings(auth.Settings, func(s *PluginSettings) {
		s.BoundAccounts = map[string]string{"app": "serviceaccount:default/deploy-bot"}
	})
	h := New(Options{Registry: env.reg, Signer: env.signer, Auth: auth})
	call := func() *httptest.ResponseRecorder {
		return do(h, "GET", "/_kigumi/cap/catalog.v1/entities/group/default/dev", bearer("app"))
	}
	if rec := call(); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	env.mu.Lock()
	seen := env.seen
	env.mu.Unlock()
	id, err := env.signer.Verify(seen, time.Now())
	if err != nil || id.Subject != "serviceaccount:default/deploy-bot" || !slices.Equal(id.Groups, []string{"group:default/deployers", "group:default/dev"}) {
		t.Errorf("%+v %v", id, err)
	}
	auth.Settings = withSettings(auth.Settings, func(s *PluginSettings) { s.BoundAccounts = map[string]string{"app": "serviceaccount:default/nobody"} })
	h = New(Options{Registry: env.reg, Signer: env.signer, Auth: auth})
	if rec := call(); rec.Code != 403 || errCode(t, rec) != "account_not_found" {
		t.Errorf("gone: %d %s", rec.Code, rec.Body)
	}
}

// withSettings is live with change made to a copy of it.
func withSettings(live func() *PluginSettings, change func(*PluginSettings)) func() *PluginSettings {
	s := *settingsOf(live)
	change(&s)
	return FixedSettings(s)
}
