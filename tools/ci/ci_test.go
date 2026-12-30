package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func write(t *testing.T, file, text string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

const sample = `
jobs:
  test:
    strategy: {matrix: {shard: [1/2, 2/2]}}
    services:
      db:
        image: postgres:17
        env: {POSTGRES_PASSWORD: test}
        ports: ["5432:5432"]
        options: --health-cmd "pg_isready -U postgres" --health-retries 30
    env: {URL: "postgres://127.0.0.1:5432/x"}
    steps:
      - uses: actions/checkout@v7
      - run: make test-shard SHARD=${{ matrix.shard }}
        working-directory: kigumi
      - if: github.ref == 'refs/heads/main'
        run: make save
      - if: failure()
        run: cat log
  smoke:
    steps:
      - run: make smoke-postgres
        env: {SINCE: "${{ github.sha }}"}
`

func TestReadJobs(t *testing.T) {
	jobs, err := readJobs(write(t, filepath.Join(t.TempDir(), "ci.yml"), sample), map[string]string{"github.sha": "abc"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, j := range jobs {
		names = append(names, j.name)
	}
	if !slices.Equal(names, []string{"test 1/2", "test 2/2", "smoke"}) {
		t.Fatal(names)
	}
	j := jobs[1]
	if len(j.steps) != 2 || j.steps[0].run != "make test-shard SHARD=2/2" || j.steps[0].dir != "kigumi" || j.steps[0].onFailure || !j.steps[1].onFailure {
		t.Errorf("steps %+v", j.steps)
	}
	if len(j.services) != 1 || j.services[0].health != "pg_isready -U postgres" || j.services[0].inside != "5432" {
		t.Errorf("services %+v", j.services)
	}
	if jobs[2].steps[0].env["SINCE"] != "abc" || !jobs[2].makes("smoke") || jobs[2].makes("load") || j.makes("smoke") {
		t.Errorf("smoke %+v", jobs[2])
	}
}

// What can't run here as it does there fails, and isn't left out silently.
func TestReadJobsRefuses(t *testing.T) {
	for what, yml := range map[string]string{
		"an expression it doesn't know": `jobs: {a: {steps: [{run: "echo ${{ github.actor }}"}]}}`,
		"a matrix with include":         `jobs: {a: {strategy: {matrix: {include: [{x: 1}]}}, steps: [{run: "true"}]}}`,
		"a service without a check":     `jobs: {a: {services: {db: {image: x, ports: ["1:1"]}}, steps: [{run: "true"}]}}`,
		"a folder outside":              `jobs: {a: {steps: [{run: "true", working-directory: ../x}]}}`,
		"no jobs":                       `name: CI`,
	} {
		if _, err := readJobs(write(t, filepath.Join(t.TempDir(), "ci.yml"), yml), nil); err == nil {
			t.Errorf("%s: no error", what)
		}
	}
}

// TestOwnWorkflow reads the real one, so a change to it that make ci can't
// follow fails here.
func TestOwnWorkflow(t *testing.T) {
	jobs, err := readJobs("../../.github/workflows/ci.yml", map[string]string{sinceExpression: "abc"})
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		if len(j.steps) == 0 {
			t.Errorf("%s has nothing to run", j.name)
		}
	}
}

// A clone has what isn't committed: changed, new, removed and linked files,
// but not what git ignores.
func TestClone(t *testing.T) {
	dir := t.TempDir()
	do := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=a", "-c", "user.email=a@example.com", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	do("init", "-q", "-b", "main")
	write(t, filepath.Join(dir, ".gitignore"), "data\n")
	write(t, filepath.Join(dir, "changed"), "old\n")
	write(t, filepath.Join(dir, "removed"), "x\n")
	do("add", "-A")
	do("commit", "-q", "-m", "first")
	write(t, filepath.Join(dir, "changed"), "new\n")
	write(t, filepath.Join(dir, "sub/added file"), "y\n")
	write(t, filepath.Join(dir, "data/store.db"), "z\n")
	if err := os.Remove(filepath.Join(dir, "removed")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("changed", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(t.TempDir(), "clone")
	if err := (source{"kigumi", dir}).clone(to); err != nil {
		t.Fatal(err)
	}
	files, err := git(to, "ls-files")
	if err != nil || files != strings.Join([]string{".gitignore", "changed", "link", "sub/added file"}, "\n") {
		t.Errorf("files %q %v", files, err)
	}
	if b, _ := os.ReadFile(filepath.Join(to, "link")); string(b) != "new\n" {
		t.Errorf("changed is %q", b)
	}
	if s, _ := git(to, "status", "--porcelain", "--ignored"); s != "" {
		t.Errorf("not clean: %s", s)
	}
}
