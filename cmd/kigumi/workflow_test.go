package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// kigumi workflow gate exits 0 to run, 3 to skip, and, when kigumi cannot
// answer, as --on-error says, after trying three times; a refusal that
// trying again cannot mend is tried once.
func TestWorkflowGate(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	t.Setenv("KIGUMI_SERVER", "")
	gateBackoff = time.Millisecond
	var answer atomic.Value
	var asked atomic.Int32
	var query atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		query.Store(r.URL.Path + "?" + r.URL.RawQuery)
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "bad request", 400)
			return
		}
		a := answer.Load().(string)
		if code, body, ok := strings.Cut(a, " "); ok && len(code) == 3 {
			var n int
			fmt.Sscan(code, &n)
			w.WriteHeader(n)
			a = body
		}
		fmt.Fprint(w, a)
	}))
	defer srv.Close()
	gate := func(args ...string) (int, string, string) {
		t.Helper()
		asked.Store(0)
		var out, errs bytes.Buffer
		code := workflowCmd(context.Background(), append([]string{"gate"}, args...), &out, &errs)
		return code, out.String(), errs.String()
	}
	base := []string{"default/receipts-backup", "--server", srv.URL}

	answer.Store(`{"allowed": true, "reason": "Allowed", "message": "Allowed by rolebinding/bots"}`)
	code, out, _ := gate(append(base, "--run", "receipts-backup~r1", "--on-error", "deny")...)
	if code != 0 || out != "kigumi gate: run: Allowed by rolebinding/bots\n" || query.Load() != "/api/workflows/workflows/default/receipts-backup/gate?run=receipts-backup~r1" {
		t.Errorf("allowed: %d %q %v", code, out, query.Load())
	}
	answer.Store(`{"allowed": false, "reason": "Suspended", "message": "Suspended in the Workflow: migration"}`)
	code, out, _ = gate(append(base, "--trigger", "schedule", "--entity", "component:default/receipts", "--label", "env=prod", "--on-error", "allow", "--mount", "/wf")...)
	if code != 3 || out != "kigumi gate: skip (Suspended): Suspended in the Workflow: migration\n" ||
		query.Load() != "/api/wf/workflows/default/receipts-backup/gate?entity=component%3Adefault%2Freceipts&label=env%3Dprod&trigger=schedule" {
		t.Errorf("suspended: %d %q %v", code, out, query.Load())
	}

	// kigumi down: tried three times, then --on-error.
	answer.Store(`503 {"error": {"code": "permission_unavailable", "message": "permissions cannot be checked"}}`)
	code, _, errs := gate(append(base, "--trigger", "schedule", "--on-error", "deny")...)
	if code != 1 || asked.Load() != 3 || !strings.Contains(errs, "--on-error is deny") || !strings.Contains(errs, "permissions cannot be checked") {
		t.Errorf("down, deny: %d, asked %d: %s", code, asked.Load(), errs)
	}
	code, out, errs = gate(append(base, "--trigger", "schedule", "--on-error", "allow")...)
	if code != 0 || out != "" || !strings.HasPrefix(errs, "kigumi gate: run: kigumi cannot answer, and --on-error is allow") {
		t.Errorf("down, allow: %d %q %s", code, out, errs)
	}
	// Refused: not tried again, and still --on-error.
	answer.Store(`403 {"error": {"code": "forbidden", "message": "you may not ask the gate of this workflow: it needs workflows.gate.use"}}`)
	if code, _, errs := gate(append(base, "--trigger", "schedule", "--on-error", "deny")...); code != 1 || asked.Load() != 1 || !strings.Contains(errs, "workflows.gate.use") {
		t.Errorf("refused: %d, asked %d: %s", code, asked.Load(), errs)
	}
	// An answer that does not say is not a yes.
	answer.Store(`{"reason": "Allowed"}`)
	if code, _, _ := gate(append(base, "--trigger", "schedule", "--on-error", "deny")...); code != 1 {
		t.Errorf("no allowed: %d", code)
	}
	// Where the secrets are goes to a file, for the run alone to read. A run
	// that can't be told doesn't go on, whatever --on-error says.
	file := filepath.Join(t.TempDir(), "secrets.json")
	withFile := append(base, "--trigger", "schedule", "--on-error", "allow", "--secrets-file", file)
	for _, bad := range []string{`503 {"error": {"code": "secrets_unavailable", "message": "try again"}}`, `{"allowed": true, "reason": "Allowed", "message": "ok"}`} {
		answer.Store(bad)
		if code, _, errs := gate(withFile...); code != 1 || !strings.Contains(errs, "needs its secrets") {
			t.Errorf("no locations: %d %s", code, errs)
		}
	}
	answer.Store(`{"allowed": false, "reason": "Denied", "message": "no"}`)
	if code, _, _ := gate(withFile...); code != gateSkipped {
		t.Errorf("denied: %d", code)
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("a file for a run that doesn't go on")
	}
	answer.Store(`{"allowed": true, "reason": "Allowed", "message": "ok", "secrets": {"git": {"type": "vault", "path": "teams/a"}}}`)
	if code, _, errs := gate(withFile...); code != 0 || !strings.Contains(query.Load().(string), "secrets=true") {
		t.Errorf("%d %s %v", code, errs, query.Load())
	}
	b, _ := os.ReadFile(file)
	if fi, err := os.Stat(file); err != nil || fi.Mode().Perm() != 0o600 || string(b) != `{"git": {"type": "vault", "path": "teams/a"}}`+"\n" {
		t.Errorf("%v %s", err, b)
	}
	// KIGUMI_SERVER when there is no --server.
	t.Setenv("KIGUMI_SERVER", srv.URL)
	answer.Store(`{"allowed": true, "reason": "Allowed", "message": "ok"}`)
	if code, _, errs := gate("default/receipts-backup", "--trigger", "schedule", "--on-error", "deny"); code != 0 {
		t.Errorf("KIGUMI_SERVER: %d %s", code, errs)
	}
}

