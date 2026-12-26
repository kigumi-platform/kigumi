package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// authSetup builds an "idp" plugin providing auth.v1 (served by handler;
// anonymous, session cookie "session") and an "app" plugin (an echo server)
// at /app. Pass a nil handler for no provider.
func authSetup(t *testing.T, handler http.HandlerFunc) (*registry.Registry, *identity.Signer) {
	t.Helper()
	nodes := []graph.Node{{Name: "app", Mount: "/app"}}
	if handler != nil {
		nodes = append(nodes, graph.Node{Name: "idp", Provides: []string{"auth.v1"}, Mount: "/auth"})
	}
	g, err := graph.Resolve(nodes)
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	c, _ := plugin.NewURLClient("app", echoServer(t).URL, "tok-app")
	reg.Add(&registry.Entry{Name: "app", Mount: "/app", Client: c, Token: "tok-app"})
	reg.SetHealth("app", true, nil)
	if handler != nil {
		srv := httptest.NewServer(handler)
		t.Cleanup(srv.Close)
		c, _ := plugin.NewURLClient("idp", srv.URL, "tok-idp")
		m := &manifest.Manifest{Auth: &manifest.Auth{Label: "IdP", Cookies: []string{"session"}, Anonymous: true}}
		reg.Add(&registry.Entry{Name: "idp", Mount: "/auth", Manifest: m, Client: c, Token: "tok-idp"})
		reg.SetHealth("idp", true, nil)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	return reg, signer
}

func reply(body string, status int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

func TestPluginAuth(t *testing.T) {
	t.Run("no provider is anonymous", func(t *testing.T) {
		reg, _ := authSetup(t, nil)
		id, err := PluginAuth{Registry: reg}.Authenticate(httptest.NewRequest("GET", "/app/x", nil))
		if id != nil || err != nil {
			t.Fatalf("%v %v", id, err)
		}
	})

	t.Run("provider not running yet", func(t *testing.T) {
		g, err := graph.Resolve([]graph.Node{
			{Name: "app", Mount: "/app"},
			{Name: "idp", Provides: []string{"auth.v1"}, Mount: "/auth"},
		})
		if err != nil {
			t.Fatal(err)
		}
		reg := registry.New(g)
		c, _ := plugin.NewURLClient("app", echoServer(t).URL, "tok-app")
		reg.Add(&registry.Entry{Name: "app", Mount: "/app", Client: c, Token: "tok-app"})
		reg.SetHealth("app", true, nil)
		signer, _ := identity.GenerateSigner()

		// Who brings nothing is anonymous; what may be its credentials
		// cannot be judged without it.
		if id, err := (PluginAuth{Registry: reg}).Authenticate(httptest.NewRequest("GET", "/app/x", nil)); id != nil || err != nil {
			t.Fatalf("no credentials: %v %v", id, err)
		}
		h := New(Options{Registry: reg, Signer: signer, Auth: PluginAuth{Registry: reg}})
		for name, value := range map[string]string{"Cookie": "session=x", "Authorization": "Bearer x"} {
			req := httptest.NewRequest("GET", "/app/x", nil)
			req.Header.Set(name, value)
			if id, err := (PluginAuth{Registry: reg}).Authenticate(req); id != nil || !errors.Is(err, ErrAuthUnavailable) {
				t.Fatalf("%s: %v %v", name, id, err)
			}
			rec := do(h, "GET", "/api/app/x", map[string]string{name: value})
			if rec.Code != 503 || errCode(t, rec) != "auth_unavailable" {
				t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
			}
		}
	})

	tests := []struct {
		name    string
		handler http.HandlerFunc
		want    *identity.Identity // nil means anonymous
		wantErr bool
	}{
		{"identity", reply(`{"identity":{"sub":"alice","groups":["dev","ops"]}}`, 200), &identity.Identity{Subject: "user:default/alice", Groups: []string{"group:default/dev", "group:default/ops"}}, false},
		{"identity without groups", reply(`{"identity":{"sub":"bob"}}`, 200), &identity.Identity{Subject: "user:default/bob"}, false},
		{"null is anonymous", reply(`{"identity":null}`, 200), nil, false},
		{"missing identity key", reply(`{}`, 200), nil, true},
		{"empty sub", reply(`{"identity":{"sub":""}}`, 200), nil, true},
		{"missing sub", reply(`{"identity":{"groups":["x"]}}`, 200), nil, true},
		{"identity not an object", reply(`{"identity":"alice"}`, 200), nil, true},
		{"malformed", reply(`not json`, 200), nil, true},
		{"empty body", reply(``, 200), nil, true},
		{"500", reply(`{"identity":{"sub":"alice"}}`, 500), nil, true},
		{"401", reply(`{"identity":null}`, 401), nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg, _ := authSetup(t, tt.handler)
			id, err := PluginAuth{Registry: reg}.Authenticate(httptest.NewRequest("GET", "/app/x", nil))
			if tt.wantErr {
				if !errors.Is(err, ErrAuthUnavailable) || id != nil {
					t.Fatalf("%v %v", id, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (id == nil) != (tt.want == nil) || (id != nil && (id.Subject != tt.want.Subject || strings.Join(id.Groups, ",") != strings.Join(tt.want.Groups, ","))) {
				t.Fatalf("got %+v want %+v", id, tt.want)
			}
		})
	}

	t.Run("slow provider", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release) // unblocks the handler before the server closes
		reg, _ := authSetup(t, func(w http.ResponseWriter, r *http.Request) { <-release })
		a := PluginAuth{Registry: reg, timeout: 50 * time.Millisecond}
		start := time.Now()
		id, err := a.Authenticate(httptest.NewRequest("GET", "/app/x", nil))
		if !errors.Is(err, ErrAuthUnavailable) || id != nil {
			t.Fatalf("%v %v", id, err)
		}
		if time.Since(start) > 2*time.Second {
			t.Error("timeout not applied")
		}
	})

	t.Run("default timeout is 2s", func(t *testing.T) {
		if got := (PluginAuth{}).timeoutOrDefault(); got != 2*time.Second {
			t.Errorf("got %v", got)
		}
	})

	t.Run("provider not ready", func(t *testing.T) {
		called := false
		reg, _ := authSetup(t, func(w http.ResponseWriter, r *http.Request) {
			called = true
			io.WriteString(w, `{"identity":null}`)
		})
		reg.SetHealth("idp", false, nil)
		id, err := PluginAuth{Registry: reg}.Authenticate(httptest.NewRequest("GET", "/app/x", nil))
		if !errors.Is(err, ErrAuthUnavailable) || id != nil || called {
			t.Fatalf("%v %v called=%v", id, err, called)
		}
		reg.SetStopped("idp")
		if _, err := (PluginAuth{Registry: reg}).Authenticate(httptest.NewRequest("GET", "/app/x", nil)); !errors.Is(err, ErrAuthUnavailable) {
			t.Errorf("stopped: %v", err)
		}
	})

	t.Run("request body and credentials", func(t *testing.T) {
		var gotPath, gotMethod, gotAuth string
		var body map[string]any
		reg, _ := authSetup(t, func(w http.ResponseWriter, r *http.Request) {
			gotPath, gotMethod, gotAuth = r.URL.Path, r.Method, r.Header.Get("Authorization")
			json.NewDecoder(r.Body).Decode(&body)
			io.WriteString(w, `{"identity":null}`)
		})
		req := httptest.NewRequest("PUT", "http://idp.example.com/app/x?q=1", nil)
		req.Header.Add("Cookie", "session=abc")
		req.Header.Add("Cookie", "b=2")
		req.Header.Set("Authorization", "Bearer user-secret")
		req.Header.Set("X-Other", "nope")
		req.Header.Set("X-Forwarded-For", "1.2.3.4")
		req.Header.Set("User-Agent", "curl/8.5.0")
		req.RemoteAddr = "192.0.2.7:51234"
		if _, err := (PluginAuth{Registry: reg}).Authenticate(req); err != nil {
			t.Fatal(err)
		}
		if gotMethod != "POST" || gotPath != "/_kigumi/cap/auth.v1/authenticate" || gotAuth != "Bearer tok-idp" {
			t.Errorf("%q %q %q", gotMethod, gotPath, gotAuth)
		}
		want := `{"client":{"ip":"192.0.2.7","userAgent":"curl/8.5.0"},"headers":{"Authorization":["Bearer user-secret"],"Cookie":["session=abc"]},"host":"idp.example.com","method":"PUT","path":"/app/x"}`
		got, _ := json.Marshal(body)
		if string(got) != want {
			t.Errorf("body\n got %s\nwant %s", got, want)
		}
	})

	t.Run("absent headers omitted", func(t *testing.T) {
		var body map[string]map[string]any
		reg, _ := authSetup(t, func(w http.ResponseWriter, r *http.Request) {
			json.NewDecoder(r.Body).Decode(&body)
			io.WriteString(w, `{"identity":null}`)
		})
		req := httptest.NewRequest("GET", "/app/x", nil)
		req.Header.Set("Cookie", "session=1")
		req.Header.Set("X-Other", "nope")
		if _, err := (PluginAuth{Registry: reg}).Authenticate(req); err != nil {
			t.Fatal(err)
		}
		if _, has := body["headers"]["Authorization"]; has || len(body["headers"]) != 1 {
			t.Errorf("headers %v", body["headers"])
		}
	})
}

func TestPluginAuthServer(t *testing.T) {
	t.Run("identity reaches plugin signed", func(t *testing.T) {
		reg, signer := authSetup(t, reply(`{"identity":{"sub":"alice","groups":["dev"]}}`, 200))
		h := New(Options{Registry: reg, Signer: signer, Auth: PluginAuth{Registry: reg}})
		for _, target := range []string{"/app/x", "/api/app/x"} {
			e := decodeEcho(t, do(h, "GET", target, map[string]string{"X-Kigumi-Identity": "forged"}))
			tok := e.Headers["X-Kigumi-Identity"]
			if len(tok) != 1 {
				t.Fatalf("%s headers %v", target, e.Headers)
			}
			id, err := signer.Verify(tok[0], time.Now())
			if err != nil || id.Subject != "user:default/alice" || len(id.Groups) != 1 || id.Groups[0] != "group:default/dev" {
				t.Fatalf("%s: %v %v", target, id, err)
			}
		}
	})
	t.Run("anonymous when no provider", func(t *testing.T) {
		reg, signer := authSetup(t, nil)
		h := New(Options{Registry: reg, Signer: signer, Auth: PluginAuth{Registry: reg}})
		e := decodeEcho(t, do(h, "GET", "/app/x", nil))
		if _, has := e.Headers["X-Kigumi-Identity"]; has {
			t.Error("identity present")
		}
	})
	t.Run("fail closed", func(t *testing.T) {
		for name, handler := range map[string]http.HandlerFunc{
			"500": reply(`{"identity":{"sub":"alice"}}`, 500), "malformed": reply(`x`, 200), "no key": reply(`{}`, 200),
		} {
			reg, signer := authSetup(t, handler)
			h := New(Options{Registry: reg, Signer: signer, Auth: PluginAuth{Registry: reg}})
			for _, target := range []string{"/app/x", "/api/app/x"} {
				rec := do(h, "GET", target, nil)
				if rec.Code != 503 || errCode(t, rec) != "auth_unavailable" {
					t.Errorf("%s %s: %d %s", name, target, rec.Code, rec.Body)
				}
			}
		}
	})
	t.Run("browser capability route fail closed", func(t *testing.T) {
		reg, signer := authSetup(t, reply(`x`, 200))
		h := New(Options{Registry: reg, Signer: signer, Auth: PluginAuth{Registry: reg}})
		rec := do(h, "GET", "/api/_cap/catalog.v1/problems", nil)
		if rec.Code != 503 || errCode(t, rec) != "auth_unavailable" {
			t.Errorf("%d %s", rec.Code, rec.Body)
		}
	})
}

func TestAuthV1Reserved(t *testing.T) {
	h, _ := capSetup(t, nil)
	for name, tt := range map[string]struct {
		target string
		hdr    map[string]string
	}{
		"browser":      {"/api/_cap/auth.v1/authenticate", nil},
		"browser bare": {"/api/_cap/auth.v1", nil},
		"plugin":       {"/_kigumi/cap/auth.v1/authenticate", bearer("app")},
		"plugin bare":  {"/_kigumi/cap/auth.v1", bearer("other")},
	} {
		t.Run(name, func(t *testing.T) {
			rec := do(h, "POST", tt.target, tt.hdr)
			if rec.Code != 403 || errCode(t, rec) != "capability_reserved" {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestPluginAuthNormalization(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantSub    string
		wantGroups string
		wantErr    bool
	}{
		{name: "plain", body: `{"sub":"alice","groups":["dev","ops"]}`, wantSub: "user:default/alice", wantGroups: "group:default/dev,group:default/ops"},
		{name: "full refs", body: `{"sub":"user:default/alice","groups":["group:default/dev"]}`, wantSub: "user:default/alice", wantGroups: "group:default/dev"},
		{name: "namespaced user", body: `{"sub":"corp/alice"}`, wantErr: true},
		{name: "namespaced group", body: `{"sub":"alice","groups":["corp/dev"]}`, wantErr: true},
		{name: "case folded", body: `{"sub":"Alice","groups":["DEV"]}`, wantSub: "user:default/alice", wantGroups: "group:default/dev"},
		{name: "deduplicated and sorted", body: `{"sub":"alice","groups":["ops","dev","group:default/ops","DEV"]}`, wantSub: "user:default/alice", wantGroups: "group:default/dev,group:default/ops"},
		{name: "no groups", body: `{"sub":"alice"}`, wantSub: "user:default/alice"},
		{name: "wrong sub kind", body: `{"sub":"group:default/dev"}`, wantErr: true},
		{name: "wrong group kind", body: `{"sub":"alice","groups":["user:default/bob"]}`, wantErr: true},
		{name: "invalid sub", body: `{"sub":"not valid!"}`, wantErr: true},
		{name: "invalid group", body: `{"sub":"alice","groups":["ok","bad group"]}`, wantErr: true},
		{name: "empty group", body: `{"sub":"alice","groups":[""]}`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg, _ := authSetup(t, reply(`{"identity":`+tt.body+`}`, 200))
			id, err := PluginAuth{Registry: reg}.Authenticate(httptest.NewRequest("GET", "/app/x", nil))
			if tt.wantErr {
				if !errors.Is(err, ErrAuthUnavailable) || id != nil {
					t.Fatalf("%+v %v", id, err)
				}
				return
			}
			if err != nil || id.Subject != tt.wantSub || strings.Join(id.Groups, ",") != tt.wantGroups {
				t.Fatalf("%+v %v", id, err)
			}
		})
	}

	t.Run("users auth keeps provider groups and profile", func(t *testing.T) {
		reg, _ := authSetup(t, reply(`{"identity":{"sub":"alice","groups":["dev"],"name":"Alice","email":"a@example.com"}}`, 200))
		id, err := PluginAuth{Registry: reg}.Authenticate(httptest.NewRequest("GET", "/app/x", nil))
		if err != nil || id.Name != "Alice" || id.Email != "a@example.com" || strings.Join(id.Groups, ",") != "group:default/dev" {
			t.Fatalf("%+v %v", id, err)
		}
	})
}
