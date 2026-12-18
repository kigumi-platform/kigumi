package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAuditPlugin answers the audit plugin's API under /api/audit with
// events seq 1..n, newest first, as the plugin pages them.
type fakeAuditPlugin struct {
	mu      sync.Mutex
	n       int
	scope   string
	queries []string
	bodies  []string
}

func (f *fakeAuditPlugin) event(seq int) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"type":"core.session.signin","time":"2026-12-01T10:00:%02dZ","outcome":"success","actor":{"type":"user","sub":"user:default/alice\nx"},"resource":{"type":"entity","kind":"Component","namespace":"default","name":"payments"},"emitter":{"name":"core","instance":"k0","seq":%d}}`, seq%60, seq))
}

func (f *fakeAuditPlugin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer tok" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	f.queries = append(f.queries, r.URL.Path+"?"+r.URL.RawQuery)
	q := r.URL.Query()
	switch r.URL.Path {
	case "/api/audit/events":
		limit, _ := strconv.Atoi(q.Get("limit"))
		var seqs []int
		if q.Has("after") {
			after, _ := strconv.Atoi(q.Get("after"))
			for s := after + 1; s <= f.n && len(seqs) < limit; s++ {
				seqs = append(seqs, s)
			}
		} else {
			top := f.n
			if b := q.Get("before"); b != "" {
				top, _ = strconv.Atoi(b)
				top--
			}
			for s := top; s >= 1 && len(seqs) < limit; s-- {
				seqs = append(seqs, s)
			}
		}
		items := []map[string]any{}
		for _, s := range seqs {
			items = append(items, map[string]any{"instance": "k0", "seq": s, "event": f.event(s), "chain": map[string]any{"ok": s != 2, "problem": "was changed", "signed": s < 3}})
		}
		ans := map[string]any{"scope": f.scope, "items": items, "last": f.n}
		if q.Has("after") && len(seqs) > 0 {
			ans["last"] = seqs[len(seqs)-1]
		}
		if !q.Has("after") && len(seqs) > 0 && seqs[len(seqs)-1] > 1 {
			ans["next"] = strconv.Itoa(seqs[len(seqs)-1])
		}
		json.NewEncoder(w).Encode(ans)
	case "/_kigumi/audit/holds":
		if r.Method == http.MethodPost {
			raw, _ := io.ReadAll(r.Body)
			f.bodies = append(f.bodies, string(raw))
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"id":"hold-1","created":"2026-12-01T10:00:00Z","createdBy":"user:default/alice","reason":"Case 7","actor":"user:default/bob","type":"core.*"}`))
			return
		}
		w.Write([]byte(`{"manage":true,"items":[
			{"id":"hold-1","created":"2026-12-01T10:00:00Z","createdBy":"user:default/alice","reason":"Case 7","actor":"user:default/bob","reviewBy":"2026-01-01T00:00:00Z"},
			{"id":"hold-0","created":"2026-11-01T10:00:00Z","createdBy":"user:default/alice","reason":"Old\ncase","released":"2026-11-02T10:00:00Z","releasedBy":"user:default/alice","releaseReason":"Done"}]}`))
	case "/_kigumi/audit/holds/hold-1/release":
		raw, _ := io.ReadAll(r.Body)
		f.bodies = append(f.bodies, string(raw))
		w.Write([]byte(`{"id":"hold-1","created":"2026-12-01T10:00:00Z","createdBy":"user:default/alice","reason":"Case 7","released":"2026-12-02T10:00:00Z"}`))
	case "/_kigumi/audit/holds/nope/release":
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":{"code":"not_found","message":"no active hold nope"}}`))
	case "/api/audit/restrictions":
		if r.Method == http.MethodPost {
			raw, _ := io.ReadAll(r.Body)
			f.bodies = append(f.bodies, string(raw))
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"id":"restriction-1","subject":"user:default/bob","pseudonym":"pseudo:0123456789abcdef","cutoff":"2026-12-01T10:00:00Z","reason":"DSR-42","created":"2026-12-01T10:00:00Z","createdBy":"user:default/alice"}`))
			return
		}
		w.Write([]byte(`{"items":[
			{"id":"restriction-1","subject":"user:default/bob","pseudonym":"pseudo:0123456789abcdef","cutoff":"2026-12-01T10:00:00Z","reason":"DSR-42","created":"2026-12-01T10:00:00Z","createdBy":"user:default/alice"},
			{"id":"restriction-0","subject":"user:default/carol","pseudonym":"pseudo:fedcba9876543210","cutoff":"2026-11-01T10:00:00Z","reason":"DSR-7","created":"2026-11-01T10:00:00Z","createdBy":"user:default/alice","lifted":"2026-11-02T10:00:00Z","liftedBy":"user:default/alice","liftReason":"Withdrawn"}]}`))
	case "/api/audit/restrictions/preview":
		fmt.Fprintf(w, `{"subject":%q,"pseudonym":"pseudo:0123456789abcdef","cutoff":"2026-12-01T10:00:00Z","did":3,"about":1}`, q.Get("subject"))
	case "/api/audit/restrictions/restriction-1/lift":
		raw, _ := io.ReadAll(r.Body)
		f.bodies = append(f.bodies, string(raw))
		w.Write([]byte(`{"id":"restriction-1","subject":"user:default/bob","pseudonym":"pseudo:0123456789abcdef","cutoff":"2026-12-01T10:00:00Z","reason":"DSR-42","created":"2026-12-01T10:00:00Z","createdBy":"user:default/alice","lifted":"2026-12-02T10:00:00Z"}`))
	case "/api/audit/export":
		fmt.Fprintf(w, "%s\n", f.event(1))
	case "/api/audit/bundle":
		if q.Get("since") == "" {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error":{"code":"bad_request","message":"give from and to"}}`))
			return
		}
		w.Write([]byte("tarball"))
	default:
		http.NotFound(w, r)
	}
}

