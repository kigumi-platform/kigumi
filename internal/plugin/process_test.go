package plugin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/kigumi/kigumi/internal/testplugin"
)

func newEchoProcess(t *testing.T, mutate func(*ProcessOptions)) (*Process, *Client, *syncBuffer) {
	t.Helper()
	dir, err := os.MkdirTemp("", "kg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "p.sock")
	logger, buf := newBufLogger()
	opts := ProcessOptions{
		Name:       "echo1",
		Path:       testplugin.Build(t),
		SocketPath: sock,
		CoreURL:    "http://core.test",
		Token:      "tok",
		Logger:     logger,
		BackoffMin: 20 * time.Millisecond,
		BackoffMax: 100 * time.Millisecond,
		StopGrace:  2 * time.Second,
	}
	if mutate != nil {
		mutate(&opts)
	}
	p := NewProcess(opts)
	t.Cleanup(func() { p.Stop(context.Background()) })
	return p, NewUnixClient("echo1", sock, "tok"), buf
}

func waitHealthy(t *testing.T, c *Client) {
	t.Helper()
	eventually(t, 5*time.Second, "plugin socket", func() bool {
		// 503 (not configured) still means the process is serving.
		err := c.Health(context.Background())
		return err == nil || strings.Contains(err.Error(), "503")
	})
}

func TestProcessStartServesHealth(t *testing.T) {
	p, c, _ := newEchoProcess(t, nil)
	if err := p.Start(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if !p.Running() {
		t.Fatal("Running() = false after Start")
	}
	waitHealthy(t, c)
	if err := c.PushConfig(context.Background(), map[string]any{"a": 1}); err != nil {
		t.Fatal(err)
	}
	if err := c.Health(context.Background()); err != nil {
		t.Fatalf("health after config: %v", err)
	}
	if p.Restarts() != 0 {
		t.Fatalf("Restarts() = %d", p.Restarts())
	}
}

func echoBody(t *testing.T, c *Client) map[string]any {
	t.Helper()
	b, err := c.do(context.Background(), "GET", "/anything", nil)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("decode %q: %v", b, err)
	}
	return m
}

func TestProcessEnvironment(t *testing.T) {
	t.Setenv("KIGUMI_TOKEN", "from-core-env")
	p, c, _ := newEchoProcess(t, func(o *ProcessOptions) {
		o.Env = map[string]string{"KIGUMI_CONFIG": `{"x":"opt"}`}
	})
	if err := p.Start(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	waitHealthy(t, c)
	m := echoBody(t, c)
	if m["plugin"] != "echo1" {
		t.Fatalf("plugin = %v", m["plugin"])
	}
	if cfg, _ := m["config"].(map[string]any); cfg["x"] != "opt" {
		t.Fatalf("config = %v", m["config"])
	}
	// The managed token must beat the inherited one, so the echo plugin
	// accepts "tok" on control calls.
	if err := c.PushConfig(context.Background(), map[string]any{}); err != nil {
		t.Fatalf("push config with managed token: %v", err)
	}
}

func TestProcessEnvironmentIsAllowlisted(t *testing.T) {
	t.Setenv("SECRET_X", "hunter2")
	t.Setenv("LC_ALL", "C")
	p, c, _ := newEchoProcess(t, nil)
	if err := p.Start(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	waitHealthy(t, c)
	env := map[string]string{}
	list, _ := echoBody(t, c)["env"].([]any)
	for _, kv := range list {
		k, v, _ := strings.Cut(kv.(string), "=")
		env[k] = v
	}
	if _, ok := env["SECRET_X"]; ok {
		t.Fatal("SECRET_X leaked into the plugin environment")
	}
	if env["PATH"] == "" || env["LC_ALL"] != "C" || env["KIGUMI_TOKEN"] != "tok" {
		t.Fatalf("allowlisted variables missing: PATH=%q LC_ALL=%q KIGUMI_TOKEN=%q", env["PATH"], env["LC_ALL"], env["KIGUMI_TOKEN"])
	}
}

func TestProcessSetEnvAppliesOnRestartAndWins(t *testing.T) {
	p, c, _ := newEchoProcess(t, func(o *ProcessOptions) {
		o.Env = map[string]string{"KIGUMI_CONFIG": `{"x":"opt"}`}
	})
	if err := p.Start(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	waitHealthy(t, c)
	p.SetEnv("KIGUMI_CONFIG", `{"x":"set"}`)
	if _, err := c.do(context.Background(), "GET", "/_kigumi/test/exit", nil); err != nil {
		t.Log("exit call:", err)
	}
	eventually(t, 5*time.Second, "restart", func() bool { return p.Restarts() >= 1 })
	waitHealthy(t, c)
	cfg, _ := echoBody(t, c)["config"].(map[string]any)
	if cfg["x"] != "set" {
		t.Fatalf("config = %v, want SetEnv value", cfg)
	}
}

func TestProcessRestartsAfterCrash(t *testing.T) {
	var starts atomic.Int32
	p, c, _ := newEchoProcess(t, func(o *ProcessOptions) {
		o.OnStart = func() { starts.Add(1) }
	})
	if err := p.Start(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	waitHealthy(t, c)
	if starts.Load() != 1 {
		t.Fatalf("OnStart calls = %d, want 1", starts.Load())
	}
	c.do(context.Background(), "GET", "/_kigumi/test/exit", nil)
	eventually(t, 5*time.Second, "restart", func() bool { return p.Restarts() == 1 && starts.Load() == 2 })
	waitHealthy(t, c)
	if !p.Running() {
		t.Fatal("not running after restart")
	}
}

func TestProcessStopSendsSIGTERM(t *testing.T) {
	p, c, buf := newEchoProcess(t, nil)
	if err := p.Start(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	waitHealthy(t, c)
	if err := p.Stop(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if p.Running() {
		t.Fatal("still running after Stop")
	}
	out := buf.String()
	if !strings.Contains(out, "echo: shutting down") || !strings.Contains(out, "plugin=echo1") {
		t.Fatalf("logs missing shutdown line:\n%s", out)
	}
	if !strings.Contains(out, "level=INFO") {
		t.Fatalf("stdout not logged at info:\n%s", out)
	}
	// Idempotent.
	if err := p.Stop(ctxTimeout(t, time.Second)); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
}

func TestProcessStopPreventsRestart(t *testing.T) {
	p, c, _ := newEchoProcess(t, func(o *ProcessOptions) {
		o.BackoffMin = 300 * time.Millisecond
		o.BackoffMax = 300 * time.Millisecond
	})
	if err := p.Start(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	waitHealthy(t, c)
	c.do(context.Background(), "GET", "/_kigumi/test/exit", nil)
	eventually(t, 5*time.Second, "exit observed", func() bool { return !p.Running() })
	start := time.Now()
	if err := p.Stop(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("Stop during backoff took %v", d)
	}
	time.Sleep(400 * time.Millisecond) // longer than the backoff: prove no respawn
	if p.Running() || p.Restarts() != 0 {
		t.Fatalf("respawned after Stop: running=%v restarts=%d", p.Running(), p.Restarts())
	}
}

func TestProcessStopBeforeStart(t *testing.T) {
	p := NewProcess(ProcessOptions{Name: "x", Path: "/nonexistent"})
	if err := p.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestProcessKillsAfterGraceWhenSIGTERMIgnored(t *testing.T) {
	dir, err := os.MkdirTemp("", "kg")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	script := filepath.Join(dir, "stubborn.sh")
	body := "#!/bin/sh\ntrap '' TERM\necho started\nsleep 60\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	logger, buf := newBufLogger()
	p := NewProcess(ProcessOptions{
		Name: "stubborn", Path: script, SocketPath: filepath.Join(dir, "s.sock"),
		Logger: logger, StopGrace: 200 * time.Millisecond,
		BackoffMin: 10 * time.Millisecond, BackoffMax: 10 * time.Millisecond,
	})
	if err := p.Start(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "script started", func() bool { return strings.Contains(buf.String(), "started") })
	pid := p.pid()
	if pid <= 0 {
		t.Fatal("no pid")
	}
	start := time.Now()
	if err := p.Stop(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 150*time.Millisecond || d > 3*time.Second {
		t.Fatalf("Stop took %v, want ~grace", d)
	}
	eventually(t, 2*time.Second, "process group gone", func() bool {
		return syscall.Kill(-pid, 0) == syscall.ESRCH
	})
}

func TestProcessStartFailureReturnsError(t *testing.T) {
	p := NewProcess(ProcessOptions{Name: "x", Path: "/nonexistent/bin", SocketPath: "/tmp/kg-none.sock"})
	if err := p.Start(context.Background()); err == nil {
		t.Fatal("expected error")
	}
	if err := p.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}
