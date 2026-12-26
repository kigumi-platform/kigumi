package main

import (
	"bytes"
	"context"
	"fmt"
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

// kigumi status NAME prints one plugin in full: each condition's message
// and its last restart with why; 1 for one not ready or none.
func TestStatusOne(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	last := time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"items":[{"name":"catalog","status":"degraded","message":"one source down","conditions":[{"type":"Synced","status":"False","reason":"SourceDown","message":"catalog-source-git: fetch failed"}],"restarts":3,"lastRestart":"` + last + `","lastRestartReason":"Requested","breaker":{"state":"closed","trips":1}},
			{"name":"docs","status":"ready","conditions":[],"breaker":{"state":"closed"}}]}`))
	}))
	defer srv.Close()
	var out, errs bytes.Buffer
	if code := statusCmd(context.Background(), []string{"--server", srv.URL, "catalog"}, &out, &errs); code != 1 {
		t.Errorf("exit %d for one degraded: %s", code, errs.String())
	}
	for _, want := range []string{"Plugin:", "catalog", "degraded", "one source down", "3, last 2m ago (Requested)", "1 trips", "SourceDown", "catalog-source-git: fetch failed"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "docs") {
		t.Error("printed another plugin")
	}
	out.Reset()
	if code := statusCmd(context.Background(), []string{"--server", srv.URL, "--json", "docs"}, &out, &errs); code != 0 || !strings.HasPrefix(out.String(), `{"name":"docs"`) {
		t.Errorf("json one: %d %s", code, out.String())
	}
	errs.Reset()
	if code := statusCmd(context.Background(), []string{"--server", srv.URL, "nope"}, &out, &errs); code != 1 || !strings.Contains(errs.String(), "no plugin nope") {
		t.Errorf("unknown: %d %s", code, errs.String())
	}
}

// kigumi plugins restart asks core, then waits until the plugin restarted
// and is ready again.
func TestRestartCmd(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	pollEvery = 10 * time.Millisecond
	var restarted bool
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "POST" && r.URL.Path == "/_kigumi/plugins/catalog/restart":
			restarted = true
			w.WriteHeader(http.StatusAccepted)
			w.Write([]byte(`{"plugin":"catalog","restarting":true}`))
		case r.Method == "POST" && r.URL.Path == "/_kigumi/plugins/ro/restart":
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"error":{"code":"insufficient_scope","message":"this credential does not have the scope core:write"}}`))
		case r.Method == "POST":
			w.WriteHeader(http.StatusConflict)
			w.Write([]byte(`{"error":{"code":"not_managed","message":"plugin ext runs outside core"}}`))
		default:
			n, st := 1, "ready"
			if restarted {
				if polls++; polls < 3 {
					st = "starting"
				}
				n = 2
			}
			fmt.Fprintf(w, `{"items":[{"name":"catalog","status":%q,"restarts":%d,"conditions":[],"breaker":{"state":"closed"}}]}`, st, n)
		}
	}))
	defer srv.Close()
	var out, errs bytes.Buffer
	if code := restartCmd(context.Background(), []string{"--server", srv.URL, "catalog"}, &out, &errs); code != 0 || !strings.Contains(out.String(), "catalog: restarted, ready") || polls < 3 {
		t.Errorf("exit %d after %d polls: %s %s", code, polls, out.String(), errs.String())
	}
	errs.Reset()
	if code := restartCmd(context.Background(), []string{"--server", srv.URL, "--wait=false", "ext"}, &out, &errs); code != 1 || !strings.Contains(errs.String(), "not_managed") {
		t.Errorf("not managed: %d %s", code, errs.String())
	}
	errs.Reset()
	if code := restartCmd(context.Background(), []string{"--server", srv.URL, "--wait=false", "ro"}, &out, &errs); code != 1 || !strings.Contains(errs.String(), "--scope core:write") {
		t.Errorf("read-only token: %d %s", code, errs.String())
	}
	if code := restartCmd(context.Background(), []string{"--server", srv.URL}, &out, &errs); code != 2 {
		t.Errorf("no name: %d", code)
	}
}

// With several replicas core waits for each, so the answer has it all.
func TestRestartCmdEveryReplica(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	second := `{"name":"b","state":"done"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprintf(w, `{"plugin":"catalog","restarting":true,"replicas":[{"name":"a","self":true,"state":"done"},%s]}`, second)
			return
		}
		w.WriteHeader(http.StatusForbidden) // the status is not needed
	}))
	defer srv.Close()
	var out, errs bytes.Buffer
	if code := restartCmd(context.Background(), []string{"--server", srv.URL, "catalog"}, &out, &errs); code != 0 || out.String() != "a: catalog: restarted, ready\nb: catalog: restarted, ready\n" || errs.Len() != 0 {
		t.Errorf("exit %d: %s %s", code, out.String(), errs.String())
	}
	second = `{"name":"b","state":"timeout","message":"it stopped"}`
	if code := restartCmd(context.Background(), []string{"--server", srv.URL, "catalog"}, &out, &errs); code != 1 || errs.String() != "error: b timeout: it stopped\n" {
		t.Errorf("exit %d: %s", code, errs.String())
	}
}

// Core's own conditions come first in the list, and in full as core; a
// problem among them exits 1, one of severity Info does not.
func TestStatusCore(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	body := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) }))
	defer srv.Close()
	body = `{"items":[{"name":"catalog","status":"ready","conditions":[],"breaker":{"state":"closed"}}],
		"core":{"conditions":[{"type":"AuditRecording","status":"True","reason":"Writing"},{"type":"AuditPruning","status":"False","reason":"Held","severity":"Info","message":"A legal hold keeps files past retention"}]}}`
	var out, errs bytes.Buffer
	if code := statusCmd(context.Background(), []string{"--server", srv.URL}, &out, &errs); code != 0 || !strings.Contains(out.String(), "core     -") ||
		!strings.Contains(out.String(), "AuditPruning=False/Held") {
		t.Errorf("exit %d:\n%s", code, out.String())
	}
	out.Reset()
	if code := statusCmd(context.Background(), []string{"--server", srv.URL, "core"}, &out, &errs); code != 0 ||
		!strings.Contains(out.String(), "Held     Info      A legal hold") {
		t.Errorf("core: exit %d:\n%s", code, out.String())
	}
	body = strings.Replace(body, `"severity":"Info"`, `"severity":"Warning"`, 1)
	if code := statusCmd(context.Background(), []string{"--server", srv.URL}, &out, &errs); code != 1 {
		t.Errorf("exit %d with a core warning", code)
	}
}
