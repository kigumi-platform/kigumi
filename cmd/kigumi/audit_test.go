package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/audit"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

func TestAuditVerify(t *testing.T) {
	dir := t.TempDir()
	l, err := audit.Open(audit.Options{Dir: dir, Instance: "kigumi-0", CheckpointEvery: 3})
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		err := l.Write(context.Background(), audit.Record{Type: "core.plugin.restart", Outcome: "success",
			Actor: specaudit.Actor{Type: "user", Sub: "user:default/alice"}, Resource: &specaudit.Resource{Type: "plugin", Name: "catalog"}})
		if err != nil {
			t.Fatal(err)
		}
	}
	l.Close()

	var stdout, stderr bytes.Buffer
	if code := run([]string{"audit", "verify", dir}, &stdout, &stderr); code != 0 || !strings.HasSuffix(stdout.String(), "ok\n") {
		t.Fatalf("exit %d: %s%s", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "core/kigumi-0: 8 events, seq 1 to 8, 3 checkpoints signed\n") {
		t.Errorf("report: %s", stdout.String())
	}

	// The config's audit.dir, without a path.
	cfg := filepath.Join(t.TempDir(), "kigumi.yml")
	os.WriteFile(cfg, []byte("apiVersion: kigumi/v1\naudit:\n  dir: "+dir+"\nplugins:\n  - name: echo\n    url: http://127.0.0.1:1\n    token: t\n"), 0o600)
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"audit", "verify", "-c", cfg, "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("with -c: exit %d: %s%s", code, stdout.String(), stderr.String())
	}
	var rep struct {
		OK     bool
		Chains map[string]struct{ Events, Checkpoints int }
	}
	if err := json.Unmarshal(stdout.Bytes(), &rep); err != nil || !rep.OK || rep.Chains["core/kigumi-0"].Events != 8 {
		t.Errorf("--json: %v %s", err, stdout.String())
	}

	// A changed event fails it.
	files, _ := audit.Files(dir)
	b, _ := os.ReadFile(files[0])
	os.WriteFile(files[0], bytes.Replace(b, []byte(`"catalog"`), []byte(`"ui-shell"`), 1), 0o600)
	stdout.Reset()
	if code := run([]string{"audit", "verify", dir}, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), "problem:") {
		t.Errorf("tampered: exit %d: %s", code, stdout.String())
	}

	// A file alone has no keys with it: --key gives them.
	os.WriteFile(files[0], b, 0o600)
	stdout.Reset()
	if code := run([]string{"audit", "verify", files[0]}, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), "not among the public keys") {
		t.Errorf("no key: exit %d: %s", code, stdout.String())
	}
	keys, _ := filepath.Glob(filepath.Join(dir, "keys", "*.pem"))
	stdout.Reset()
	if code := run([]string{"audit", "verify", "--key", keys[0], files[0]}, &stdout, &stderr); code != 0 {
		t.Errorf("--key: exit %d: %s", code, stdout.String())
	}
}

// A log missing its start fails as a whole (--whole, or the config's log)
// and passes as files given, such as an export of a time span.
func TestAuditVerifyWhole(t *testing.T) {
	dir := t.TempDir()
	l, err := audit.Open(audit.Options{Dir: dir, Instance: "kigumi-0", SegmentSize: 2048, CheckpointEvery: 3})
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		err := l.Write(context.Background(), audit.Record{Type: "core.plugin.restart", Outcome: "success",
			Actor: specaudit.Actor{Type: "user", Sub: "user:default/alice"}, Resource: &specaudit.Resource{Type: "plugin", Name: "catalog"}})
		if err != nil {
			t.Fatal(err)
		}
	}
	l.Close()
	files, _ := audit.Files(dir)
	os.Remove(files[0])

	var stdout, stderr bytes.Buffer
	if code := run([]string{"audit", "verify", dir}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "were not given") {
		t.Fatalf("as given: exit %d: %s%s", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	if code := run([]string{"audit", "verify", "--whole", dir}, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), "no core.audit.prune event") {
		t.Errorf("--whole: exit %d: %s", code, stdout.String())
	}
}
