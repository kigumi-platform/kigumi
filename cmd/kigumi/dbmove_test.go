package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/audit"
)

// movingPlugin writes a plugin that keeps its records in a file: records.db
// in its data directory, or records.pg there with a database URL.
func movingPlugin(t *testing.T, dir, name string) {
	t.Helper()
	fakePlugin(t, dir, name, "", true)
	os.WriteFile(filepath.Join(dir, name, name), []byte(`#!/bin/sh
f="$KIGUMI_DATA_DIR/records.db"; e=sqlite
[ -z "$KIGUMI_DATABASE_URL" ] || { f="$KIGUMI_DATA_DIR/records.pg"; e=postgres; }
say() { echo "{\"engine\":\"$e\",\"version\":1,\"latest\":1,\"state\":\"$1\",\"records\":${2:-0},\"message\":\"$3\"}"; }
case "$2" in
status) say current ;;
export)
	[ -f "$f" ] || { say empty >&2; exit 0; }
	[ ! -f "$KIGUMI_DATA_DIR/broken" ] || { echo half; say failed 0 "it is broken" >&2; exit 1; }
	cat "$f"; say exported "$(wc -l <"$f")" >&2 ;;
import)
	[ "$4" = --replace ] || [ ! -f "$f" ] || { say failed 0 "it has records"; exit 1; }
	cat >"$f.new"; mv "$f.new" "$f"; say imported "$(wc -l <"$f")" ;;
esac
`), 0o755)
}

type moving struct {
	t         *testing.T
	dir, conf string
}

func newMoving(t *testing.T, extra string) *moving {
	m := &moving{t: t, dir: t.TempDir()}
	m.conf = filepath.Join(m.dir, "kigumi.yml")
	s := "apiVersion: kigumi/v1\naudit: {instance: here}\n" + extra + "plugins:\n"
	for _, n := range []string{"tokens", "inbox", "unused"} {
		movingPlugin(t, m.dir, n)
		s += "  - {name: " + n + ", run: ./" + n + "/" + n + "}\n"
	}
	os.WriteFile(m.conf, []byte(s+"  - {name: far, url: \"http://far:1\", token: t}\n"), 0o644)
	os.WriteFile(filepath.Join(m.dir, "key"), []byte(strings.Repeat("k", 40)), 0o600)
	m.put("tokens", "records.db", "a\nb\n")
	m.put("inbox", "records.db", "c\n")
	return m
}

func (m *moving) file(plugin, name string) string { return filepath.Join(m.dir, "data", plugin, name) }

func (m *moving) put(plugin, name, body string) {
	os.MkdirAll(filepath.Join(m.dir, "data", plugin), 0o700)
	os.WriteFile(m.file(plugin, name), []byte(body), 0o600)
}

func (m *moving) want(plugin, name, body string) {
	m.t.Helper()
	if b, _ := os.ReadFile(m.file(plugin, name)); string(b) != body {
		m.t.Errorf("%s of %s has %q, want %q", name, plugin, b, body)
	}
}

func (m *moving) do(want int, args ...string) string {
	m.t.Helper()
	var out, errs bytes.Buffer
	if code := run(append([]string{"db", args[0], "-c", m.conf}, args[1:]...), &out, &errs); code != want {
		m.t.Errorf("%v: exit %d, want %d: %s%s", args, code, want, out.String(), errs.String())
	}
	return out.String() + errs.String()
}

func TestDBExportImport(t *testing.T) {
	m := newMoving(t, "")
	file := filepath.Join(m.dir, "x.zip")
	if out := m.do(1, "export"); !strings.Contains(out, "-o") {
		t.Error(out)
	}
	out := m.do(0, "export", "-o", file)
	for _, want := range []string{"exported", "elsewhere", "empty", "password hashes"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if st, err := os.Stat(file); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", st, err)
	}
	if out := m.do(1, "export", "-o", file); !strings.Contains(out, "exists already") {
		t.Error(out)
	}

	// Records are there: nothing changes without --replace, in any place.
	m.put("tokens", "records.db", "changed\n")
	if out := m.do(1, "import", file); !strings.Contains(out, "it has records") {
		t.Error(out)
	}
	m.want("tokens", "records.db", "changed\n")
	m.do(0, "import", file, "tokens", "--replace")
	m.want("tokens", "records.db", "a\nb\n")
	os.Remove(m.file("inbox", "records.db"))
	if out := m.do(1, "import", file); !strings.Contains(out, "name only: tokens") {
		t.Error(out)
	}
	m.want("inbox", "records.db", "c\n")
	if out := m.do(1, "import", file, "unused"); !strings.Contains(out, "no records of unused") {
		t.Error(out)
	}

	// A plugin that fails leaves no file.
	m.put("inbox", "broken", "")
	other := filepath.Join(m.dir, "y.zip")
	if out := m.do(1, "export", "-o", other); !strings.Contains(out, "it is broken") || !strings.Contains(out, "nothing was exported") {
		t.Error(out)
	}
	if left, _ := filepath.Glob(filepath.Join(m.dir, "*y.zip*")); len(left) > 0 {
		t.Error(left)
	}
	if left, _ := filepath.Glob(filepath.Join(m.dir, ".*zip*")); len(left) > 0 {
		t.Error(left)
	}
	m.do(0, "export", "-o", other, "tokens")

	// To stdout, the report beside it.
	var stdout, stderr bytes.Buffer
	if code := run([]string{"db", "export", "-c", m.conf, "-o", "-", "tokens"}, &stdout, &stderr); code != 0 || !strings.Contains(stderr.String(), "exported") {
		t.Errorf("%d %s", code, stderr.String())
	}
	if _, err := zip.NewReader(bytes.NewReader(stdout.Bytes()), int64(stdout.Len())); err != nil {
		t.Error(err)
	}
}

