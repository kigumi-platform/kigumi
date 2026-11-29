package server

import (
	"net/http"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// A browser opening a page of a plugin that is down gets a notice in the
// shell, which keeps the top bar and sidebar; a plain page when the shell
// is down too. Scripts and API clients get the error body.
func TestNoticeInShell(t *testing.T) {
	g, err := graph.Resolve([]graph.Node{
		{Name: "shell", Mount: "/home", Provides: []string{"ui.v1"}},
		{Name: "app", Mount: "/app"},
	})
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	for _, n := range []struct{ name, mount, label string }{{"shell", "/home", "Home"}, {"app", "/app", "<Apps>"}} {
		c, err := plugin.NewURLClient(n.name, echoServer(t).URL, "tok-"+n.name)
		if err != nil {
			t.Fatal(err)
		}
		m := &manifest.Manifest{Version: "1.0.0", UI: &manifest.UI{Entry: "/", Nav: &manifest.Nav{Label: n.label}}}
		reg.Add(&registry.Entry{Name: n.name, Mount: n.mount, Manifest: m, Client: c, Token: "tok-" + n.name})
		reg.SetHealth(n.name, true, nil)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	h := New(Options{Registry: reg, Signer: signer, Auth: staticAuth{&identity.Identity{Subject: "user:default/alice"}}})
	page := map[string]string{"Accept": "text/html,*/*;q=0.8"}

	reg.SetHealth("app", false, nil)
	rec := do(h, "GET", "/app/x", page)
	body := rec.Body.String()
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(body, "<kigumi-shell>") || !strings.Contains(body, `src="/_kigumi/ui/shell.js"`) ||
		!strings.Contains(body, "&lt;Apps&gt; is not available right now.") || strings.Contains(body, "<Apps>") {
		t.Errorf("in the shell: %d %s", rec.Code, body)
	}
	if rec := do(h, "GET", "/app/x", nil); rec.Code != http.StatusServiceUnavailable || errCode(t, rec) != "plugin_unavailable" {
		t.Errorf("script: %d %s", rec.Code, rec.Body)
	}

	// The shell down too: a plain page, for its own pages as for others.
	reg.SetHealth("shell", false, nil)
	for _, path := range []string{"/app/x", "/home/"} {
		rec := do(h, "GET", path, page)
		if b := rec.Body.String(); rec.Code != http.StatusServiceUnavailable || strings.Contains(b, "kigumi-shell") || strings.Contains(b, "/_kigumi/ui/") || !strings.Contains(b, "not available right now") {
			t.Errorf("%s without the shell: %d %s", path, rec.Code, b)
		}
	}
}
