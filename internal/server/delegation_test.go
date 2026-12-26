package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// TestDelegation: a plugin calling a capability for a person hands the
// provider their identity with what the plugin does not take of the
// contract's permissions withheld: its manifest's delegation, narrowed by
// kigumi.yml's, gathered along the call. A capability neither names keeps
// all; a call made for no user is not touched.
func TestDelegation(t *testing.T) {
	g, err := graph.Resolve([]graph.Node{
		{Name: "catalog", Provides: []string{"catalog.v1"}, Mount: "/catalog"},
		{Name: "engine", Provides: []string{"workflow.v1"}, Requires: []string{"catalog.v1"}, Mount: "/engine"},
		{Name: "app", Requires: []string{"catalog.v1", "workflow.v1"}, Mount: "/app"},
	})
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	manifests := map[string]*manifest.Manifest{
		"catalog": {Name: "catalog", Provides: []string{"catalog.v1"}},
		"engine":  {Name: "engine", Provides: []string{"workflow.v1"}, Requires: []string{"catalog.v1"}, Delegation: map[string][]string{"catalog.v1": {"catalog.entity.read"}}},
		"app":     {Name: "app", Requires: []string{"catalog.v1", "workflow.v1"}, Delegation: map[string][]string{"workflow.v1": {"workflow.run.read", "workflow.run.start"}}},
	}
	for _, n := range []string{"catalog", "engine", "app"} {
		c, err := plugin.NewURLClient(n, echoServer(t).URL, "tok-"+n)
		if err != nil {
			t.Fatal(err)
		}
		reg.Add(&registry.Entry{Name: n, Mount: "/" + n, Client: c, Token: "tok-" + n, Manifest: manifests[n], Requires: manifests[n].Requires})
		reg.SetHealth(n, true, nil)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	// kigumi.yml narrows app's catalog.v1, which its manifest leaves whole.
	h := New(Options{Registry: reg, Signer: signer, Settings: FixedSettings(PluginSettings{Delegation: map[string]map[string][]string{"app": {"catalog.v1": {"catalog.entity.read", "catalog.entity.discover"}}}})})
	call := func(caller, path string, id *identity.Identity) *identity.Identity {
		t.Helper()
		hdr := bearer(caller)
		if id != nil {
			tok, err := signer.Sign(*id, caller, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			hdr["X-Kigumi-Identity"] = tok
		}
		got := decodeEcho(t, do(h, "GET", path, hdr)).Headers["X-Kigumi-Identity"]
		if len(got) == 0 {
			return nil
		}
		out, err := signer.Verify(got[0], time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return &out
	}
	alice := &identity.Identity{Subject: "user:default/alice"}
	for _, c := range []struct {
		caller, path string
		id           *identity.Identity
		want         string
	}{
		{"app", "/_kigumi/cap/workflow.v1@engine/runs", alice, "workflow.log.read,workflow.run.delete,workflow.run.stop,workflow.wait.use"},
		{"app", "/_kigumi/cap/catalog.v1/entities", alice, "catalog.problems.read"},
		{"engine", "/_kigumi/cap/catalog.v1/entities", alice, "catalog.entity.discover,catalog.problems.read"},
		// What was withheld from the engine's caller stays withheld.
		{"engine", "/_kigumi/cap/catalog.v1/entities", &identity.Identity{Subject: "user:default/alice", Withheld: []string{"workflow.run.stop"}}, "catalog.entity.discover,catalog.problems.read,workflow.run.stop"},
	} {
		got := call(c.caller, c.path, c.id)
		if got == nil || strings.Join(got.Withheld, ",") != c.want {
			t.Errorf("%s %s: withheld %v, want %s", c.caller, c.path, got, c.want)
		}
	}
	// For no user, the plugin is scoped as itself instead.
	if got := call("app", "/_kigumi/cap/catalog.v1/entities", nil); got == nil || got.Subject != "plugin:default/app" || len(got.Withheld) != 0 {
		t.Errorf("for no user: %+v", got)
	}
	s := &server{reg: reg, live: FixedSettings(PluginSettings{Delegation: map[string]map[string][]string{"app": {"catalog.v1": {"catalog.entity.read", "catalog.entity.discover"}}}})}
	if got := s.pluginWithheld("app"); !slices.Equal(got["catalog.v1"], []string{"catalog.problems.read"}) || len(got["workflow.v1"]) != 4 {
		t.Errorf("status: %v", got)
	}
	if got := s.pluginWithheld("catalog"); got != nil {
		t.Errorf("catalog takes all: %v", got)
	}
	// permissions.delegation: declared: what neither names takes none.
	s.live = withSettings(s.live, func(p *PluginSettings) { p.DelegationDeclared = true })
	if got := s.withheldFrom("engine", "catalog.v1"); len(got) != 2 {
		t.Errorf("engine's declared catalog.v1: %v", got)
	}
	if got := s.withheldFrom("app", "workflow.v1"); len(got) != 4 {
		t.Errorf("declared stays as declared: %v", got)
	}
	app, _ := s.reg.Get("app")
	app.Manifest.Delegation = nil
	if got := s.withheldFrom("app", "workflow.v1"); len(got) != 6 {
		t.Errorf("undeclared takes none: %v", got)
	}
}

// TestDelegationChain runs a call the whole way through core's routing: a
// plugin asks the catalog for alice; the catalog asks the permission
// provider about her with the identity core handed it; core denies what the
// plugin's delegation withholds, though the provider allows everything,
// and passes the rest as the provider says.
func TestDelegationChain(t *testing.T) {
	g, err := graph.Resolve([]graph.Node{
		{Name: "catalog", Provides: []string{"catalog.v1"}, Requires: []string{"permission.v1"}, Mount: "/catalog"},
		{Name: "rbac", Provides: []string{"permission.v1"}, Mount: "/rbac"},
		{Name: "app", Requires: []string{"catalog.v1"}, Mount: "/app"},
		{Name: "full", Requires: []string{"catalog.v1"}, Mount: "/full"},
	})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	var h http.Handler
	core := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	t.Cleanup(core.Close)
	// The catalog checks both read and discover for the user it is asked
	// for, as a provider of catalog.v1 does, and answers what core said.
	catalog := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := `{"checks":[{"permission":"catalog.entity.read","resource":{"type":"catalog-entity","ref":"component:default/a"}},{"permission":"catalog.entity.discover","resource":{"type":"catalog-entity","ref":"component:default/a"}}]}`
		req, _ := http.NewRequest(http.MethodPost, core.URL+"/_kigumi/cap/permission.v1/authorize", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer tok-catalog")
		req.Header.Set("X-Kigumi-Identity", r.Header.Get("X-Kigumi-Identity"))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	})
	perm := &fakePerm{} // allows everything
	manifests := map[string]*manifest.Manifest{
		"catalog": {Name: "catalog", Provides: []string{"catalog.v1"}, Requires: []string{"permission.v1"}},
		"rbac":    {Name: "rbac", Provides: []string{"permission.v1"}},
		"app":     {Name: "app", Requires: []string{"catalog.v1"}, Delegation: map[string][]string{"catalog.v1": {"catalog.entity.read"}}},
		"full":    {Name: "full", Requires: []string{"catalog.v1"}},
	}
	for n, hh := range map[string]http.Handler{"catalog": catalog, "rbac": perm, "app": http.NotFoundHandler(), "full": http.NotFoundHandler()} {
		srv := httptest.NewServer(hh)
		t.Cleanup(srv.Close)
		c, err := plugin.NewURLClient(n, srv.URL, "tok-"+n)
		if err != nil {
			t.Fatal(err)
		}
		reg.Add(&registry.Entry{Name: n, Mount: "/" + n, Client: c, Token: "tok-" + n, Manifest: manifests[n], Requires: manifests[n].Requires})
		reg.SetHealth(n, true, nil)
	}
	h = New(Options{Registry: reg, Signer: signer})
	ask := func(caller string) string {
		t.Helper()
		tok, err := signer.Sign(identity.Identity{Subject: "user:default/alice"}, caller, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(http.MethodGet, core.URL+"/_kigumi/cap/catalog.v1/entities/component/default/a", nil)
		req.Header.Set("Authorization", "Bearer tok-"+caller)
		req.Header.Set("X-Kigumi-Identity", tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct {
			Results []struct {
				Allow  bool   `json:"allow"`
				Reason string `json:"reason"`
			} `json:"results"`
		}
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK || json.Unmarshal(b, &out) != nil {
			t.Fatalf("%s: %d %s", caller, resp.StatusCode, b)
		}
		var s []string
		for _, r := range out.Results {
			s = append(s, fmt.Sprintf("%v/%s", r.Allow, r.Reason))
		}
		return strings.Join(s, " ")
	}
	if got, want := ask("app"), "true/test false/withheld"; got != want {
		t.Errorf("app, which takes only read: %s, want %s", got, want)
	}
	if got, want := ask("full"), "true/test true/test"; got != want {
		t.Errorf("full, which declares nothing: %s, want %s", got, want)
	}
	if got, want := ask("app"), "true/test false/withheld"; got != want {
		t.Errorf("app again, after full: %s, want %s", got, want)
	}
	perm.mu.Lock()
	identityAtProvider := perm.last.identity
	perm.mu.Unlock()
	if id, err := signer.Verify(identityAtProvider, time.Now()); err != nil || id.Subject != "user:default/alice" || !slices.Contains(id.Withheld, "catalog.entity.discover") {
		t.Errorf("the provider was asked about %+v (%v)", id, err)
	}
}
