// Package e2e runs the real kigumi binary against real echo plugins.
package e2e

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func goBuild(t *testing.T, out, pkg string) {
	t.Helper()
	cmd := exec.Command("go", "build", "-o", out, pkg)
	cmd.Dir = ".." // module root
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", pkg, err, b)
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().String()
}

// writePlugin writes a wrapper script that sets env and execs the echo binary.
// It records its pid in <dir>/<name>.pid. It returns the script path.
func writePlugin(t *testing.T, dir, echo, name string, env map[string]string) string {
	t.Helper()
	var sb strings.Builder
	sb.WriteString("#!/bin/sh\n")
	fmt.Fprintf(&sb, "echo $$ > %q\n", filepath.Join(dir, name+".pid"))
	for k, v := range env {
		fmt.Fprintf(&sb, "export %s='%s'\n", k, v)
	}
	fmt.Fprintf(&sb, "exec %q\n", echo)
	path := filepath.Join(dir, name+".sh")
	if err := os.WriteFile(path, []byte(sb.String()), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func manifest(name string, provides, requires []string, extra string) string {
	j := func(s []string) string {
		if s == nil {
			s = []string{}
		}
		b, _ := json.Marshal(s)
		return string(b)
	}
	return fmt.Sprintf("apiVersion: kigumi/v1\nname: %s\nversion: 0.1.0\nprovides: %s\nrequires: %s\n%s", name, j(provides), j(requires), extra)
}

func readPID(t *testing.T, dir, name string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name+".pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func eventually(t *testing.T, d time.Duration, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", d, what)
}

type state struct{ Name, Status string }

func pluginStates(base string) map[string]string {
	resp, err := http.Get(base + "/_kigumi/plugins")
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var ss []state
	if json.NewDecoder(resp.Body).Decode(&ss) != nil {
		return nil
	}
	m := map[string]string{}
	for _, s := range ss {
		m[s.Name] = s.Status
	}
	return m
}

func TestEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end test skipped in short mode")
	}
	work, err := os.MkdirTemp("", "kge2e") // short path: unix socket limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(work) })

	kigumi := filepath.Join(work, "kigumi")
	echo := filepath.Join(work, "echo")
	goBuild(t, kigumi, "./cmd/kigumi")
	goBuild(t, echo, "./internal/testplugin/echo")

	alice := `{"kind":"User","metadata":{"name":"alice"},"spec":{"profile":{"displayName":"Alice"}},"relations":[{"type":"memberOf","targetRef":"group:default/dev"}]}`
	plug := func(name string, env map[string]string) string { return writePlugin(t, work, echo, name, env) }
	alpha := plug("alpha", map[string]string{"ECHO_MANIFEST": manifest("alpha", []string{"greet.v1"}, nil, "ui:\n  entry: /\n  nav:\n    label: Alpha\n")})
	beta := plug("beta", map[string]string{"ECHO_MANIFEST": manifest("beta", nil, []string{"greet.v1"}, "")})
	gate := plug("gate", map[string]string{"ECHO_MANIFEST": manifest("gate", []string{"auth.v1"}, nil, ""), "ECHO_AUTH_SUB": "alice"})
	people := plug("people", map[string]string{
		"ECHO_MANIFEST":      manifest("people", []string{"catalog.v1"}, nil, ""),
		"ECHO_CATALOG_USERS": `{"default/alice":` + alice + `}`,
	})

	addr := freeAddr(t)
	base := "http://" + addr
	cfgPath := filepath.Join(work, "kigumi.yml")
	cfg := fmt.Sprintf(`apiVersion: kigumi/v1
server:
  listen: %s
auth:
  users: catalog
plugins:
  - name: alpha
    run: %s
  - name: beta
    run: %s
  - name: gate
    run: %s
  - name: people
    run: %s
`, addr, alpha, beta, gate, people)
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	cmd := exec.Command(kigumi, "run", "-c", cfgPath)
	cmd.Env = append(os.Environ(), "TMPDIR="+work) // sockets live under work
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	done := false
	t.Cleanup(func() {
		if !done {
			cmd.Process.Kill()
			<-exited
		}
		if t.Failed() {
			t.Logf("kigumi output:\n%s", logs.String())
		}
	})

	// health
	eventually(t, 10*time.Second, "/_kigumi/health 200", func() bool {
		resp, err := http.Get(base + "/_kigumi/health")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == 200
	})

	type echoResp struct {
		Plugin  string
		Path    string
		Query   string
		Headers map[string][]string
	}
	get := func(path string) echoResp {
		t.Helper()
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("GET %s = %d: %s", path, resp.StatusCode, body)
		}
		var e echoResp
		if err := json.Unmarshal(body, &e); err != nil {
			t.Fatalf("GET %s: %v: %s", path, err, body)
		}
		return e
	}

	// mount routing with a verifiable identity
	e := get("/alpha/x")
	if e.Plugin != "alpha" || e.Path != "/alpha/x" {
		t.Errorf("/alpha/x reached %q at %q", e.Plugin, e.Path)
	}
	if got := e.Headers["X-Forwarded-Prefix"]; len(got) != 1 || got[0] != "/alpha" {
		t.Errorf("X-Forwarded-Prefix = %v", got)
	}
	tok := e.Headers["X-Kigumi-Identity"]
	if len(tok) != 1 {
		t.Fatalf("X-Kigumi-Identity = %v", tok)
	}
	var jwks struct{ Keys []struct{ X string } }
	resp, err := http.Get(base + "/_kigumi/jwks")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewDecoder(resp.Body).Decode(&jwks); err != nil || len(jwks.Keys) != 1 {
		t.Fatalf("jwks: %v %+v", err, jwks)
	}
	resp.Body.Close()
	pub, err := base64.RawURLEncoding.DecodeString(jwks.Keys[0].X)
	if err != nil {
		t.Fatal(err)
	}
	var claims struct {
		Groups []string `json:"groups"`
		jwt.RegisteredClaims
	}
	if _, err := jwt.ParseWithClaims(tok[0], &claims, func(*jwt.Token) (any, error) { return ed25519.PublicKey(pub), nil },
		jwt.WithValidMethods([]string{"EdDSA"})); err != nil {
		t.Fatalf("identity does not verify against /_kigumi/jwks: %v", err)
	}
	if claims.Subject != "user:default/alice" || strings.Join(claims.Groups, ",") != "group:default/dev" {
		t.Errorf("identity sub=%q groups=%v", claims.Subject, claims.Groups)
	}

	// browser capability call reaches the provider's capability path
	e = get("/api/_cap/greet.v1/hello?x=1")
	if e.Plugin != "alpha" || e.Path != "/_kigumi/cap/greet.v1/hello" || e.Query != "x=1" {
		t.Errorf("capability call reached %q at %q?%s", e.Plugin, e.Path, e.Query)
	}

	// CLI
	cli := func(args ...string) string {
		t.Helper()
		out, err := exec.Command(kigumi, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("kigumi %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	list := cli("plugins", "list", "--addr", base)
	for _, name := range []string{"alpha", "beta"} {
		found := false
		for _, line := range strings.Split(list, "\n") {
			if f := strings.Fields(line); len(f) == 4 && f[0] == name && f[3] == "ready" {
				found = true
			}
		}
		if !found {
			t.Errorf("plugins list does not show %s as ready:\n%s", name, list)
		}
	}

	// crash alpha through its socket; beta degrades, both recover
	oldPID := readPID(t, work, "alpha")
	socks, _ := filepath.Glob(filepath.Join(work, "kg-*", "alpha.sock"))
	if len(socks) != 1 {
		t.Fatalf("alpha sockets = %v", socks)
	}
	uc := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socks[0])
	}}}
	if resp, err := uc.Get("http://alpha/_kigumi/test/exit"); err == nil {
		resp.Body.Close()
	}
	eventually(t, 15*time.Second, "beta degraded", func() bool { return pluginStates(base)["beta"] == "degraded" })
	eventually(t, 15*time.Second, "alpha and beta ready again", func() bool {
		s := pluginStates(base)
		return s["alpha"] == "ready" && s["beta"] == "ready"
	})
	if newPID := readPID(t, work, "alpha"); newPID == oldPID {
		t.Errorf("alpha was not restarted (pid %d)", oldPID)
	}

	// SIGTERM: exit 0 and no echo processes left
	pids := map[string]int{}
	for _, n := range []string{"alpha", "beta", "gate", "people"} {
		pids[n] = readPID(t, work, n)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		done = true
		if err != nil {
			t.Errorf("kigumi exit: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("kigumi did not exit after SIGTERM")
	}
	for n, pid := range pids {
		if alive(pid) {
			t.Errorf("plugin %s (pid %d) still running", n, pid)
		}
	}
}
