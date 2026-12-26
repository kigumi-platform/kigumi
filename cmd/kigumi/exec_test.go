package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPluginsExec(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "users"), []byte("#!/bin/sh\necho \"$KIGUMI_PLUGIN_NAME $KIGUMI_DATA_DIR $EXTRA: $*\"\ncat\n[ \"$1\" != fail ] || exit 7\n"), 0o755)
	conf := filepath.Join(dir, "kigumi.yml")
	os.WriteFile(conf, []byte("apiVersion: kigumi/v1\nserver: {dataDir: "+dir+"/d}\nplugins:\n  - {name: people, run: ./users, env: {EXTRA: x}}\n  - {name: far, url: \"http://far:1\", token: t}\n"), 0o644)
	do := func(want int, args ...string) string {
		t.Helper()
		var out, errs bytes.Buffer
		if code := execCmd(context.Background(), args, strings.NewReader("typed\n"), &out, &errs); code != want {
			t.Errorf("%v: exit %d, want %d: %s%s", args, code, want, out.String(), errs.String())
		}
		return out.String() + errs.String()
	}
	// Flags after the plugin's name are its program's, -h and -c too.
	if out := do(0, "-c", conf, "people", "add", "alice", "-c", "x", "-h"); out != "people "+dir+"/d/people x: add alice -c x -h\ntyped\n" {
		t.Errorf("%q", out)
	}
	do(7, "--config="+conf, "people", "fail")
	if out := do(1, "-c", conf, "far", "add"); !strings.Contains(out, "runs elsewhere") {
		t.Errorf("%q", out)
	}
	if out := do(1, "-c", conf, "nobody", "add"); !strings.Contains(out, "no plugin nobody") {
		t.Errorf("%q", out)
	}
	do(2, "-c", conf, "people")
	do(2)
	if out := do(0, "-h"); !strings.Contains(out, "usage: kigumi plugins exec") {
		t.Errorf("%q", out)
	}
}
