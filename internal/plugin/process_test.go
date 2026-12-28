package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/testplugin"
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
		var se *StatusError
		return err == nil || errors.As(err, &se) && se.Code == http.StatusServiceUnavailable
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

// Kill ends a process that stopped answering; the supervisor starts it
// again.
func TestProcessKillRestarts(t *testing.T) {
	p, c, _ := newEchoProcess(t, nil)
	if err := p.Start(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	waitHealthy(t, c)
	before := p.pid()
	p.Kill()
	eventually(t, 5*time.Second, "restart", func() bool { return p.Restarts() == 1 && p.pid() != 0 && p.pid() != before })
	waitHealthy(t, c)
}

// TestProcessKillEndsAStoppedProcessGracefully: a process frozen with
// SIGSTOP, as a hung one may be, is continued with its SIGTERM, so it shuts
// down at once rather than at SIGKILL after the grace.
func TestProcessKillEndsAStoppedProcessGracefully(t *testing.T) {
	p, c, buf := newEchoProcess(t, func(o *ProcessOptions) { o.StopGrace = time.Minute })
	if err := p.Start(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	waitHealthy(t, c)
	before := p.pid()
	if before == 0 { // to pause process 0 is to pause this test and its make, for good
		t.Fatal("not running")
	}
	syscall.Kill(before, syscall.SIGSTOP)
	start := time.Now()
	p.Kill()
	eventually(t, 10*time.Second, "restart", func() bool { return p.Restarts() == 1 && p.pid() != 0 && p.pid() != before })
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("took %v, the grace rather than a graceful end", d)
	}
	if out := buf.String(); !strings.Contains(out, "echo: shutting down") || strings.Contains(out, "ignored SIGTERM") {
		t.Errorf("not ended gracefully:\n%s", out)
	}
}

// Restart ends the process gracefully and starts it again at once, even
// with a backoff long enough to see, and adds none for a crash after.
func TestProcessRestartIsImmediate(t *testing.T) {
	var exits, startsAfterExit atomic.Int32
	p, c, _ := newEchoProcess(t, func(o *ProcessOptions) {
		o.BackoffMin, o.BackoffMax = 5*time.Second, 5*time.Second
		o.OnExit = func() { exits.Add(1) }
		o.OnStart = func() {
			if exits.Load() > 0 {
				startsAfterExit.Add(1)
			}
		}
	})
	if err := p.Start(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	waitHealthy(t, c)
	before := p.pid()
	start := time.Now()
	if !p.Restart() {
		t.Fatal("Restart found no process")
	}
	eventually(t, 4*time.Second, "restart", func() bool { return p.Restarts() == 1 && p.pid() != 0 && p.pid() != before })
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("restart took %v: it waited the backoff", took)
	}
	// Its end is told before it starts again, once.
	if exits.Load() != 1 || startsAfterExit.Load() != 1 {
		t.Errorf("OnExit %d times, OnStart after it %d", exits.Load(), startsAfterExit.Load())
	}
	waitHealthy(t, c)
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

// writeScript writes an executable shell script and returns its path.
func writeScript(t *testing.T, dir, body string) string {
	t.Helper()
	script := filepath.Join(dir, "plugin.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

// detachedGrandchild returns script text that starts a long-lived grandchild
// in its own session, holding the plugin's stdout and stderr and out of reach
// of the process-group kill, and records its pid in pidFile for cleanup.
func detachedGrandchild(t *testing.T, pidFile string) string {
	t.Helper()
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid not available")
	}
	t.Cleanup(func() {
		if b, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	return "setsid sleep 30 &\necho $! > " + pidFile + "\n"
}

func TestProcessGrandchildHoldingPipesDoesNotDelayRestart(t *testing.T) {
	dir := t.TempDir()
	script := writeScript(t, dir, detachedGrandchild(t, filepath.Join(dir, "pid"))+"echo started\nexit 1\n")
	logger, _ := newBufLogger()
	p := NewProcess(ProcessOptions{
		Name: "gc", Path: script, SocketPath: filepath.Join(dir, "s.sock"), Logger: logger,
		BackoffMin: 10 * time.Millisecond, BackoffMax: 10 * time.Millisecond,
	})
	t.Cleanup(func() { p.Stop(ctxTimeout(t, 5*time.Second)) })
	if err := p.Start(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	// The grandchild lives for 30s; without WaitDelay the first exit would
	// not even be noticed until then.
	eventually(t, waitDelay+3*time.Second, "restart despite the grandchild", func() bool { return p.Restarts() >= 1 })
}

func TestProcessStopIsBoundedWithGrandchildHoldingPipes(t *testing.T) {
	dir := t.TempDir()
	script := writeScript(t, dir, detachedGrandchild(t, filepath.Join(dir, "pid"))+"echo started\nsleep 60\n")
	logger, buf := newBufLogger()
	p := NewProcess(ProcessOptions{
		Name: "gc", Path: script, SocketPath: filepath.Join(dir, "s.sock"), Logger: logger,
		StopGrace: 200 * time.Millisecond,
	})
	if err := p.Start(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "script started", func() bool { return strings.Contains(buf.String(), "started") })
	start := time.Now()
	if err := p.Stop(ctxTimeout(t, 10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > waitDelay+2*time.Second {
		t.Fatalf("Stop took %v with a grandchild holding the pipes", d)
	}
}

func TestProcessStderrLogLevels(t *testing.T) {
	dir := t.TempDir()
	body := "echo plain stderr >&2\n" +
		`echo '{"level":"error","msg":"boom"}' >&2` + "\n" +
		`echo '{"level":"DEBUG","msg":"detail"}' >&2` + "\n" +
		"echo done\nsleep 60\n"
	logger, buf := newBufLogger()
	p := NewProcess(ProcessOptions{Name: "lv", Path: writeScript(t, dir, body), SocketPath: filepath.Join(dir, "s.sock"), Logger: logger})
	t.Cleanup(func() { p.Stop(ctxTimeout(t, 5*time.Second)) })
	if err := p.Start(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "script output", func() bool { return strings.Contains(buf.String(), "msg=done") })
	eventually(t, 5*time.Second, "stderr output", func() bool { return strings.Count(buf.String(), "plugin=lv") >= 4 })
	for _, want := range []string{
		"level=INFO msg=\"plain stderr\" plugin=lv",
		"level=ERROR msg=boom plugin=lv", // the record the line is
		"level=DEBUG msg=detail plugin=lv",
	} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("logs missing %s:\n%s", want, buf.String())
		}
	}
	if strings.Contains(buf.String(), "level=WARN") {
		t.Errorf("unexpected WARN:\n%s", buf.String())
	}
}

func TestLogLine(t *testing.T) {
	tests := []struct {
		line  string
		level slog.Level
		msg   string
		attrs string
	}{
		{"plain text", slog.LevelInfo, "plain text", ""},
		{"", slog.LevelInfo, "", ""},
		{`{"level":"debug"}`, slog.LevelDebug, "", ""},
		{`{"level":"INFO","msg":"hi"}`, slog.LevelInfo, "hi", ""},
		{`{"level":"Warn"}`, slog.LevelWarn, "", ""},
		{`{"time":"2026-01-01T00:00:00Z","level":"ERROR","msg":"x","err":"boom","n":3,"plugin":"spoof","o":{"a":1}}`, slog.LevelError, "x", "err=boom n=3 plugin_field=spoof o=map[a:1]"},
		{`{"level":"verbose","msg":"m"}`, slog.LevelInfo, "m", ""},
		{`{"level":3}`, slog.LevelInfo, "", ""},
		{`{"msg":7}`, slog.LevelInfo, "", "msg=7"},
		{`{not json`, slog.LevelInfo, "{not json", ""},
		{`{"msg":"a"} trailing`, slog.LevelInfo, `{"msg":"a"} trailing`, ""},
		{`{"msg":"a"`, slog.LevelInfo, `{"msg":"a"`, ""},
	}
	for _, tc := range tests {
		level, msg, attrs := logLine(tc.line)
		var got []string
		for _, a := range attrs {
			got = append(got, a.String())
		}
		if level != tc.level || msg != tc.msg || strings.Join(got, " ") != tc.attrs {
			t.Errorf("logLine(%q) = %v %q %q, want %v %q %q", tc.line, level, msg, got, tc.level, tc.msg, tc.attrs)
		}
	}
}

func TestProcessStopDeadlineKillsTheGroup(t *testing.T) {
	dir := t.TempDir()
	script := writeScript(t, dir, "trap '' TERM\necho started\nsleep 60\n")
	logger, buf := newBufLogger()
	p := NewProcess(ProcessOptions{
		Name: "stubborn", Path: script, SocketPath: filepath.Join(dir, "s.sock"),
		Logger: logger, StopGrace: time.Minute,
	})
	if err := p.Start(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "script started", func() bool { return strings.Contains(buf.String(), "started") })
	pid := p.pid()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := p.Stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop = %v, want deadline exceeded", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Stop took %v with a 200ms deadline", d)
	}
	eventually(t, 3*time.Second, "process group killed", func() bool { return syscall.Kill(-pid, 0) != nil })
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

// TestProcessKillsSameGroupGrandchildren checks that a background process in
// the plugin's own group dies with the plugin, on a crash and on Stop.
func TestProcessKillsSameGroupGrandchildren(t *testing.T) {
	alive := func(pid int) bool { return syscall.Kill(pid, 0) == nil }
	tests := []struct {
		name string
		tail string // what the script does after starting the grandchild
		stop bool   // stop the process instead of waiting for a crash restart
	}{
		{"crash then restart", "exit 1\n", false},
		{"stop", "sleep 60\n", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pidFile := filepath.Join(dir, "pids")
			t.Cleanup(func() {
				b, _ := os.ReadFile(pidFile)
				for _, f := range strings.Fields(string(b)) {
					if pid, err := strconv.Atoi(f); err == nil {
						syscall.Kill(pid, syscall.SIGKILL)
					}
				}
			})
			script := writeScript(t, dir, "sleep 30 &\necho $! >> "+pidFile+"\n"+tc.tail)
			p := NewProcess(ProcessOptions{
				Name: "gc", Path: script, SocketPath: filepath.Join(dir, "s.sock"),
				BackoffMin: 10 * time.Millisecond, BackoffMax: 10 * time.Millisecond, StopGrace: 200 * time.Millisecond,
			})
			t.Cleanup(func() { p.Stop(ctxTimeout(t, 5*time.Second)) })
			if err := p.Start(ctxTimeout(t, 5*time.Second)); err != nil {
				t.Fatal(err)
			}
			var first int
			eventually(t, 5*time.Second, "grandchild pid", func() bool {
				b, _ := os.ReadFile(pidFile)
				f := strings.Fields(string(b))
				if len(f) == 0 {
					return false
				}
				first, _ = strconv.Atoi(f[0])
				return first > 0
			})
			if tc.stop {
				if err := p.Stop(ctxTimeout(t, 5*time.Second)); err != nil {
					t.Fatal(err)
				}
			} else {
				eventually(t, 5*time.Second, "restart", func() bool { return p.Restarts() >= 1 })
			}
			eventually(t, 2*time.Second, "old grandchild gone", func() bool { return !alive(first) })
		})
	}
}

// TestProcessKillsGroupBeforeReaping checks that the exit group kill happens
// while the leader is still an unreaped zombie, so its group id cannot have
// been reused by another process group.
func TestProcessKillsGroupBeforeReaping(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	dir := t.TempDir()
	logger, _ := newBufLogger()
	p := NewProcess(ProcessOptions{
		Name: "z", Path: writeScript(t, dir, "exit 1\n"), SocketPath: filepath.Join(dir, "s.sock"),
		Logger: logger, BackoffMin: time.Minute, BackoffMax: time.Minute,
	})
	states := make(chan string, 1)
	p.afterGroupKill = func(pid int) {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			states <- err.Error()
			return
		}
		// The state follows the parenthesised command name.
		_, rest, _ := strings.Cut(string(b), ") ")
		states <- rest[:1]
		if c := p.current(); c != nil {
			c.signalGroup(syscall.SIGKILL) // must be a no-op once the child is dead
		}
	}
	t.Cleanup(func() { p.Stop(ctxTimeout(t, 5*time.Second)) })
	if err := p.Start(ctxTimeout(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-states:
		if s != "Z" {
			t.Fatalf("leader state at group kill = %q, want zombie Z", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("group kill hook not called")
	}
}
