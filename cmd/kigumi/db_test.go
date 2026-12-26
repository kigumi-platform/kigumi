package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakePlugin writes a plugin whose db command prints answer.
func fakePlugin(t *testing.T, dir, name, answer string, database bool) {
	t.Helper()
	os.MkdirAll(filepath.Join(dir, name), 0o755)
	os.WriteFile(filepath.Join(dir, name, name), []byte("#!/bin/sh\n[ \"$1\" = db ] && [ \"$3\" = --json ] || exit 3\n[ -n \"$KIGUMI_DATA_DIR\" ] || exit 4\n"+answer+"\n"), 0o755)
	m := "name: " + name + "\nversion: 1.0.0\n"
	if database {
		m += "database: true\n"
	}
	os.WriteFile(filepath.Join(dir, name, "plugin.yml"), []byte(m), 0o644)
}

func TestDB(t *testing.T) {
	t.Setenv("KIGUMI_DATABASE_ADMIN_URL", "")
	dir := t.TempDir()
	fakePlugin(t, dir, "tokens", `echo '{"engine":"sqlite","version":2,"latest":2,"state":"current"}'`, true)
	fakePlugin(t, dir, "inbox", `echo '{"engine":"sqlite","version":1,"latest":2,"state":"pending","message":"run kigumi db migrate"}'; exit 1`, true)
	fakePlugin(t, dir, "broken", `echo "first" >&2; echo "no such file" >&2; exit 1`, true)
	fakePlugin(t, dir, "plain", "", false)
	conf := filepath.Join(dir, "kigumi.yml")
	write := func(extra string) {
		t.Helper()
		s := "apiVersion: kigumi/v1\n" + extra + "plugins:\n"
		for _, n := range []string{"tokens", "inbox", "broken", "plain"} {
			s += "  - {name: " + n + ", run: ./" + n + "/" + n + "}\n"
		}
		os.WriteFile(conf, []byte(s+"  - {name: far, url: \"http://far:1\", token: t}\n"), 0o644)
	}
	write("")
	do := func(want int, args ...string) string {
		t.Helper()
		var out, errs bytes.Buffer
		if code := run(append([]string{"db"}, args...), &out, &errs); code != want {
			t.Errorf("%v: exit %d, want %d: %s%s", args, code, want, out.String(), errs.String())
		}
		return out.String() + errs.String()
	}
	out := do(1, "status", "-c", conf)
	for _, want := range []string{"tokens", "SQLite", "2 of 2", "pending", "no such file", "elsewhere"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "plain") {
		t.Errorf("a plugin without records is listed:\n%s", out)
	}
	do(0, "status", "-c", conf, "tokens", "inbox")
	do(1, "check", "-c", conf, "inbox")
	var js struct{ Plugins []dbAnswer }
	if err := json.Unmarshal([]byte(do(0, "check", "-c", conf, "--json", "tokens")), &js); err != nil || len(js.Plugins) != 1 || js.Plugins[0].Plugin != "tokens" {
		t.Errorf("%+v %v", js, err)
	}
	for args, want := range map[string]string{"plain": "keeps no records", "nobody": "no plugin nobody"} {
		if out := do(1, "status", "-c", conf, args); !strings.Contains(out, want) {
			t.Error(out)
		}
	}
	if out := do(1, "setup", "-c", conf); !strings.Contains(out, "SQLite") {
		t.Error(out)
	}
	os.WriteFile(filepath.Join(dir, "key"), []byte(strings.Repeat("k", 40)), 0o600)
	write("database: {url: \"postgres://127.0.0.1:1/kigumi\", keyFile: key}\n")
	if out := do(1, "setup", "-c", conf); !strings.Contains(out, "--admin-url-file") {
		t.Error(out)
	}
	t.Setenv("KIGUMI_DATABASE_ADMIN_URL", "postgres://adm:pw-word@127.0.0.1:1/kigumi")
	if out := do(1, "setup", "-c", conf); !strings.Contains(out, "can't connect") || strings.Contains(out, "pw-word") {
		t.Error(out)
	}
	do(2)
	do(2, "drop")
}
