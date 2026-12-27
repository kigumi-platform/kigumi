package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A refused plugin must reach another replica on its next try.
func TestRefusedPluginTokenEndsTheConnection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { refusePluginToken(w) }))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized || !resp.Close {
		t.Errorf("status %d, connection closed: %v; want 401 on a closed connection", resp.StatusCode, resp.Close)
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
