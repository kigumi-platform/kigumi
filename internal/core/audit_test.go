package core

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/audit"
	"kigumi.sadman.xyz/kigumi/internal/config"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

// Each load of kigumi.yml is recorded with its hash and what changed since
// the last load: at first everything, then only what differs, a setting
// or plugin gone included.
func TestAuditConfigLoad(t *testing.T) {
	dir := t.TempDir()
	load := func(yml string) []any {
		t.Helper()
		cfg, err := config.Parse([]byte(yml), dir, func(string) (string, bool) { return "", false })
		if err != nil {
			t.Fatal(err)
		}
		cfg.Audit.Dir = dir
		l, err := audit.Open(audit.Options{Dir: dir, Instance: "test"})
		if err != nil {
			t.Fatal(err)
		}
		c := &Core{cfg: cfg, audit: l, logger: slog.New(slog.DiscardHandler)}
		if err := c.auditConfigLoad(); err != nil {
			t.Fatal(err)
		}
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		var last specaudit.Event
		files, _ := filepath.Glob(filepath.Join(l.Dir(), "*.jsonl"))
		for _, name := range files {
			f, _ := os.Open(name)
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				var e specaudit.Event
				if json.Unmarshal(sc.Bytes(), &e) == nil && e.Type == "core.config.load" {
					last = e
				}
			}
			f.Close()
		}
		if last.Data["configHash"] != cfg.Hash || last.Actor.Type != "system" {
			t.Fatalf("event %+v, want hash %s", last, cfg.Hash)
		}
		changed, _ := last.Data["changed"].([]any)
		// changes say the same, values left out: they may hold secrets.
		if len(last.Changes) != len(changed) || last.Activity != "update" {
			t.Errorf("changes %+v, activity %q; want one per changed %v", last.Changes, last.Activity, changed)
		}
		for i, c := range last.Changes {
			if c.Field != changed[i] || !c.Redacted || c.From != nil || c.To != nil {
				t.Errorf("change %+v", c)
			}
		}
		return changed
	}
	base := "apiVersion: kigumi/v1\nserver:\n  listen: \":8080\"\nplugins:\n  - name: a\n    url: http://a\n    tokenFile: t\n  - name: b\n    url: http://b\n    tokenFile: t\n"
	if got := load(base); !slices.Equal(got, []any{"apiVersion", "plugins.a", "plugins.b", "server"}) {
		t.Errorf("first load: changed %v", got)
	}
	if got := load(base); len(got) != 0 {
		t.Errorf("same again: changed %v", got)
	}
	next := "apiVersion: kigumi/v1\nserver:\n  listen: \":8080\"\nplugins:\n  - name: a\n    url: http://a2\n    tokenFile: t\n"
	if got := load(next); !slices.Equal(got, []any{"plugins.a", "plugins.b"}) {
		t.Errorf("a changed, b gone: changed %v", got)
	}
}

// sinkPlugin is a provider of audit-sink.v1 that keeps the batches core
// sends it, refusing calls not from core.
type sinkPlugin struct {
	*httptest.Server
	mu      sync.Mutex
	batches []audit.Batch
	callers []string
}

func newSinkPlugin(t *testing.T, name string) *sinkPlugin {
	t.Helper()
	s := &sinkPlugin{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/_kigumi/manifest":
			fmt.Fprint(w, manifestYAML(name, []string{"audit-sink.v1"}, nil, ""))
		case "/_kigumi/health":
		case "/_kigumi/config":
			w.WriteHeader(http.StatusNoContent)
		case auditSinkPath:
			var b audit.Batch
			if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			s.mu.Lock()
			s.batches = append(s.batches, b)
			s.callers = append(s.callers, r.Header.Get("X-Kigumi-Caller"))
			s.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *sinkPlugin) got() ([]audit.Batch, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.batches), slices.Clone(s.callers)
}

// Core sends its audit log to the sinks audit.sinks names, as itself, and
// nothing to a provider it does not name.
func TestAuditSinks(t *testing.T) {
	named, unnamed := newSinkPlugin(t, "sink-a"), newSinkPlugin(t, "sink-b")
	yml := guestPlugins(t) + "  - name: sink-a\n    url: " + named.URL + "\n    token: tok\n  - name: sink-b\n    url: " + unnamed.URL + "\n    token: tok\n" +
		"audit:\n  instance: test\n  sinks:\n    - plugin: sink-a\n"
	c := newCore(t, parseConfig(t, t.TempDir(), yml))
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if b, _ := named.got(); len(b) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the named sink got nothing")
		}
		time.Sleep(20 * time.Millisecond)
	}
	b, callers := named.got()
	first := b[0]
	if first.Instance != "test" || first.First != 1 || len(first.Events) == 0 || len(first.Keys) != 1 || callers[0] != "kigumi" {
		t.Errorf("batch %d-%d of %s, %d keys, caller %q", first.First, first.Last, first.Instance, len(first.Keys), callers[0])
	}
	var e specaudit.Event
	if err := json.Unmarshal(first.Events[0], &e); err != nil || e.Type != "core.audit.checkpoint" || e.Hash == "" {
		t.Errorf("first event %s: %v", first.Events[0], err)
	}
	if b, _ := unnamed.got(); len(b) > 0 {
		t.Errorf("a provider audit.sinks does not name got %d batches", len(b))
	}
	// Core stops its sinks last, once the audit log sent them the rest:
	// stopping the other plugins and the stop checkpoint.
	if err := c.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	b, _ = named.got()
	last := b[len(b)-1].Events
	if err := json.Unmarshal(last[len(last)-1], &e); err != nil || e.Type != "core.audit.checkpoint" || !strings.Contains(string(last[len(last)-1]), `"reason":"stop"`) {
		t.Errorf("last event sent %s: %v", last[len(last)-1], err)
	}
}

// A sink that does not provide audit-sink.v1 stops core from starting.
func TestAuditSinkNotAProvider(t *testing.T) {
	other := newFake(t, manifestYAML("other", nil, nil, ""), nil)
	yml := guestPlugins(t) + "  - name: other\n    url: " + other.URL + "\n    token: tok\n" + "audit:\n  sinks:\n    - plugin: other\n"
	c := newCore(t, parseConfig(t, t.TempDir(), yml))
	if err := c.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "other does not provide audit-sink.v1") {
		t.Fatalf("start: %v", err)
	}
}
