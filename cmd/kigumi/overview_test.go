package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// kigumi status sums a kigumi up from what core answers anyone, plus who
// the token is; 1 when it is not healthy.
func TestOverview(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	healthy := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/_kigumi/health":
			if auth != "" {
				t.Error("health sent the token")
			}
			if !healthy {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		case "/_kigumi/plugins":
			if auth != "" {
				t.Error("plugins sent the token")
			}
			st := "unhealthy"
			if healthy {
				st = "ready"
			}
			w.Write([]byte(`[{"name":"catalog","status":"ready"},{"name":"docs","status":"` + st + `"}]`))
		case "/_kigumi/me":
			if auth != "Bearer tok" {
				t.Errorf("me without the token: %q", auth)
			}
			w.Write([]byte(`{"user":{"sub":"user:default/alice","groups":[],"guest":false},"version":"v1.2.3"}`))
		}
	}))
	defer srv.Close()
	var out, errs bytes.Buffer
	if code := overviewCmd(context.Background(), []string{"--server", srv.URL}, &out, &errs); code != 1 {
		t.Errorf("exit %d when degraded: %s", code, errs.String())
	}
	for _, want := range []string{"degraded", "1 of 2 ready", "docs (unhealthy)", "kigumi plugins status PLUGIN", "user:default/alice", srv.URL + " v1.2.3, degraded"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
	healthy = true
	out.Reset()
	if code := overviewCmd(context.Background(), []string{"--server", srv.URL, "--json"}, &out, &errs); code != 0 ||
		!strings.Contains(out.String(), `"healthy":true`) || !strings.Contains(out.String(), `"ready":2`) || !strings.Contains(out.String(), `"notReady":[]`) || !strings.Contains(out.String(), `"version":"v1.2.3"`) {
		t.Errorf("exit %d: %s", code, out.String())
	}
	errs.Reset()
	if code := overviewCmd(context.Background(), []string{"--server", srv.URL, "catalog"}, &out, &errs); code != 2 || !strings.Contains(errs.String(), "kigumi plugins status PLUGIN") {
		t.Errorf("with a name: %d %s", code, errs.String())
	}
}

// With server.hideVersion /me tells no version; an admin gets it from the
// status, and anyone else is refused it there and sees none.
func TestOverviewHiddenVersion(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	admin := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/_kigumi/plugins":
			w.Write([]byte(`[]`))
		case "/_kigumi/me":
			w.Write([]byte(`{"user":{"sub":"user:default/alice","groups":[],"guest":false}}`))
		case "/_kigumi/status":
			if !admin {
				w.WriteHeader(http.StatusForbidden)
				w.Write([]byte(`{"error":"forbidden"}`))
				return
			}
			w.Write([]byte(`{"items":[],"restart":false,"version":"v1.2.3","core":{"conditions":[
				{"type":"AuditRecording","status":"True"},{"type":"AuditPruning","status":"False","reason":"Held","severity":"Info"},
				{"type":"AuditSinksCurrent","status":"False","reason":"Behind","severity":"Warning"}]}}`))
		}
	}))
	defer srv.Close()
	var out, errs bytes.Buffer
	overviewCmd(context.Background(), []string{"--server", srv.URL, "--json"}, &out, &errs)
	if !strings.Contains(out.String(), `"version":"v1.2.3"`) {
		t.Errorf("admin: %s", out.String())
	}
	// An admin sees core's problems, not what is of severity Info.
	out.Reset()
	if code := overviewCmd(context.Background(), []string{"--server", srv.URL}, &out, &errs); code != 1 ||
		!strings.Contains(out.String(), "core:     AuditSinksCurrent (Behind)\n") {
		t.Errorf("admin: exit %d\n%s", code, out.String())
	}
	admin = false
	out.Reset()
	overviewCmd(context.Background(), []string{"--server", srv.URL}, &out, &errs)
	if strings.Contains(out.String(), "v1.2.3") || !strings.Contains(out.String(), "kigumi:   "+srv.URL+", healthy") {
		t.Errorf("user: %s", out.String())
	}
}

// With no --server and no login, kigumi status says this CLI's version and
// how to name a kigumi instead of failing on a missing flag.
func TestOverviewNoServer(t *testing.T) {
	t.Setenv("KIGUMI_CONFIG_DIR", t.TempDir())
	var out, errs bytes.Buffer
	if code := overviewCmd(context.Background(), nil, &out, &errs); code != 1 || errs.Len() > 0 {
		t.Errorf("exit %d: %s", code, errs.String())
	}
	for _, want := range []string{"cli:      kigumi " + version, "kigumi auth login --server <url>", "--server URL"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
	out.Reset()
	overviewCmd(context.Background(), []string{"--json"}, &out, &errs)
	if !strings.Contains(out.String(), `"cli":"`+version+`"`) || !strings.Contains(out.String(), `"server":""`) {
		t.Errorf("json: %s", out.String())
	}
}

// plugins list and health find their kigumi as the --server commands do,
// with --config ahead of a login, and a kigumi on this machine without either.
func TestLocalServer(t *testing.T) {
	t.Setenv("KIGUMI_CONFIG_DIR", t.TempDir())
	cfg := t.TempDir() + "/kigumi.yml"
	if err := os.WriteFile(cfg, []byte("apiVersion: kigumi/v1\nserver:\n  listen: \":9999\"\nplugins:\n  - name: hello\n    run: ./hello\n    mount: /hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check := func(flag, config, want string) {
		t.Helper()
		if got, err := localServer(flag, config); err != nil || got != want {
			t.Errorf("localServer(%q, %q) = %q, %v; want %q", flag, config, got, err, want)
		}
	}
	check("", "", defaultAddr)
	check("", cfg, "http://127.0.0.1:9999")
	check("http://kigumi.example:8080/", cfg, "http://kigumi.example:8080")
	c := &credentials{Default: "https://kigumi.example", Servers: map[string]*storedLogin{}}
	if err := c.save(); err != nil {
		t.Fatal(err)
	}
	check("", "", "https://kigumi.example")
	check("", cfg, "http://127.0.0.1:9999")
	t.Setenv(serverEnv, "https://env.example")
	check("", cfg, "https://env.example")
}
