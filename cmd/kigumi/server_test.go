package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
)

// cliCommands sorts every command kigumi's usage lists by how it finds a
// kigumi: "server" commands call the one --server, KIGUMI_SERVER or the
// last login names; "live" ones work offline unless --server names one;
// "local" ones need none. A command the usage lists but this table does
// not, or the other way round, fails TestCommandsFindServer.
var cliCommands = map[string]string{
	"run": "local", "dev": "local", "plugin new": "local", "validate": "local", "schema": "local", "config show": "local", "version": "local", "completion": "local", "audit verify": "local",
	"db status": "local", "db setup": "local", "db migrate": "local", "db check": "local", "db export": "local", "db import": "local", "db copy": "local", "plugin exec": "local",
	"audit query": "server", "audit tail": "server", "audit export": "server",
	"catalog validate": "live", "catalog schema": "live",
	"auth login": "server", "auth logout": "server", "auth status": "server", "auth exchange": "server",
	"event watch": "server", "event types": "server", "status": "server",
	"workflow gate": "server", "scorecard show": "server", "end-of-life show": "server", "security show": "server", "plugin list": "server", "plugin health": "server",
	"plugin status": "server", "plugin restart": "server", "reload": "server",
}

// TestCommandsFindServer: every command that calls a kigumi finds it the
// one way, so KIGUMI_SERVER names it for each.
func TestCommandsFindServer(t *testing.T) {
	listed := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^  ([a-z-]+(?: [a-z]+)?)\s{2,}`).FindAllStringSubmatch(usage(), -1) {
		listed[m[1]] = true
		if cliCommands[m[1]] == "" {
			t.Errorf("usage lists %q, which cliCommands does not sort", m[1])
		}
	}
	for c := range cliCommands {
		if !listed[c] {
			t.Errorf("cliCommands sorts %q, which usage does not list", c)
		}
	}

	t.Setenv("KIGUMI_CONFIG_DIR", t.TempDir())
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusTeapot)
	}))
	defer srv.Close()
	t.Setenv(serverEnv, srv.URL)
	platform := filepath.Join(t.TempDir(), "platform-token")
	os.WriteFile(platform, []byte("jwt"), 0o600)
	args := map[string][]string{
		"auth exchange":    {"--service-account", "serviceaccount:default/ci", "--token-file", platform},
		"workflow gate":    {"--on-error", "deny", "--timeout", "100ms", "--trigger", "manual", "default/w"},
		"plugin status":    {},
		"plugin restart":   {"--wait=false", "x"},
		"event watch":      {},
		"scorecard show":   {"checkout"},
		"end-of-life show": {"checkout"},
		"security show":    {"checkout"},
	}
	for c, kind := range cliCommands {
		if kind != "server" || c == "auth login" || c == "auth logout" || c == "auth status" {
			continue // the auth commands read the stored login for it; below
		}
		before := hits.Load()
		var out, errs bytes.Buffer
		run(append(strings.Fields(c), args[c]...), &out, &errs)
		if hits.Load() == before {
			t.Errorf("kigumi %s did not call %s, the kigumi %s names: %s", c, srv.URL, serverEnv, errs.String())
		}
	}
	for _, c := range []string{"auth logout", "auth status"} {
		var out, errs bytes.Buffer
		run(strings.Fields(c), &out, &errs)
		if !strings.Contains(errs.String(), "Not logged in to "+srv.URL) {
			t.Errorf("kigumi %s did not look for a login to %s: %s", c, srv.URL, errs.String())
		}
	}
}

// --server is declared in server.go alone, so it means the same
// everywhere; the old --addr and a URL as an argument are gone.
func TestServerFlagOneWay(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	decl := regexp.MustCompile(`\.String(Var)?\(([^,]+, )?"(server|addr)"`)
	for _, f := range files {
		if f == "server.go" || strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if m := decl.Find(b); m != nil {
			t.Errorf("%s declares a flag of its own, %s: use serverFlag or liveServerFlag", f, m)
		}
	}
}
