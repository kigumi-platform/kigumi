package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestStatus(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	body := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_kigumi/status" || r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("%s %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		w.Write([]byte(body))
	}))
	defer srv.Close()
	since := time.Now().Add(-3 * time.Minute).UTC().Format(time.RFC3339)
	body = `{"items":[{"name":"catalog","status":"ready","since":"` + since + `","conditions":[{"type":"Synced","status":"True","reason":"Listed"}],"restarts":2,"livenessRestarts":1,"breaker":{"state":"closed"}},
		{"name":"docs","status":"unhealthy","message":"waiting for sources","conditions":[],"restarts":0,"breaker":{"state":"open","failures":5}}]}`
	var out, errs bytes.Buffer
	if code := statusCmd(context.Background(), []string{"--server", srv.URL}, &out, &errs); code != 1 {
		t.Errorf("exit %d with a plugin not ready: %s", code, errs.String())
	}
	got := out.String()
	for _, want := range []string{"PLUGIN", "catalog  ready", "3m", "2 (1 unresponsive)", "Synced=True/Listed", "docs", "open (5 failing)", `"waiting for sources"`} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	body = `{"items":[{"name":"catalog","status":"ready","conditions":[],"breaker":{"state":"closed"}}]}`
	out.Reset()
	if code := statusCmd(context.Background(), []string{"--server", srv.URL, "--json"}, &out, &errs); code != 0 || !strings.HasPrefix(out.String(), `{"items"`) {
		t.Errorf("exit %d: %s", code, out.String())
	}
}
