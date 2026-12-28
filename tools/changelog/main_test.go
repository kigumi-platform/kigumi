package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// repo makes a folder with files, and works in it.
func repo(t *testing.T, files map[string]string) {
	t.Helper()
	t.Chdir(t.TempDir())
	os.Mkdir(dir, 0o755)
	for f, s := range files {
		if err := os.WriteFile(f, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

const old = "# Changelog\n\nWhat changed.\n\n## v1.0.0 - 2027-01-01\n\nFirst.\n"

func TestRelease(t *testing.T) {
	repo(t, map[string]string{
		file:                old,
		"changes/README.md": "How to write one.\n",
		"changes/b.md":      "### Fixed\n\n- **catalog:** B is right.\n",
		"changes/a.md":      "### Fixed\n\n- **docs:** A is right,\n  see [A](../docs/a.md).\n\n### Action needed\n\n- **Images:** Do this.\n",
	})
	now := time.Date(2027, 2, 3, 23, 0, 0, 0, time.UTC)
	if err := run(nil, []string{"release", "1.1.0"}, now); err != nil {
		t.Fatal(err)
	}
	const part = "### Action needed\n\n- **Images:** Do this.\n\n### Fixed\n\n- **catalog:** B is right.\n- **docs:** A is right,\n  see [A](docs/a.md).\n"
	want := strings.Replace(old, "## v1.0.0", "## v1.1.0 - 2027-02-03\n\n"+part+"\n## v1.0.0", 1)
	if got, _ := os.ReadFile(file); string(got) != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if left, _ := notes(); len(left) != 0 {
		t.Errorf("notes left: %v", left)
	}
	if _, err := os.Stat("changes/README.md"); err != nil {
		t.Error(err)
	}
	for v, want := range map[string]string{"v1.1.0": part, "v1.0.0": "First.\n"} {
		var out strings.Builder
		if err := run(&out, []string{"show", v}, now); err != nil || out.String() != want {
			t.Errorf("show %s: %q, %v", v, out.String(), err)
		}
	}
	var out strings.Builder
	if err := run(&out, []string{"show", "v1.1.0", "https://example.com/blob/v1.1.0"}, now); err != nil || !strings.Contains(out.String(), "](https://example.com/blob/v1.1.0/docs/a.md)") {
		t.Errorf("links: %q, %v", out.String(), err)
	}
	if err := run(nil, []string{"release", "1.1.0"}, now); err == nil {
		t.Error("released twice")
	}
	if err := run(&strings.Builder{}, []string{"show", "v2.0.0"}, now); err == nil {
		t.Error("showed a version that is not there")
	}
	if err := run(nil, []string{"check"}, now); err != nil {
		t.Error(err)
	}
}

func TestCheck(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"unknown heading":   {file: old, "changes/a.md": "### New\n\n- **docs:** A.\n"},
		"no heading":        {file: old, "changes/a.md": "- **docs:** A.\n"},
		"no item":           {file: old, "changes/a.md": "### Added\n"},
		"no part":           {file: old, "changes/a.md": "### Added\n\n- A.\n"},
		"no sentence":       {file: old, "changes/a.md": "### Added\n\n- **docs:** A\n"},
		"prose":             {file: old, "changes/a.md": "### Added\n\nA.\n"},
		"no day":            {file: old + "\n## v0.9.0\n"},
		"version twice":     {file: old + "\n## v1.0.0 - 2027-01-01\n"},
		"newest not on top": {file: old + "\n## v1.1.0 - 2027-02-01\n"},
		"headings order":    {file: old + "\n### Fixed\n\n- **a:** A.\n\n### Added\n\n- **a:** A.\n"},
		"heading twice":     {file: old + "\n### Added\n\n- **a:** A.\n\n### Added\n\n- **b:** B.\n"},
		"items order":       {file: old + "\n### Added\n\n- **b:** B.\n- **a:** A.\n"},
		"item without part": {file: old + "\n### Added\n\n- A.\n"},
		"no changelog":      {},
	} {
		t.Run(name, func(t *testing.T) {
			repo(t, files)
			if check() == nil {
				t.Error("passed")
			}
		})
	}
}

func TestNeedsNote(t *testing.T) {
	for _, c := range []struct {
		message, files string
		want           bool
	}{
		{"Fix it", "internal/core/core.go", true},
		{"Fix it", "catalog/web/page.html internal/core/core_test.go", true},
		{"Fix it", "docs/web/page.html docs/pages.go", true}, // the docs plugin
		{"Fix it", "docs/logo.svg", false},
		{"Fix it", "Dockerfile", true},
		{"Fix it", "charts/kigumi/values.yaml", true},
		{"Fix it", "internal/core/core.go changes/fix.md", false},
		{"Release", "internal/core/core.go CHANGELOG.md", false},
		{"Tidy\n\nWhy.\n\nChangelog: none", "internal/core/core.go", false},
		{"Test it", "internal/core/core_test.go docs/cli.md catalog/README.md", false},
		{"Test it", ".github/workflows/ci.yml tools/scan.sh Makefile examples/demo/run.sh", false},
		{"Update libraries", "go.mod sdk/go/go.sum", false},
	} {
		if got := needsNote(c.message, strings.Fields(c.files)); got != c.want {
			t.Errorf("%q with %s: %v", c.message, c.files, got)
		}
	}
}

func TestCommits(t *testing.T) {
	repo(t, map[string]string{"a.go": "package a\n"})
	commit := func(message string) {
		t.Helper()
		for _, args := range [][]string{{"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--no-gpg-sign", "-m", message}} {
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		}
	}
	if out, err := exec.Command("git", "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	commit("Start")
	os.WriteFile("changes/b.md", []byte("### Added\n\n- **docs:** B.\n"), 0o644)
	os.WriteFile("b.go", []byte("package a\n"), 0o644)
	commit("Add b")
	if err := commits("HEAD~1..HEAD"); err != nil {
		t.Error(err)
	}
	os.WriteFile("c.go", []byte("package a\n"), 0o644)
	commit("Add c")
	if err := commits("HEAD~2..HEAD"); err == nil || !strings.Contains(err.Error(), `"Add c"`) || strings.Contains(err.Error(), "Add b") {
		t.Errorf("got %v, want only Add c", err)
	}
	if err := commits("nowhere..HEAD"); err == nil {
		t.Error("an unknown commit passed")
	}
}
