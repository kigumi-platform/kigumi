package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// authProv describes one auth.v1 provider for multiSetup.
type authProv struct {
	name    string
	auth    *manifest.Auth
	ui      *manifest.UI
	answer  string           // authenticate response body; "" answers 500
	page    http.HandlerFunc // when set, serves the provider's other paths
	missing bool             // in the graph but not registered
}

// multiEnv is a registry with an "app" echo plugin at /app, the given auth
// providers at /<name> (in order), and optionally a ui.v1 "shell" at /ui.
type multiEnv struct {
	reg    *registry.Registry
	signer *identity.Signer

	mu     sync.Mutex
	calls  []string                  // providers asked, in order
	bodies map[string]map[string]any // last authenticate body per provider
}

func (m *multiEnv) asked() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

func (m *multiEnv) handler() http.Handler {
	return New(Options{Registry: m.reg, Signer: m.signer, Auth: PluginAuth{Registry: m.reg}})
}

func multiSetup(t *testing.T, withShell bool, provs ...authProv) *multiEnv {
	t.Helper()
	env := &multiEnv{bodies: map[string]map[string]any{}}
	nodes := []graph.Node{{Name: "app", Mount: "/app"}}
	if withShell {
		nodes = append(nodes, graph.Node{Name: "shell", Mount: "/ui", Provides: []string{"ui.v1"}})
	}
	for _, p := range provs {
		nodes = append(nodes, graph.Node{Name: p.name, Mount: "/" + p.name, Provides: []string{"auth.v1"}})
	}
	g, err := graph.Resolve(nodes)
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	echo := echoServer(t)
	add := func(name, mount, url string, m *manifest.Manifest) {
		c, err := plugin.NewURLClient(name, url, "tok-"+name)
		if err != nil {
			t.Fatal(err)
		}
		reg.Add(&registry.Entry{Name: name, Mount: mount, Manifest: m, Client: c, Token: "tok-" + name})
		reg.SetHealth(name, true, nil)
	}
	add("app", "/app", echo.URL, &manifest.Manifest{})
	if withShell {
		add("shell", "/ui", echo.URL, &manifest.Manifest{UI: &manifest.UI{Entry: "/"}})
	}
	for _, p := range provs {
		if p.missing {
			continue
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != authPath && p.page != nil {
				p.page(w, r)
				return
			}
			if r.URL.Path != authPath {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(echoed{r.Method, r.URL.Path, r.URL.RawQuery, r.Header})
				return
			}
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			env.mu.Lock()
			env.calls = append(env.calls, p.name)
			env.bodies[p.name] = body
			env.mu.Unlock()
			if p.answer == "" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			io.WriteString(w, p.answer)
		}))
		t.Cleanup(srv.Close)
		add(p.name, "/"+p.name, srv.URL, &manifest.Manifest{Auth: p.auth, UI: p.ui})
	}
	env.reg = reg
	if env.signer, err = identity.GenerateSigner(); err != nil {
		t.Fatal(err)
	}
	return env
}

const (
	nullID  = `{"identity":null}`
	guestID = `{"guest":true}`
)

func userID(sub string) string { return `{"identity":{"sub":"` + sub + `"}}` }

func authReq(hdr map[string]string) *http.Request {
	r := httptest.NewRequest("GET", "/app/x", nil)
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	return r
}

