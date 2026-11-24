package logging

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

// TestOutputs: every line goes to stderr and the file, each in its own
// format, plugins' too; access lines go to their own file.
func TestOutputs(t *testing.T) {
	dir := t.TempDir()
	var stderr bytes.Buffer
	o, err := Open(Options{Stderr: &stderr, Format: FormatText, Level: slog.LevelInfo, Floor: slog.LevelDebug,
		File:       FileOptions{Path: filepath.Join(dir, "kigumi.log")},
		AccessFile: filepath.Join(dir, "access.log")})
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	o.Logger.Info("core line", "k", "v")
	o.Logger.Debug("core debug")
	WithLevel(o.Logger.With("plugin", "docs"), slog.LevelDebug).Debug("plugin debug")
	o.Access.Info("access", "status", 200)

	if s := stderr.String(); !strings.Contains(s, `msg="core line" k=v`) || !strings.Contains(s, `msg="plugin debug" plugin=docs`) || strings.Contains(s, "core debug") || strings.Contains(s, "access") {
		t.Errorf("stderr:\n%s", s)
	}
	lines := readJSON(t, filepath.Join(dir, "kigumi.log"))
	if len(lines) != 2 || lines[0]["msg"] != "core line" || lines[0]["k"] != "v" || lines[1]["plugin"] != "docs" {
		t.Errorf("log file: %v", lines)
	}
	if acc := readJSON(t, filepath.Join(dir, "access.log")); len(acc) != 1 || acc[0]["msg"] != "access" {
		t.Errorf("access file: %v", acc)
	}
	if st, _ := os.Stat(filepath.Join(dir, "kigumi.log")); st.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", st.Mode())
	}
	if _, err := Open(Options{Stderr: &stderr, File: FileOptions{Path: filepath.Join(dir, "missing", "k.log")}}); err == nil {
		t.Error("a file in a directory that does not exist opened")
	}
}

func readJSON(t *testing.T, path string) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for line := range strings.Lines(string(b)) {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

// TestRotate: past maxSize the file moves to .1, older ones up, and the
// oldest past maxFiles goes.
func TestRotate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.log")
	f, err := OpenFile(path, 20, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for i := range 4 {
		fmt.Fprintf(f, "line %d of fifteen\n", i) // 19 bytes: one a file
	}
	for name, want := range map[string]string{"": "line 3", ".1": "line 2", ".2": "line 1", ".3": ""} {
		b, err := os.ReadFile(path + name)
		if want == "" {
			if err == nil {
				t.Errorf("%s kept", name)
			}
			continue
		}
		if !strings.HasPrefix(string(b), want) || strings.Count(string(b), "\n") != 1 {
			t.Errorf("%s: %q", name, b)
		}
	}
}

// TestReopen: lines written while logrotate moves the file and core opens
// it again all land in one of the two files.
func TestReopen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "k.log")
	f, err := OpenFile(path, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	const writers, each = 8, 200
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			for i := range each {
				fmt.Fprintf(f, "w%d %d\n", w, i)
			}
		})
	}
	for i := range 5 {
		os.Rename(path, fmt.Sprintf("%s.%d", path, i))
		if err := f.Reopen(); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	n := 0
	for _, p := range []string{path, path + ".0", path + ".1", path + ".2", path + ".3", path + ".4"} {
		b, _ := os.ReadFile(p)
		n += strings.Count(string(b), "\n")
	}
	if n != writers*each || f.Errors() != 0 {
		t.Errorf("%d lines of %d, %d errors", n, writers*each, f.Errors())
	}
}

// TestFullDisk: a file that cannot be written loses its lines, counts
// them, says so on stderr once a minute, and stderr keeps every line.
func TestFullDisk(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("no /dev/full")
	}
	var stderr bytes.Buffer
	o, err := Open(Options{Stderr: &stderr, Level: slog.LevelInfo, Floor: slog.LevelInfo, File: FileOptions{Path: "/dev/full"}})
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	for i := range 3 {
		o.Logger.Info("line", "i", i)
	}
	s := stderr.String()
	if strings.Count(s, `"msg":"line"`) != 3 || strings.Count(s, "cannot write the log file") != 1 {
		t.Errorf("stderr:\n%s", s)
	}
	want := `
# HELP kigumi_log_write_errors_total Log lines that could not be written to a log file, such as on a full disk, by file (log or access); they still reach stderr.
# TYPE kigumi_log_write_errors_total counter
kigumi_log_write_errors_total{file="log"} 3
`
	if err := testutil.CollectAndCompare(o.Collector(), strings.NewReader(want)); err != nil {
		t.Error(err)
	}
	f := o.files["log"]
	if f.reportDue(time.Now()) || !f.reportDue(time.Now().Add(reportEvery)) {
		t.Error("told of failures more than once a minute, or never again")
	}
}
