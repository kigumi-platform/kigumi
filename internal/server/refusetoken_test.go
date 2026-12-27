package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// A refused plugin must reach another replica on its next try. One that core
// still reads the manifest of has the right token, so it is told to wait.
func TestRefusedPluginToken(t *testing.T) {
	reg := registry.New(&graph.Graph{})
	reg.SetStarting("late", "tok-late")
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(Options{Registry: reg, Signer: signer}))
	defer srv.Close()
	for token, want := range map[string]struct {
		status int
		code   string
	}{
		"tok-late": {http.StatusServiceUnavailable, "starting"},
		"tok-lat":  {http.StatusUnauthorized, "unauthenticated"},
		"":         {http.StatusUnauthorized, "unauthenticated"},
	} {
		req, err := http.NewRequest(http.MethodGet, srv.URL+"/_kigumi/permissions", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var body errorBody
		err = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != want.status || body.Error.Code != want.code || !resp.Close {
			t.Errorf("token %q: %d %q (%v), connection closed: %v; want %d %q on a closed connection", token, resp.StatusCode, body.Error.Code, err, resp.Close, want.status, want.code)
		}
	}
	reg.Forget("late")
	if reg.Starting("tok-late") {
		t.Error("the token of a plugin that is gone still counts")
	}
}

// Every endpoint refuses through refusePluginToken.
func TestOneRefusalOfPluginTokens(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		n += strings.Count(string(b), `"plugin token required"`)
	}
	if n != 1 {
		t.Errorf("%d places write the refusal of a plugin's token, want refusePluginToken alone", n)
	}
}