// Rate limited: waits and asks again, and the second answer counts.
func TestWorkflowGateRateLimited(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	gateBackoff = time.Millisecond
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"error": {"code": "rate_limited", "message": "slow down"}}`)
			return
		}
		fmt.Fprint(w, `{"allowed": false, "reason": "Suspended", "message": "migration"}`)
	}))
	defer srv.Close()
	var out, errs bytes.Buffer
	code := workflowCmd(context.Background(), []string{"gate", "default/x", "--trigger", "schedule", "--on-error", "allow", "--server", srv.URL}, &out, &errs)
	if code != gateSkipped || asked.Load() != 2 {
		t.Errorf("%d, asked %d: %s%s", code, asked.Load(), out.String(), errs.String())
	}
}

// What kigumi workflow gate refuses before asking anything.
func TestWorkflowGateUsage(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	for name, args := range map[string][]string{
		"no on-error":   {"gate", "default/x", "--trigger", "schedule", "--server", "http://127.0.0.1:1"},
		"bad on-error":  {"gate", "default/x", "--trigger", "schedule", "--on-error", "maybe"},
		"no workflow":   {"gate", "--trigger", "schedule", "--on-error", "deny"},
		"bad workflow":  {"gate", "x", "--trigger", "schedule", "--on-error", "deny"},
		"neither":       {"gate", "default/x", "--on-error", "deny"},
		"both":          {"gate", "default/x", "--run", "a~b", "--trigger", "schedule", "--on-error", "deny"},
		"bad mount":     {"gate", "default/x", "--trigger", "schedule", "--on-error", "deny", "--mount", "wf"},
		"no subcommand": {},
		"extra":         {"gate", "default/x", "default/y", "--trigger", "schedule", "--on-error", "deny"},
	} {
		var out, errs bytes.Buffer
		if code := workflowCmd(context.Background(), args, &out, &errs); code != 2 {
			t.Errorf("%s: %d %s", name, code, errs.String())
		}
	}
	var out, errs bytes.Buffer
	if code := run([]string{"workflow", "--help"}, &out, &errs); code != 0 || !strings.Contains(out.String(), "--on-error has no default") {
		t.Errorf("help: %d %s", code, out.String())
	}
	// The Workflow after the flags too.
	if code := workflowCmd(context.Background(), []string{"gate", "--trigger", "schedule", "--on-error", "deny", "--server", "http://127.0.0.1:1", "--timeout", "10ms", "default/x"}, &out, &errs); code != 1 {
		t.Errorf("flags first: %d %s", code, errs.String())
	}
}

// The token may come from a file, as a mounted secret does; one that
// cannot be read is kigumi not answering.
func TestEnvTokenFile(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "")
	file := t.TempDir() + "/token"
	os.WriteFile(file, []byte(" from-file\n"), 0o600)
	t.Setenv("KIGUMI_API_TOKEN_FILE", file)
	if tok, err := envToken(); tok != "from-file" || err != nil || !envTokenSet() {
		t.Errorf("file: %q %v", tok, err)
	}
	t.Setenv("KIGUMI_API_TOKEN", "from-env")
	if tok, _ := envToken(); tok != "from-env" {
		t.Errorf("env first: %q", tok)
	}
	t.Setenv("KIGUMI_API_TOKEN", "")
	os.WriteFile(file, []byte("\n"), 0o600)
	if _, err := envToken(); err == nil || !strings.Contains(err.Error(), "is empty") {
		t.Errorf("empty: %v", err)
	}
	t.Setenv("KIGUMI_API_TOKEN_FILE", file+".missing")
	if _, err := envToken(); err == nil {
		t.Error("missing file: no error")
	}
	var out, errs bytes.Buffer
	if code := workflowCmd(context.Background(), []string{"gate", "default/x", "--trigger", "schedule", "--on-error", "allow", "--server", "http://127.0.0.1:1"}, &out, &errs); code != 0 || !strings.Contains(errs.String(), "KIGUMI_API_TOKEN_FILE") {
		t.Errorf("unreadable, allow: %d %s", code, errs.String())
	}
	t.Setenv("KIGUMI_API_TOKEN_FILE", "")
	if tok, err := envToken(); tok != "" || err != nil || envTokenSet() {
		t.Errorf("neither: %q %v", tok, err)
	}
}

// kigumi workflow triggers shows waiting approvals, then the decisions;
// approve and refuse send the decision.
func TestWorkflowTriggers(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	var posted atomic.Value
	posted.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/workflows/workflows/default/build/triggers/approvals":
			fmt.Fprint(w, `{"items": [{"id": "0123456789abcdef", "kind": "fork", "type": "pullRequest", "canApprove": true, "trigger": "pr", "pullRequest": 9, "ref": "main", "sha": "def4560aaaaaaaaa", "actor": "mallory"}], "canApprove": true}`)
		case r.Method == "GET" && r.URL.Path == "/api/workflows/workflows/default/build/triggers/activity":
			fmt.Fprint(w, `{"items": [{"time": "2026-12-22T00:00:00Z", "trigger": "pr", "type": "pullRequest", "pullRequest": 9, "ref": "main", "sha": "def4560", "result": "waiting", "reason": "ForkNeedsApproval", "message": "Waits"}]}`)
		case r.Method == "POST" && r.URL.Path == "/api/workflows/workflows/default/build/triggers/approvals/0123456789abcdef":
			b, _ := io.ReadAll(r.Body)
			posted.Store(string(b))
			fmt.Fprint(w, `{"id": "0123456789abcdef", "decision": "refused"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	run := func(args ...string) (int, string, string) {
		var out, errs bytes.Buffer
		code := workflowCmd(context.Background(), args, &out, &errs)
		return code, out.String(), errs.String()
	}
	code, out, errs := run("triggers", "default/build", "--server", srv.URL)
	if code != 0 || !strings.Contains(out, "WAITING  0123456789abcdef  pull request #9 from a fork into main, commit def4560aaaaa, pushed by mallory (trigger pr)") || !strings.Contains(out, "kigumi workflow approve default/build <id>") ||
		!strings.Contains(out, "WAITING  pr: pull request #9 into main def4560 — Waits") {
		t.Errorf("triggers: %d %q %s", code, out, errs)
	}
	code, out, errs = run("refuse", "default/build", "0123456789abcdef", "--reason", "unknown", "--server", srv.URL)
	if code != 0 || !strings.HasPrefix(out, "Refused") || posted.Load() != `{"approve":false,"reason":"unknown"}` {
		t.Errorf("refuse: %d %q %s %v", code, out, errs, posted.Load())
	}
	for _, args := range [][]string{{"approve", "default/build", "nope"}, {"approve", "build", "0123456789abcdef"}, {"triggers", "default/build", "--limit", "0"}} {
		if code, _, _ := run(append(args, "--server", srv.URL)...); code != 2 {
			t.Errorf("%v: %d", args, code)
		}
	}
}

