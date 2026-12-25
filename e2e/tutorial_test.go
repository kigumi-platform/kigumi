package e2e

import (
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestTutorial follows docs/plugin-development.md with the code, commands
// and config it gives, and gets the answer it shows.
func TestTutorial(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("end-to-end test skipped in short mode")
	}
	src, err := os.ReadFile("../docs/plugin-development.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(src)
	block := func(lang, containing string) string {
		t.Helper()
		for _, m := range regexp.MustCompile("(?ms)^```"+lang+"\n(.*?)^```").FindAllStringSubmatch(doc, -1) {
			if strings.Contains(m[1], containing) {
				return m[1]
			}
		}
		t.Fatalf("the tutorial has no %s block with %q", lang, containing)
		return ""
	}

	work, err := os.MkdirTemp("", "kgtut") // short path: unix socket limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(work) })
	write := func(name, content string) {
		t.Helper()
		p := filepath.Join(work, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	kigumi := filepath.Join(work, "bin", "kigumi")
	goBuild(t, kigumi, "./cmd/kigumi")
	goBuild(t, filepath.Join(work, "bin", "echo"), "./internal/testplugin/echo")
	write("go.mod", "module tutorial\n\ngo 1.27\n")
	write("hello/main.go", block("go", "package main"))
	guest := block("sh", "bin/guest")
	guest = guest[strings.Index(guest, "cat >"):] // after building echo, done above
	for _, script := range []string{block("sh", "-o bin/hello"), guest} {
		cmd := exec.Command("sh", "-ec", script)
		cmd.Dir = work
		cmd.Env = append(os.Environ(), "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s\n%v\n%s", script, err, out)
		}
	}

	const listen = "127.0.0.1:8080"
	addr := freeAddr(t)
	config := block("yaml", "plugins:")
	if !strings.Contains(config, listen) {
		t.Fatalf("the tutorial's config does not listen on %s", listen)
	}
	// The contract check holds the plugin to the protocol's documents.
	write("kigumi.yml", strings.Replace(config, listen, addr+"\n  contractCheck: enforce", 1))

	var logs strings.Builder
	cmd := exec.Command(kigumi, "run")
	cmd.Dir = work
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			cmd.Process.Signal(syscall.SIGTERM)
			cmd.Wait()
		}
	}
	t.Cleanup(func() {
		stop()
		if t.Failed() {
			t.Logf("kigumi's log:\n%s", logs.String())
		}
	})

	shown := regexp.MustCompile(`(?m)^\$ curl -s http://127\.0\.0\.1:8080(\S+)\n(.+)$`).FindStringSubmatch(block("console", "$ curl"))
	if shown == nil {
		t.Fatal("the tutorial shows no curl and its answer")
	}
	page := func() string {
		resp, err := http.Get("http://" + addr + shown[1])
		if err != nil {
			return ""
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return strings.TrimSpace(string(b))
	}
	eventually(t, 15*time.Second, "the page the tutorial shows", func() bool { return page() == shown[2] })

	// It restarts alone, as the page about running plugins has it: its
	// socket is still there when it starts again.
	out, err := exec.Command("pkill", "-TERM", "-f", filepath.Join(work, "bin", "hello")).CombinedOutput()
	if err != nil {
		t.Skipf("no pkill to restart the plugin with: %v %s", err, out)
	}
	eventually(t, 5*time.Second, "the plugin to end", func() bool { return page() != shown[2] })
	eventually(t, 20*time.Second, "the page after a restart", func() bool { return page() == shown[2] })
}
