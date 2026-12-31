package plugin

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestCoreForOrphans is not a test of its own: it is the core that
// TestPluginsEndWithCore kills.
func TestCoreForOrphans(t *testing.T) {
	script := os.Getenv("KIGUMI_TEST_ORPHAN")
	if script == "" {
		t.Skip("run by TestPluginsEndWithCore")
	}
	p := NewProcess(ProcessOptions{Name: "orphan", Path: script, SocketPath: script + ".sock"})
	if err := p.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Minute)
}

// A core that is killed can't stop its plugins. They end all the same, or
// they would keep their records locked and the next core could not start.
func TestPluginsEndWithCore(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		// Any plugin, by the kernel.
		{"signal", "while :; do sleep 0.1; done\n"},
		// One that watches its standard input, as those with the SDK do.
		{"standard input", "trap '' TERM\n[ \"$KIGUMI_STOP_WITH_STDIN\" = true ] || exit 1\ncat\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "signal" && runtime.GOOS != "linux" {
				t.Skip("only Linux signals a process whose parent ended")
			}
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "pid")
			script := writeScript(t, dir, "echo $$ > "+pidFile+".new && mv "+pidFile+".new "+pidFile+"\n"+tc.body)
			core := exec.Command(os.Args[0], "-test.run=^TestCoreForOrphans$")
			core.Env = append(os.Environ(), "KIGUMI_TEST_ORPHAN="+script)
			if err := core.Start(); err != nil {
				t.Fatal(err)
			}
			defer core.Wait()
			defer core.Process.Kill()
			pid := 0
			eventually(t, 10*time.Second, "the plugin's pid", func() bool {
				b, _ := os.ReadFile(pidFile)
				pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
				return pid > 0
			})
			defer syscall.Kill(-pid, syscall.SIGKILL)
			time.Sleep(300 * time.Millisecond)
			if syscall.Kill(pid, 0) != nil {
				t.Fatal("the plugin ended before core did")
			}
			core.Process.Kill()
			core.Wait()
			eventually(t, 5*time.Second, "the plugin to end", func() bool { return syscall.Kill(pid, 0) != nil })
		})
	}
}
