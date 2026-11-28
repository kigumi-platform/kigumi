package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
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
			w.Write([]byte(`{"user":{"sub":"user:default/alice","groups":[],"guest":false}}`))
		}
	}))
	defer srv.Close()
	var out, errs bytes.Buffer
	if code := overviewCmd(context.Background(), []string{"--server", srv.URL}, &out, &errs); code != 1 {
		t.Errorf("exit %d when degraded: %s", code, errs.String())
	}
	for _, want := range []string{"degraded", "1 of 2 ready", "docs (unhealthy)", "kigumi plugins status PLUGIN", "user:default/alice"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
	healthy = true
	out.Reset()
	if code := overviewCmd(context.Background(), []string{"--server", srv.URL, "--json"}, &out, &errs); code != 0 ||
		!strings.Contains(out.String(), `"healthy":true`) || !strings.Contains(out.String(), `"ready":2`) || !strings.Contains(out.String(), `"notReady":[]`) {
		t.Errorf("exit %d: %s", code, out.String())
	}
	errs.Reset()
	if code := overviewCmd(context.Background(), []string{"--server", srv.URL, "catalog"}, &out, &errs); code != 2 || !strings.Contains(errs.String(), "kigumi plugins status PLUGIN") {
		t.Errorf("with a name: %d %s", code, errs.String())
	}
}
