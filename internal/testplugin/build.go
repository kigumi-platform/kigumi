// Package testplugin builds the echo plugin binary used as a test fixture.
package testplugin

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

var (
	buildOnce sync.Once
	buildPath string
	buildErr  error
)

// Build compiles the echo plugin once per test process and returns the
// binary path. The directory is intentionally not removed: the binary must
// outlive the first test that requested it.
func Build(t testing.TB) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "kigumi-echo")
		if err != nil {
			buildErr = err
			return
		}
		out := filepath.Join(dir, "echo")
		cmd := exec.Command("go", "build", "-o", out, "kigumi.sadman.xyz/kigumi/internal/testplugin/echo")
		if b, err := cmd.CombinedOutput(); err != nil {
			buildErr = &buildError{err: err, out: string(b)}
			return
		}
		buildPath = out
	})
	if buildErr != nil {
		t.Fatalf("build echo plugin: %v", buildErr)
	}
	return buildPath
}

type buildError struct {
	err error
	out string
}

func (e *buildError) Error() string { return e.err.Error() + ": " + e.out }
