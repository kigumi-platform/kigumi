package core

import (
	"bufio"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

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