func TestAuthRouting(t *testing.T) {
	cookieA := &manifest.Auth{Label: "A", Cookies: []string{"sa"}}
	cookieB := &manifest.Auth{Label: "B", Cookies: []string{"sb", "sb2"}}
	bearerOnly := &manifest.Auth{Label: "Tokens"}
	anon := &manifest.Auth{Label: "Guest", Anonymous: true}

	tests := []struct {
		name      string
		provs     []authProv
		hdr       map[string]string
		wantSub   string // "" means no identity
		wantGuest bool
		wantIdP   string
		wantAsked []string
		wantErr   bool
	}{
		{name: "cookie selects its provider",
			provs:   []authProv{{name: "pa", auth: cookieA, answer: userID("alice")}, {name: "pb", auth: cookieB, answer: userID("bob")}},
			hdr:     map[string]string{"Cookie": "other=1; sb2=x"},
			wantSub: "user:default/bob", wantIdP: "pb", wantAsked: []string{"pb"}},
		{name: "two cookies: config order, first non-null wins",
			provs:   []authProv{{name: "pa", auth: cookieA, answer: userID("alice")}, {name: "pb", auth: cookieB, answer: userID("bob")}},
			hdr:     map[string]string{"Cookie": "sb=1; sa=2"},
			wantSub: "user:default/alice", wantIdP: "pa", wantAsked: []string{"pa"}},
		{name: "two cookies: null falls through to the next",
			provs:   []authProv{{name: "pa", auth: cookieA, answer: nullID}, {name: "pb", auth: cookieB, answer: userID("bob")}},
			hdr:     map[string]string{"Cookie": "sb=1; sa=2"},
			wantSub: "user:default/bob", wantIdP: "pb", wantAsked: []string{"pa", "pb"}},
		{name: "no cookie, no authorization, no anonymous: nobody asked",
			provs:     []authProv{{name: "pa", auth: cookieA, answer: userID("alice")}, {name: "pb", auth: cookieB, answer: userID("bob")}},
			hdr:       map[string]string{"Cookie": "unrelated=1"},
			wantAsked: nil},
		{name: "authorization asks every provider in order",
			provs:   []authProv{{name: "pa", auth: cookieA, answer: nullID}, {name: "tok", auth: bearerOnly, answer: userID("robot")}, {name: "pb", auth: cookieB, answer: userID("bob")}},
			hdr:     map[string]string{"Authorization": "Bearer t"},
			wantSub: "user:default/robot", wantIdP: "tok", wantAsked: []string{"pa", "tok"}},
		{name: "authorization skips providers already asked",
			provs:   []authProv{{name: "pa", auth: cookieA, answer: nullID}, {name: "pb", auth: cookieB, answer: nullID}, {name: "tok", auth: bearerOnly, answer: userID("robot")}},
			hdr:     map[string]string{"Authorization": "Bearer t", "Cookie": "sb=1"},
			wantSub: "user:default/robot", wantIdP: "tok", wantAsked: []string{"pb", "pa", "tok"}},
		{name: "credentials nobody accepts are not let in as a guest",
			provs:     []authProv{{name: "tok", auth: bearerOnly, answer: nullID}, {name: "g", auth: anon, answer: guestID}},
			hdr:       map[string]string{"Authorization": "Bearer expired"},
			wantAsked: []string{"tok", "g"}},
		{name: "credentials accepted after a guest answer",
			provs:   []authProv{{name: "g", auth: anon, answer: guestID}, {name: "tok", auth: bearerOnly, answer: userID("robot")}},
			hdr:     map[string]string{"Authorization": "Bearer t"},
			wantSub: "user:default/robot", wantIdP: "tok", wantAsked: []string{"g", "tok"}},
		{name: "no credentials: anonymous lets a guest in",
			provs:   []authProv{{name: "tok", auth: bearerOnly, answer: nullID}, {name: "g", auth: anon, answer: guestID}},
			wantSub: "user:default/guest", wantGuest: true, wantIdP: "g", wantAsked: []string{"g"}},
		{name: "cookie answer wins over authorization",
			provs:   []authProv{{name: "tok", auth: bearerOnly, answer: userID("robot")}, {name: "pb", auth: cookieB, answer: userID("bob")}},
			hdr:     map[string]string{"Authorization": "Bearer t", "Cookie": "sb=1"},
			wantSub: "user:default/bob", wantIdP: "pb", wantAsked: []string{"pb"}},
		{name: "anonymous provider asked last",
			provs:   []authProv{{name: "guest", auth: anon, answer: guestID}, {name: "pa", auth: cookieA, answer: nullID}},
			hdr:     map[string]string{"Cookie": "sa=1"},
			wantSub: "user:default/guest", wantGuest: true, wantIdP: "guest", wantAsked: []string{"pa", "guest"}},
		{name: "anonymous providers in order",
			provs:   []authProv{{name: "pa", auth: cookieA, answer: userID("alice")}, {name: "g1", auth: anon, answer: nullID}, {name: "g2", auth: anon, answer: guestID}},
			wantSub: "user:default/guest", wantGuest: true, wantIdP: "g2", wantAsked: []string{"g1", "g2"}},
		{name: "anonymous not asked again after authorization",
			provs:     []authProv{{name: "g", auth: anon, answer: nullID}},
			hdr:       map[string]string{"Authorization": "Bearer t"},
			wantAsked: []string{"g"}},
		{name: "all null is unauthenticated",
			provs:     []authProv{{name: "pa", auth: cookieA, answer: nullID}, {name: "g", auth: anon, answer: nullID}},
			hdr:       map[string]string{"Cookie": "sa=1"},
			wantAsked: []string{"pa", "g"}},
		{name: "failure of an asked provider does not stop another's user",
			provs:   []authProv{{name: "pa", auth: cookieA, answer: ""}, {name: "pb", auth: cookieB, answer: userID("bob")}},
			hdr:     map[string]string{"Cookie": "sa=1; sb=1"},
			wantSub: "user:default/bob", wantIdP: "pb", wantAsked: []string{"pa", "pb"}},
		{name: "failure of an asked provider fails closed when no other knows the caller",
			provs:     []authProv{{name: "pa", auth: cookieA, answer: ""}, {name: "pb", auth: cookieB, answer: nullID}},
			hdr:       map[string]string{"Cookie": "sa=1; sb=1"},
			wantAsked: []string{"pa", "pb"}, wantErr: true},
		{name: "failure of an asked provider lets no guest in",
			provs:     []authProv{{name: "pa", auth: cookieA, answer: ""}, {name: "g", auth: anon, answer: guestID}},
			hdr:       map[string]string{"Cookie": "sa=1"},
			wantAsked: []string{"pa", "g"}, wantErr: true},
		{name: "failure of a provider not asked is ignored",
			provs:   []authProv{{name: "pa", auth: cookieA, answer: ""}, {name: "pb", auth: cookieB, answer: userID("bob")}},
			hdr:     map[string]string{"Cookie": "sb=1"},
			wantSub: "user:default/bob", wantIdP: "pb", wantAsked: []string{"pb"}},
		{name: "provider not running does not stop another's user",
			provs:   []authProv{{name: "pa", auth: cookieA, missing: true}, {name: "pb", auth: cookieB, answer: userID("bob")}},
			hdr:     map[string]string{"Cookie": "sb=1"},
			wantSub: "user:default/bob", wantIdP: "pb", wantAsked: []string{"pb"}},
		{name: "cookie nobody knows fails closed while a provider is not running",
			provs:   []authProv{{name: "pa", auth: cookieA, missing: true}, {name: "pb", auth: cookieB, answer: userID("bob")}},
			hdr:     map[string]string{"Cookie": "sa=1"},
			wantErr: true},
		{name: "guest and identity is malformed",
			provs:     []authProv{{name: "g", auth: anon, answer: `{"guest":true,"identity":{"sub":"alice"}}`}},
			wantAsked: []string{"g"}, wantErr: true},
		{name: "guest not a boolean is malformed",
			provs:     []authProv{{name: "g", auth: anon, answer: `{"guest":"yes","identity":null}`}},
			wantAsked: []string{"g"}, wantErr: true},
		{name: "guest with null identity is the guest",
			provs:   []authProv{{name: "g", auth: anon, answer: `{"guest":true,"identity":null}`}},
			wantSub: "user:default/guest", wantGuest: true, wantIdP: "g", wantAsked: []string{"g"}},
		{name: "guest false needs an identity key",
			provs:     []authProv{{name: "g", auth: anon, answer: `{"guest":false}`}},
			wantAsked: []string{"g"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := multiSetup(t, false, tt.provs...)
			id, err := PluginAuth{Registry: env.reg}.Authenticate(authReq(tt.hdr))
			if tt.wantErr {
				if !errors.Is(err, ErrAuthUnavailable) || id != nil {
					t.Fatalf("got %+v %v, want auth unavailable", id, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			switch {
			case tt.wantSub == "" && id != nil:
				t.Errorf("identity %+v, want none", id)
			case tt.wantSub != "" && (id == nil || id.Subject != tt.wantSub || id.Guest != tt.wantGuest || id.IdP != tt.wantIdP):
				t.Errorf("identity %+v, want %s guest=%v idp=%s", id, tt.wantSub, tt.wantGuest, tt.wantIdP)
			}
			if tt.wantGuest && (len(id.Groups) != 1 || id.Groups[0] != "group:default/guest") {
				t.Errorf("guest groups %v", id.Groups)
			}
			if got := env.asked(); tt.wantAsked != nil && !slices.Equal(got, tt.wantAsked) || tt.wantAsked == nil && len(got) > 0 {
				t.Errorf("asked %v, want %v", got, tt.wantAsked)
			}
		})
	}
}

func TestAuthRoutingServer(t *testing.T) {
	t.Run("malformed both fields is 503", func(t *testing.T) {
		env := multiSetup(t, false, authProv{name: "g", auth: &manifest.Auth{Label: "G", Anonymous: true}, answer: `{"guest":true,"identity":{"sub":"a"}}`})
		for _, target := range []string{"/app/x", "/api/app/x", "/_kigumi/me"} {
			rec := do(env.handler(), "GET", target, nil)
			if rec.Code != 503 || errCode(t, rec) != "auth_unavailable" {
				t.Errorf("%s: %d %s", target, rec.Code, rec.Body)
			}
		}
	})
	t.Run("guest identity is signed with the guest claim", func(t *testing.T) {
		env := multiSetup(t, false, authProv{name: "g", auth: &manifest.Auth{Label: "G", Anonymous: true}, answer: guestID})
		id := forwardedIdentity(t, env.signer, decodeEcho(t, do(env.handler(), "GET", "/app/x", nil)).Headers)
		if id == nil || !id.Guest || id.Subject != "user:default/guest" || id.IdP != "g" {
			t.Errorf("forwarded %+v", id)
		}
	})
	t.Run("scoped identity", func(t *testing.T) {
		env := multiSetup(t, false, authProv{name: "tok", auth: &manifest.Auth{Label: "T"}, answer: `{"identity":{"sub":"alice","scopes":["app:read"],"permissions":["catalog.entity.read"]}}`})
		bearer := map[string]string{"Authorization": "Bearer t"}
		for _, m := range []string{"GET", "HEAD"} {
			rec := do(env.handler(), m, "/api/app/x", bearer)
			if rec.Code != 200 {
				t.Fatalf("%s: %d %s", m, rec.Code, rec.Body)
			}
		}
		id := forwardedIdentity(t, env.signer, decodeEcho(t, do(env.handler(), "GET", "/app/x", bearer)).Headers)
		if id == nil || id.Subject != "user:default/alice" || !slices.Equal(id.Scopes, []string{"app:read"}) || !slices.Equal(id.Permissions, []string{"catalog.entity.read"}) {
			t.Errorf("forwarded %+v", id)
		}
		if rec := do(env.handler(), "GET", "/_kigumi/me", bearer); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"scopes":["app:read"]`) || !strings.Contains(rec.Body.String(), `"permissions":["catalog.entity.read"]`) {
			t.Errorf("me: %d %s", rec.Code, rec.Body)
		}
		for _, m := range []string{"POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
			for _, target := range []string{"/api/app/x", "/app/x"} {
				rec := do(env.handler(), m, target, bearer)
				if rec.Code != 403 || errCode(t, rec) != "insufficient_scope" || !strings.Contains(rec.Body.String(), "app:write") {
					t.Errorf("%s %s: %d %s", m, target, rec.Code, rec.Body)
				}
			}
		}
	})
	t.Run("scopes", func(t *testing.T) {
		for _, tc := range []struct {
			scopes string
			method string
			want   int
		}{
			{`["app:write"]`, "POST", 200},
			{`["app:write"]`, "GET", 200},
			{`["*:read"]`, "GET", 200},
			{`["*:read"]`, "POST", 403},
			{`["*:write"]`, "DELETE", 200},
			{`["other:write"]`, "GET", 403},
			{`["other:write","app:read"]`, "GET", 200},
		} {
			env := multiSetup(t, false, authProv{name: "tok", auth: &manifest.Auth{Label: "T"}, answer: `{"identity":{"sub":"alice","scopes":` + tc.scopes + `}}`})
			if rec := do(env.handler(), tc.method, "/api/app/x", map[string]string{"Authorization": "Bearer t"}); rec.Code != tc.want {
				t.Errorf("%s %s: %d %s", tc.scopes, tc.method, rec.Code, rec.Body)
			}
		}
	})
	t.Run("bad scopes fail the answer", func(t *testing.T) {
		many := `"` + strings.Repeat(`app:read","`, maxScopes) + `app:read"`
		for _, bad := range []string{
			`"scopes":["app"]`,
			`"scopes":["App:read"]`,
			`"scopes":["app:admin"]`,
			`"scopes":["app:read",""]`,
			`"scopes":[` + many + `]`,
			`"permissions":["not a permission"]`,
			`"permissions":[` + strings.ReplaceAll(many, "app:read", "a.b") + `]`,
		} {
			env := multiSetup(t, false, authProv{name: "tok", auth: &manifest.Auth{Label: "T"}, answer: `{"identity":{"sub":"alice",` + bad + `}}`})
			if rec := do(env.handler(), "GET", "/api/app/x", map[string]string{"Authorization": "Bearer t"}); rec.Code != 503 || errCode(t, rec) != "auth_unavailable" {
				t.Errorf("%s: %d %s", bad, rec.Code, rec.Body)
			}
		}
	})
	t.Run("provider only sees its own cookies", func(t *testing.T) {
		env := multiSetup(t, false,
			authProv{name: "pa", auth: &manifest.Auth{Label: "A", Cookies: []string{"sa"}}, answer: nullID},
			authProv{name: "pb", auth: &manifest.Auth{Label: "B", Cookies: []string{"sb"}}, answer: nullID})
		r := authReq(map[string]string{"Authorization": "Bearer t"})
		r.Header.Add("Cookie", "sa=1; app=2; sb=3")
		r.Header.Add("Cookie", "sb=4")
		if _, err := (PluginAuth{Registry: env.reg}).Authenticate(r); err != nil {
			t.Fatal(err)
		}
		env.mu.Lock()
		defer env.mu.Unlock()
		for name, want := range map[string]string{
			"pa": `{"Authorization":["Bearer t"],"Cookie":["sa=1"]}`,
			"pb": `{"Authorization":["Bearer t"],"Cookie":["sb=3","sb=4"]}`,
		} {
			got, _ := json.Marshal(env.bodies[name]["headers"])
			if string(got) != want {
				t.Errorf("%s headers %s, want %s", name, got, want)
			}
		}
	})
}

func TestAuthCookieIsolation(t *testing.T) {
	env := multiSetup(t, true,
		authProv{name: "pa", auth: &manifest.Auth{Label: "A", Cookies: []string{"sa", "shared"}}, answer: userID("alice")},
		authProv{name: "pb", auth: &manifest.Auth{Label: "B", Cookies: []string{"sb", "shared"}}, answer: nullID})
	h := env.handler()
	cookies := "sa=1; sb=2; shared=3; theme=dark"
	for target, want := range map[string]string{
		"/app/x":     "theme=dark",
		"/api/app/x": "theme=dark",
		"/pa/x":      "sa=1; shared=3; theme=dark",
		"/api/pb/x":  "sb=2; shared=3; theme=dark",
		"/ui/":       "theme=dark",
	} {
		e := decodeEcho(t, do(h, "GET", target, map[string]string{"Cookie": cookies}))
		if got := strings.Join(e.Headers["Cookie"], " | "); got != want {
			t.Errorf("%s: Cookie %q, want %q", target, got, want)
		}
	}
	t.Run("untouched without auth cookies", func(t *testing.T) {
		e := decodeEcho(t, do(h, "GET", "/app/x", map[string]string{"Cookie": "a=1;b=2", "Authorization": "Bearer t"}))
		if got := e.Headers["Cookie"]; len(got) != 1 || got[0] != "a=1;b=2" {
			t.Errorf("Cookie %q", got)
		}
	})
	t.Run("no cookie left drops the header", func(t *testing.T) {
		e := decodeEcho(t, do(h, "GET", "/app/x", map[string]string{"Cookie": "sa=1"}))
		if got, ok := e.Headers["Cookie"]; ok {
			t.Errorf("Cookie %q", got)
		}
	})
}

// Signing in with one provider expires the others' cookies, and signing out
// expires every provider's, so a browser holds one sign-in at a time.
func TestOneSessionPerBrowser(t *testing.T) {
	page := func(cookie string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			switch path.Base(r.URL.Path) {
			case "login":
				http.SetCookie(w, &http.Cookie{Name: cookie, Value: "new", Path: "/"})
			case "logout":
				http.SetCookie(w, &http.Cookie{Name: cookie, Path: "/", MaxAge: -1})
			}
		}
	}
	logout := &manifest.UI{Entry: "/login", Logout: "/logout"}
	env := multiSetup(t, true,
		authProv{name: "basic", auth: &manifest.Auth{Label: "B", Cookies: []string{"s"}}, ui: logout, answer: nullID, page: page("s")},
		authProv{name: "guest", auth: &manifest.Auth{Label: "G", Cookies: []string{"g"}, Anonymous: true}, ui: logout, answer: nullID, page: page("g")})
	h := env.handler()
	expired := func(rec *httptest.ResponseRecorder) []string {
		var out []string
		for _, c := range rec.Result().Cookies() {
			if c.MaxAge < 0 {
				out = append(out, c.Name+" "+c.Path)
			}
		}
		slices.Sort(out)
		return out
	}
	for _, c := range []struct {
		name, method, path string
		want               []string
	}{
		{"sign-in expires the other provider", "POST", "/basic/login", []string{"g /", "g /guest"}},
		{"guest sign-in expires the password session", "GET", "/guest/login", []string{"s /", "s /basic"}},
		{"page without a new session", "GET", "/basic/other", nil},
		{"logout expires every provider", "POST", "/basic/logout", []string{"g /", "g /guest", "s /"}},
		{"logout only on POST", "GET", "/basic/logout", []string{"s /"}},
		{"non-auth plugin", "POST", "/app/logout", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := do(h, c.method, c.path, map[string]string{"Cookie": "s=1; g=2"})
			if got := expired(rec); !slices.Equal(got, c.want) {
				t.Errorf("expired %q, want %q", got, c.want)
			}
		})
	}
	t.Run("secure behind https", func(t *testing.T) {
		rec := do(h, "POST", "/basic/login", map[string]string{"X-Forwarded-Proto": "https"})
		n := 0
		for _, c := range rec.Result().Cookies() {
			if c.Name == "g" {
				n++
				if !c.Secure {
					t.Errorf("expiry for %s %s not Secure", c.Name, c.Path)
				}
			}
		}
		if n != 2 {
			t.Errorf("%d expiries for g, want 2", n)
		}
	})
}

func TestFilterCookies(t *testing.T) {
	got := filterCookies([]string{" a=1 ;b=2;; c ", "b=3", ""}, func(n string) bool { return n != "b" })
	if want := []string{"a=1; c"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestMeLogins(t *testing.T) {
	ui := func(entry, logout string) *manifest.UI { return &manifest.UI{Entry: entry, Logout: logout} }
	oidc := authProv{name: "oidc", auth: &manifest.Auth{Label: "Sign in with Acme SSO", Cookies: []string{"so"}}, ui: ui("/login", "/logout"), answer: userID("alice")}
	basic := authProv{name: "basic", auth: &manifest.Auth{Label: "Password", Cookies: []string{"sb"}}, ui: ui("/signin", "/signout"), answer: userID("bob")}
	tokens := authProv{name: "tokens", auth: &manifest.Auth{Label: "Tokens"}, answer: userID("robot")}
	guest := authProv{name: "guest", auth: &manifest.Auth{Label: "Continue as guest", Anonymous: true}, ui: ui("/", ""), answer: guestID}

	str := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		return *p
	}
	tests := []struct {
		name       string
		shell      bool
		provs      []authProv
		hdr        map[string]string
		wantLogins string // name=href|... in order
		wantLogin  string
		wantLogout string
		wantUser   string
		wantGuest  bool
	}{
		{name: "one provider", provs: []authProv{oidc},
			wantLogins: "oidc=/oidc/login", wantLogin: "/oidc/login", wantLogout: "<nil>", wantUser: "<nil>"},
		{name: "one provider with shell", shell: true, provs: []authProv{oidc},
			wantLogins: "oidc=/oidc/login", wantLogin: "/oidc/login", wantLogout: "<nil>", wantUser: "<nil>"},
		{name: "two providers with shell", shell: true, provs: []authProv{oidc, basic},
			wantLogins: "oidc=/oidc/login|basic=/basic/signin", wantLogin: "/ui/login", wantLogout: "<nil>", wantUser: "<nil>"},
		{name: "two providers without shell", provs: []authProv{basic, oidc},
			wantLogins: "basic=/basic/signin|oidc=/oidc/login", wantLogin: "/basic/signin", wantLogout: "<nil>", wantUser: "<nil>"},
		{name: "provider without ui is not a login", shell: true, provs: []authProv{tokens, oidc},
			wantLogins: "oidc=/oidc/login", wantLogin: "/oidc/login", wantLogout: "<nil>", wantUser: "<nil>"},
		{name: "no login at all", provs: []authProv{tokens},
			wantLogins: "", wantLogin: "<nil>", wantLogout: "<nil>", wantUser: "<nil>"},
		{name: "logout of the authenticating provider", shell: true, provs: []authProv{oidc, basic},
			hdr:        map[string]string{"Cookie": "sb=1"},
			wantLogins: "oidc=/oidc/login|basic=/basic/signin", wantLogin: "/ui/login", wantLogout: "/basic/signout", wantUser: "user:default/bob"},
		{name: "authenticating provider without logout", provs: []authProv{tokens, oidc},
			hdr:        map[string]string{"Authorization": "Bearer x"},
			wantLogins: "oidc=/oidc/login", wantLogin: "/oidc/login", wantLogout: "<nil>", wantUser: "user:default/robot"},
		{name: "logout of the provider that answered the bearer token", provs: []authProv{oidc, tokens},
			hdr:        map[string]string{"Authorization": "Bearer x"},
			wantLogins: "oidc=/oidc/login", wantLogin: "/oidc/login", wantLogout: "/oidc/logout", wantUser: "user:default/alice"},
		{name: "guest", shell: true, provs: []authProv{oidc, guest},
			wantLogins: "oidc=/oidc/login|guest=/guest/", wantLogin: "/ui/login", wantLogout: "<nil>", wantUser: "user:default/guest", wantGuest: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := multiSetup(t, tt.shell, tt.provs...)
			rec := do(env.handler(), "GET", "/_kigumi/me", tt.hdr)
			if rec.Code != 200 {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			if tt.wantLogins == "" && !strings.Contains(rec.Body.String(), `"logins":[]`) {
				t.Errorf("logins not an empty array: %s", rec.Body)
			}
			got := decodeMe(t, rec)
			var logins []string
			for _, l := range got.Logins {
				logins = append(logins, l.Name+"="+l.Href)
				if l.Label == "" || l.Label == l.Name {
					t.Errorf("login %+v has no label", l)
				}
			}
			if s := strings.Join(logins, "|"); s != tt.wantLogins {
				t.Errorf("logins %s, want %s", s, tt.wantLogins)
			}
			if s := str(got.Login); s != tt.wantLogin {
				t.Errorf("login %s, want %s", s, tt.wantLogin)
			}
			if s := str(got.Logout); s != tt.wantLogout {
				t.Errorf("logout %s, want %s", s, tt.wantLogout)
			}
			user := "<nil>"
			if got.User != nil {
				user = got.User.Sub
				if got.User.Guest != tt.wantGuest {
					t.Errorf("guest = %v", got.User.Guest)
				}
			}
			if user != tt.wantUser {
				t.Errorf("user %s, want %s", user, tt.wantUser)
			}
		})
	}
	t.Run("labels and order", func(t *testing.T) {
		env := multiSetup(t, true, oidc, basic)
		got := decodeMe(t, do(env.handler(), "GET", "/_kigumi/me", nil))
		if len(got.Logins) != 2 || got.Logins[0] != (meLogin{Name: "oidc", Label: "Sign in with Acme SSO", Href: "/oidc/login"}) || got.Logins[1] != (meLogin{Name: "basic", Label: "Password", Href: "/basic/signin"}) {
			t.Errorf("logins %+v", got.Logins)
		}
	})
	t.Run("icon and anonymous", func(t *testing.T) {
		keyed := authProv{name: "guest", auth: &manifest.Auth{Label: "Guest", Icon: "user", Anonymous: true}, ui: ui("/", ""), answer: guestID}
		env := multiSetup(t, true, oidc, keyed)
		got := decodeMe(t, do(env.handler(), "GET", "/_kigumi/me", nil))
		if len(got.Logins) != 2 || got.Logins[0].Icon != "" || got.Logins[0].Anonymous || got.Logins[1].Icon != "user" || !got.Logins[1].Anonymous {
			t.Errorf("logins %+v", got.Logins)
		}
	})
}

func TestUnauthenticatedRouting(t *testing.T) {
	ui := &manifest.UI{Entry: "/login"}
	pa := authProv{name: "pa", auth: &manifest.Auth{Label: "A", Cookies: []string{"sa"}}, ui: ui, answer: nullID}
	pb := authProv{name: "pb", auth: &manifest.Auth{Label: "B", Cookies: []string{"sb"}}, ui: ui, answer: nullID}
	tokens := authProv{name: "tokens", auth: &manifest.Auth{Label: "T"}, answer: nullID}

	tests := []struct {
		name     string
		shell    bool
		provs    []authProv
		target   string
		wantCode int
		wantLoc  string
	}{
		{"two logins redirect to the chooser", true, []authProv{pa, pb}, "/app/x?q=1", 302, "/ui/login?next=%2Fapp%2Fx%3Fq%3D1"},
		{"shell pages redirect to the chooser", true, []authProv{pa, pb}, "/ui/", 302, "/ui/login?next=%2Fui%2F"},
		{"one login redirects to it", true, []authProv{pa}, "/app/x", 302, "/pa/login?next=%2Fapp%2Fx"},
		{"two logins without shell redirect to the first", false, []authProv{pb, pa}, "/app/x", 302, "/pb/login?next=%2Fapp%2Fx"},
		{"no login is 401", true, []authProv{tokens}, "/app/x", 401, ""},
		{"api is 401", true, []authProv{pa, pb}, "/api/app/x", 401, ""},
		{"capability is 401", true, []authProv{pa, pb}, "/api/_cap/picker.v1@shell/pickers", 401, ""},
		// Always reachable without an identity.
		{"chooser", true, []authProv{pa, pb}, "/ui/login", 200, ""},
		{"first provider mount", true, []authProv{pa, pb}, "/pa/login", 200, ""},
		{"second provider mount", true, []authProv{pa, pb}, "/pb/callback?code=1", 200, ""},
		{"provider api", true, []authProv{pa, pb}, "/api/pb/session", 200, ""},
		{"provider without ui", true, []authProv{pa, tokens}, "/tokens/x", 200, ""},
		{"me", true, []authProv{pa, pb}, "/_kigumi/me", 200, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := multiSetup(t, tt.shell, tt.provs...)
			rec := do(env.handler(), "GET", tt.target, nil)
			if rec.Code != tt.wantCode {
				t.Fatalf("status %d (%s), want %d", rec.Code, rec.Body, tt.wantCode)
			}
			switch {
			case tt.wantLoc != "":
				if got := rec.Header().Get("Location"); got != tt.wantLoc {
					t.Errorf("Location %q, want %q", got, tt.wantLoc)
				}
			case tt.wantCode == 401:
				if errCode(t, rec) != "unauthenticated" {
					t.Errorf("body %s", rec.Body)
				}
			case tt.target != "/_kigumi/me":
				if id := forwardedIdentity(t, env.signer, decodeEcho(t, rec).Headers); id != nil {
					t.Errorf("forwarded %+v, want none", id)
				}
			}
		})
	}

	t.Run("chooser subpaths are not exempt", func(t *testing.T) {
		env := multiSetup(t, true, pa, pb)
		if rec := do(env.handler(), "GET", "/ui/login/x", nil); rec.Code != 302 {
			t.Errorf("status %d", rec.Code)
		}
	})
	t.Run("guest is not redirected", func(t *testing.T) {
		g := authProv{name: "g", auth: &manifest.Auth{Label: "G", Anonymous: true}, ui: ui, answer: guestID}
		env := multiSetup(t, true, pa, g)
		rec := do(env.handler(), "GET", "/app/x", nil)
		id := forwardedIdentity(t, env.signer, decodeEcho(t, rec).Headers)
		if rec.Code != 200 || id == nil || !id.Guest {
			t.Errorf("%d %+v", rec.Code, id)
		}
	})
}