// kigumi workflow waiting lists the runs waiting for approval; run approve
// and reject decide one, the step found when the run waits at only one.
func TestWorkflowWaits(t *testing.T) {
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	var posted atomic.Value
	posted.Store("")
	const waiting = `{"engine": "workflow-dagu", "id": "deploy~r1", "status": "waiting", "waits": [{"step": "review", "prompt": "Deploy 1.5.0?", "canDecide": true, "inputs": [{"name": "ticket", "required": true}]}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/workflows/runs":
			if q := r.URL.Query(); q.Get("entity") != "workflow:default/build" || q.Get("status") != "waiting" {
				t.Errorf("listed %s", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"items": [`+waiting+`]}`)
		case r.Method == "GET" && r.URL.Path == "/api/workflows/runs/workflow-dagu/deploy~r1":
			fmt.Fprint(w, waiting)
		case r.Method == "GET" && r.URL.Path == "/api/workflows/runs/workflow-dagu/two":
			fmt.Fprint(w, `{"status": "waiting", "waits": [{"step": "a"}, {"step": "b"}]}`)
		case r.Method == "GET" && r.URL.Path == "/api/workflows/runs/workflow-dagu/done":
			fmt.Fprint(w, `{"status": "succeeded"}`)
		case r.Method == "POST" && r.URL.Path == "/api/workflows/runs/workflow-dagu/deploy~r1/waits/review":
			b, _ := io.ReadAll(r.Body)
			posted.Store(string(b))
			fmt.Fprint(w, `{"status": "running"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	run := func(args ...string) (int, string, string) {
		var out, errs bytes.Buffer
		code := workflowCmd(context.Background(), append(args, "--server", srv.URL), &out, &errs)
		return code, out.String(), errs.String()
	}
	code, out, errs := run("waiting", "default/build")
	if code != 0 || !strings.Contains(out, "workflow-dagu/deploy~r1  review  Deploy 1.5.0?  ticket (required)  yes") {
		t.Errorf("waiting: %d %q %s", code, out, errs)
	}
	code, out, errs = run("run", "approve", "default/build", "workflow-dagu/deploy~r1", "--input", "ticket=CHG-42", "--reason", "ok")
	if code != 0 || !strings.HasPrefix(out, "Approved review") ||
		posted.Load() != `{"decision":"approve","entity":"workflow:default/build","inputs":{"ticket":"CHG-42"},"reason":"ok"}` {
		t.Errorf("approve: %d %q %s %v", code, out, errs, posted.Load())
	}
	code, out, _ = run("run", "reject", "default/build", "workflow-dagu/deploy~r1", "--step", "review")
	if code != 0 || !strings.HasPrefix(out, "Rejected review") || posted.Load() != `{"decision":"reject","entity":"workflow:default/build"}` {
		t.Errorf("reject: %d %q %v", code, out, posted.Load())
	}
	if code, _, errs := run("run", "approve", "default/build", "workflow-dagu/two"); code != 2 || !strings.Contains(errs, "waits at a, b: give --step") {
		t.Errorf("two waits: %d %s", code, errs)
	}
	if code, _, errs := run("run", "approve", "default/build", "workflow-dagu/done"); code != 1 || !strings.Contains(errs, "isn't waiting") {
		t.Errorf("not waiting: %d %s", code, errs)
	}
	for _, args := range [][]string{
		{"run", "approve", "default/build", "nope"},
		{"run", "approve", "build", "workflow-dagu/deploy~r1"},
		{"run", "approve", "default/build", "workflow-dagu/deploy~r1", "--input", "ticket"},
		{"run", "reject", "default/build", "workflow-dagu/deploy~r1", "--input", "ticket=x"},
		{"run", "stop", "default/build", "workflow-dagu/deploy~r1"},
		{"waiting"},
	} {
		if code, _, _ := run(args...); code != 2 {
			t.Errorf("%v: %d", args, code)
		}
	}
}