func auditServer(t *testing.T, f *fakeAuditPlugin) {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	t.Setenv("KIGUMI_SERVER", srv.URL)
	t.Setenv("KIGUMI_API_TOKEN", "tok")
}

func TestAuditQuery(t *testing.T) {
	f := &fakeAuditPlugin{n: 7, scope: "all"}
	auditServer(t, f)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"audit", "query", "--type", "core.session.*", "--type", "x.y", "--actor", "user:default/bob", "--limit", "5",
		"--activity", "delete", "--owner", "group:default/platform", "--correlation", "run-7"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	// A header and 5 rows, each on one line though the actor holds a
	// newline; the second page asked for what was left.
	if len(lines) != 6 || !strings.HasPrefix(lines[0], "TIME") || !strings.Contains(lines[1], "component:default/payments") ||
		!strings.Contains(lines[1], "user:default/alice x") || !strings.Contains(lines[1], "not signed yet") {
		t.Fatalf("%q", stdout.String())
	}
	if !strings.Contains(f.queries[0], "type=core.session.%2A%2Cx.y") || !strings.Contains(f.queries[0], "actor=user%3Adefault%2Fbob") ||
		!strings.Contains(f.queries[0], "activity=delete") || !strings.Contains(f.queries[0], "owner=group%3Adefault%2Fplatform") ||
		!strings.Contains(f.queries[0], "correlation=run-7") {
		t.Errorf("query %v", f.queries)
	}

	stdout.Reset()
	f.queries = nil
	run([]string{"audit", "query", "--json", "--limit", "3"}, &stdout, &stderr)
	if lines := strings.Split(strings.TrimSpace(stdout.String()), "\n"); len(lines) != 3 || lines[0] != string(f.event(7)) {
		t.Errorf("json %q", stdout.String())
	}
	if len(f.queries) != 1 || !strings.Contains(f.queries[0], "limit=3") {
		t.Errorf("queries %v", f.queries)
	}

	// Without audit.event.read it says so.
	f.scope = "own"
	stderr.Reset()
	run([]string{"audit", "query"}, &stdout, &stderr)
	if !strings.Contains(stderr.String(), "audit.event.read") {
		t.Errorf("stderr %q", stderr.String())
	}
	for _, args := range [][]string{{"audit", "query", "--limit", "0"}, {"audit", "query", "extra"}, {"audit", "query", "--mount", "audit"}, {"audit"}, {"audit", "bogus"}} {
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
	t.Setenv("KIGUMI_API_TOKEN", "wrong")
	stderr.Reset()
	if code := run([]string{"audit", "query"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "kigumi auth login") {
		t.Errorf("unauthorized: %d %s", code, stderr.String())
	}
	t.Setenv("KIGUMI_API_TOKEN", "tok")
	stderr.Reset()
	if code := run([]string{"audit", "query", "--mount", "/elsewhere"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "--mount") {
		t.Errorf("no plugin: %d %s", code, stderr.String())
	}
}

func TestAuditTail(t *testing.T) {
	f := &fakeAuditPlugin{n: 3, scope: "all"}
	auditServer(t, f)
	defer func(d time.Duration) { auditTailEvery = d }(auditTailEvery)
	auditTailEvery = 10 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	var stdout, stderr syncBuffer
	done := make(chan int)
	go func() { done <- auditCmd(ctx, []string{"tail", "--json"}, &stdout, &stderr) }()
	// What was stored before the tail began is not shown; what comes after
	// is, oldest first.
	time.Sleep(50 * time.Millisecond)
	f.mu.Lock()
	f.n = 5
	f.mu.Unlock()
	deadline := time.Now().Add(5 * time.Second)
	for strings.Count(stdout.String(), "\n") < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if code := <-done; code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if want := string(f.event(4)) + "\n" + string(f.event(5)) + "\n"; stdout.String() != want {
		t.Errorf("%q, want %q", stdout.String(), want)
	}
}

// syncBuffer is a bytes.Buffer safe to read while a goroutine writes it.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestAuditExport(t *testing.T) {
	f := &fakeAuditPlugin{n: 3, scope: "all"}
	auditServer(t, f)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"audit", "export", "--type", "core.*"}, &stdout, &stderr); code != 0 || stdout.String() != string(f.event(1))+"\n" {
		t.Fatalf("exit %d: %q %s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(f.queries[0], "format=jsonl") {
		t.Errorf("%v", f.queries)
	}
	out := filepath.Join(t.TempDir(), "b.tar.gz")
	if code := run([]string{"audit", "export", "--bundle", "--since", "24h", "-o", out}, &stdout, &stderr); code != 0 {
		t.Fatalf("bundle: exit %d: %s", code, stderr.String())
	}
	if b, _ := os.ReadFile(out); string(b) != "tarball" {
		t.Errorf("bundle %q", b)
	}
	// A refused bundle leaves no file.
	out2 := filepath.Join(t.TempDir(), "c.tar.gz")
	stderr.Reset()
	if code := run([]string{"audit", "export", "--bundle", "--from", "2026-12-01T00:00:00Z", "-o", out2}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "give from and to") {
		t.Errorf("refused: %d %s", code, stderr.String())
	}
	if entries, _ := os.ReadDir(filepath.Dir(out2)); len(entries) != 0 {
		t.Errorf("left %v", entries)
	}
	for _, args := range [][]string{{"audit", "export", "--bundle", "--since", "1h"}, {"audit", "export", "--bundle", "--type", "x", "-o", out}} {
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

func TestAuditHold(t *testing.T) {
	f := &fakeAuditPlugin{}
	auditServer(t, f)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"audit", "hold", "list"}, &stdout, &stderr); code != 0 {
		t.Fatalf("list: %d %s", code, stderr.String())
	}
	if out := stdout.String(); !strings.Contains(out, "hold-1") || !strings.Contains(out, "actor=user:default/bob") ||
		!strings.Contains(out, "review overdue") || strings.Contains(out, "hold-0") {
		t.Errorf("list %q", out)
	}
	stdout.Reset()
	run([]string{"audit", "hold", "list", "--all"}, &stdout, &stderr)
	if out := stdout.String(); !strings.Contains(out, "hold-0") || !strings.Contains(out, "Old case") || !strings.Contains(out, "released 2026-11-02") {
		t.Errorf("list --all %q", out)
	}

	stdout.Reset()
	if code := run([]string{"audit", "hold", "create", "--reason", "Case 7", "--actor", "user:default/bob", "--type", "core.*", "--review-by", "2027-01-31"}, &stdout, &stderr); code != 0 {
		t.Fatalf("create: %d %s", code, stderr.String())
	}
	var body map[string]string
	json.Unmarshal([]byte(f.bodies[0]), &body)
	if body["reason"] != "Case 7" || body["actor"] != "user:default/bob" || body["type"] != "core.*" || body["reviewBy"] != "2027-01-31" || len(body) != 4 {
		t.Errorf("body %v", body)
	}
	if !strings.Contains(stdout.String(), "placed hold-1: keeps actor=user:default/bob type=core.*") {
		t.Errorf("create %q", stdout.String())
	}

	stdout.Reset()
	if code := run([]string{"audit", "hold", "release", "hold-1", "--reason", "Settled"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "released hold-1") || f.bodies[1] != `{"reason":"Settled"}` {
		t.Errorf("release: %d %q %v", code, stdout.String(), f.bodies)
	}
	stderr.Reset()
	if code := run([]string{"audit", "hold", "release", "nope", "--reason", "x"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "no active hold") {
		t.Errorf("unknown: %d %s", code, stderr.String())
	}
	for _, args := range [][]string{
		{"audit", "hold"}, {"audit", "hold", "bogus"}, {"audit", "hold", "create"}, {"audit", "hold", "release", "--reason", "x"},
		{"audit", "hold", "release", "hold-1"}, {"audit", "hold", "list", "--reason", "x"}, {"audit", "hold", "create", "--reason", "x", "--all"},
		{"audit", "hold", "release", "hold-1", "--reason", "x", "--actor", "y"},
	} {
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

func TestAuditRestriction(t *testing.T) {
	f := &fakeAuditPlugin{}
	auditServer(t, f)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"audit", "restriction", "list"}, &stdout, &stderr); code != 0 {
		t.Fatalf("list: %d %s", code, stderr.String())
	}
	if out := stdout.String(); !strings.Contains(out, "restriction-1") || !strings.Contains(out, "pseudo:0123456789abcdef") || strings.Contains(out, "restriction-0") {
		t.Errorf("list %q", out)
	}
	stdout.Reset()
	run([]string{"audit", "restriction", "list", "--all"}, &stdout, &stderr)
	if out := stdout.String(); !strings.Contains(out, "restriction-0") || !strings.Contains(out, "lifted 2026-11-02") {
		t.Errorf("list --all %q", out)
	}

	stdout.Reset()
	if code := run([]string{"audit", "restriction", "create", "user:default/bob", "--reason", "DSR-42", "--cutoff", "2026-12-01"}, &stdout, &stderr); code != 0 {
		t.Fatalf("create: %d %s", code, stderr.String())
	}
	var body map[string]string
	json.Unmarshal([]byte(f.bodies[0]), &body)
	if body["subject"] != "user:default/bob" || body["confirm"] != "user:default/bob" || body["reason"] != "DSR-42" || body["cutoff"] != "2026-12-01" {
		t.Errorf("body %v", body)
	}
	if !strings.Contains(stdout.String(), "3 events they did and 1 about them") {
		t.Errorf("create %q", stdout.String())
	}
	stdout.Reset()
	if code := run([]string{"audit", "restriction", "lift", "restriction-1", "--reason", "Withdrawn"}, &stdout, &stderr); code != 0 || f.bodies[1] != `{"reason":"Withdrawn"}` {
		t.Errorf("lift: %d %q %v", code, stdout.String(), f.bodies)
	}
	for _, args := range [][]string{
		{"audit", "restriction"}, {"audit", "restriction", "bogus"}, {"audit", "restriction", "create", "--reason", "x"},
		{"audit", "restriction", "create", "user:default/bob"}, {"audit", "restriction", "lift", "restriction-1"},
		{"audit", "restriction", "list", "--reason", "x"}, {"audit", "restriction", "lift", "restriction-1", "--reason", "x", "--cutoff", "2026-01-01"},
	} {
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
	}

	// What you did yourself.
	f.queries = nil
	if code := run([]string{"audit", "export", "--mine"}, &stdout, &stderr); code != 0 || !strings.Contains(f.queries[0], "mine=true") {
		t.Errorf("export --mine: %d %v", code, f.queries)
	}
	if code := run([]string{"audit", "export", "--mine", "--bundle", "-o", "x"}, &stdout, &stderr); code != 2 {
		t.Errorf("--mine --bundle: %d", code)
	}
}
