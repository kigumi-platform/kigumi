package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReloadCmd(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	for _, c := range []struct {
		name     string
		status   int
		body     string
		code     int
		out, err string
	}{
		{"changes", 200, `{"added":["docs"],"removed":[],"restarted":["catalog"],"updated":[],"needsRestart":["server.listen"],"warnings":["plugin a uses x.v1, which no plugin provides any more"]}`,
			0, "added: docs\nrestarted: catalog\nneeds a restart of core: server.listen\n", "warning: plugin a uses"},
		{"nothing", 200, `{"added":[],"removed":[],"restarted":[],"updated":[],"needsRestart":[],"warnings":[]}`, 0, "reloaded: no plugin changed\n", ""},
		{"a plugin cannot run", 200, `{"added":["docs"],"warnings":["plugin docs cannot run: it does not answer"]}`, 1, "added: docs\n", "cannot run"},
		{"rejected", 422, `{"error":{"code":"invalid_config","message":"nothing was changed"},"problems":["line 3: unknown key"]}`, 1, "", "  line 3: unknown key"},
		{"every replica", 200, `{"added":["docs"],"replicas":[{"name":"a","self":true,"state":"done","added":["docs"]},{"name":"b","state":"done"}]}`, 0, "a: added: docs\nb: reloaded: no plugin changed\n", ""},
		{"a replica rejected its file", 200, `{"added":["docs"],"replicas":[{"name":"a","self":true,"state":"done","added":["docs"]},{"name":"b","state":"rejected","message":"its kigumi.yml has problems","problems":["line 3: unknown key"]}]}`,
			1, "a: added: docs\n", "error: b rejected: its kigumi.yml has problems\n  line 3: unknown key"},
		{"a plugin cannot run on a replica", 200, `{"replicas":[{"name":"a","state":"done"},{"name":"b","state":"done","warnings":["plugin docs cannot run: it exits"]}]}`,
			1, "a: reloaded: no plugin changed\nb: reloaded: no plugin changed\n", "warning: b: plugin docs cannot run"},
		{"others not asked", 200, `{"added":["docs"],"replicasError":"the database is unavailable"}`, 1, "added: docs\n", "error: the database is unavailable"},
		{"read-only token", 403, `{"error":{"code":"insufficient_scope","message":"no"}}`, 1, "", "--scope core:write"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/_kigumi/config/reload" || r.Header.Get("Authorization") != "Bearer tok" {
					t.Errorf("called %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(c.status)
				w.Write([]byte(c.body))
			}))
			defer srv.Close()
			var out, errs bytes.Buffer
			if code := reloadCmd(context.Background(), []string{"--server", srv.URL}, &out, &errs); code != c.code || out.String() != c.out || !strings.Contains(errs.String(), c.err) {
				t.Errorf("exit %d\n%s\n%s", code, out.String(), errs.String())
			}
		})
	}
}