func TestDBImportChecksFirst(t *testing.T) {
	m := newMoving(t, "")
	file := filepath.Join(m.dir, "x.zip")
	m.do(0, "export", "-o", file)
	z, err := zip.OpenReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	// The same with one plugin's records changed, whole as a zip file.
	bad := filepath.Join(m.dir, "bad.zip")
	f, _ := os.Create(bad)
	w := zip.NewWriter(f)
	for _, e := range z.File {
		in, _ := e.Open()
		b, _ := io.ReadAll(in)
		if e.Name == "inbox.jsonl" {
			b = []byte("d\n")
		}
		o, _ := w.Create(e.Name)
		o.Write(b)
	}
	w.Close()
	f.Close()
	b, _ := os.ReadFile(file)
	os.WriteFile(filepath.Join(m.dir, "cut.zip"), b[:len(b)/2], 0o600)
	m.put("tokens", "records.db", "now\n")
	for name, want := range map[string]string{"bad.zip": "records of inbox are damaged", "cut.zip": "cut off", "kigumi.yml": "not an export", "none.zip": "no such file"} {
		if out := m.do(1, "import", filepath.Join(m.dir, name), "--replace"); !strings.Contains(out, want) {
			t.Errorf("%s: %s", name, out)
		}
	}
	m.want("tokens", "records.db", "now\n")
}

func TestDBCopy(t *testing.T) {
	m := newMoving(t, "")
	if out := m.do(1, "copy"); !strings.Contains(out, "no database setting") {
		t.Error(out)
	}
	m = newMoving(t, "database: {url: \"postgres://127.0.0.1:1/kigumi\", keyFile: key}\n")
	m.put("inbox", "broken", "")
	if out := m.do(1, "copy"); !strings.Contains(out, "it is broken") || !strings.Contains(out, "name only: inbox") || !strings.Contains(out, "copied") {
		t.Error(out)
	}
	m.want("tokens", "records.pg", "a\nb\n")
	m.want("tokens", "records.db", "a\nb\n")
	m.put("tokens", "records.pg", "newer\n")
	m.do(1, "copy", "--to", "sqlite", "tokens")
	m.do(0, "copy", "--to", "sqlite", "--replace", "tokens")
	m.want("tokens", "records.db", "newer\n")
	m.do(1, "copy", "--to", "mysql")
}

func TestDBAudited(t *testing.T) {
	m := newMoving(t, "")
	file := filepath.Join(m.dir, "x.zip")
	m.do(0, "status")
	dir := filepath.Join(m.dir, "data", "audit")
	if _, err := os.Stat(filepath.Join(dir, "here", "commands")); err == nil {
		t.Error("status is recorded")
	}
	m.do(0, "export", "-o", file)
	m.do(1, "import", file, "tokens")
	m.do(0, "import", file, "tokens", "--replace")
	l, err := audit.Open(audit.Options{Dir: dir, Instance: "here"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var got []string
	take := func() {
		t.Helper()
		if err := audit.TakeCommands(dir, "here", func(r audit.Record) error {
			if r.Data["osUser"] == "" || r.Data["at"] == "" {
				t.Errorf("%+v", r)
			}
			b, _ := json.Marshal(r.Data["records"])
			got = append(got, r.Type+" "+r.Resource.Name+" "+r.Outcome+" "+string(b))
			return l.Write(t.Context(), r) // it fits its type
		}); err != nil {
			t.Error(err)
		}
	}
	take()
	take() // once each
	want := "core.database.export tokens success 2, core.database.export inbox success 1, core.database.import tokens failure null, core.database.import tokens success 2"
	if s := strings.Join(got, ", "); s != want {
		t.Errorf("got  %s\nwant %s", s, want)
	}

	// A log that can't be written to stops the command, unless it may go on.
	os.RemoveAll(filepath.Join(dir, "here", "commands"))
	os.WriteFile(filepath.Join(dir, "here", "commands"), nil, 0o600)
	b, _ := os.ReadFile(m.conf)
	for on, code := range map[string]int{"refuse": 1, "continue": 0} {
		os.WriteFile(m.conf, []byte(strings.Replace(string(b), "instance: here", "instance: here, onFailure: "+on, 1)), 0o644)
		if out := m.do(code, "import", file, "tokens", "--replace"); !strings.Contains(out, "recorded in the audit log") {
			t.Errorf("%s: %s", on, out)
		}
	}
}
