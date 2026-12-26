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
	"slices"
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
	// Every echo plugin documents its catch-all API (/api<mount>/<anything>),
	// as core's contract check, on in these tests, requires.
	return fmt.Sprintf("apiVersion: kigumi/v1\nname: %s\nversion: 0.1.0\nprovides: %s\nrequires: %s\napi:\n  openapi: /openapi.json\n%s", name, j(provides), j(requires), extra)
}

// gateAuth makes an echo auth provider anonymous: asked about every request,
// so it answers alice for all of them.
const gateAuth = "auth:\n  label: Gate\n  anonymous: true\n"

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

	alice := `{"apiVersion":"kigumi/v1","kind":"User","metadata":{"name":"alice","namespace":"default"},"spec":{"profile":{"displayName":"Alice"}},"relations":[{"type":"memberOf","targetRef":"group:default/dev"}]}`
	plug := func(name string, env map[string]string) string { return writePlugin(t, work, echo, name, env) }
	alpha := plug("alpha", map[string]string{"ECHO_MANIFEST": manifest("alpha", []string{"greet.v1"}, nil, "ui:\n  entry: /\n  nav:\n    label: Alpha\n")})
	beta := plug("beta", map[string]string{"ECHO_MANIFEST": manifest("beta", nil, []string{"greet.v1"}, "")})
	gate := plug("gate", map[string]string{"ECHO_MANIFEST": manifest("gate", []string{"auth.v1"}, nil, gateAuth), "ECHO_AUTH_SUB": "alice"})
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
  contractCheck: enforce
auth:
  users: catalog
plugins:
  - name: alpha
    run: %s
  - name: beta
    run: %s
  - name: gate
    run: %s
    trustRoot: true
  - name: people
    run: %s
    trustRoot: true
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
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode == 200 && strings.Contains(string(b), `"ok"`)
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

	// The contract check (enforce) replaces an answer outside the plugin's
	// API document, and counts it.
	resp, err = http.Get(base + "/api/alpha/not/documented")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 502 || !strings.Contains(string(body), `"contract_violation"`) {
		t.Errorf("undocumented API answer = %d %s, want 502 contract_violation", resp.StatusCode, body)
	}
	resp, err = http.Get(base + "/_kigumi/metrics")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if want := `kigumi_contract_violations_total{document="API /alpha",plugin="alpha"} 1`; !strings.Contains(string(body), want) {
		t.Errorf("metrics lack %s", want)
	}

	// Browsers call capabilities whose contract is for browsers, reaching
	// the provider's capability path; the rest are for plugins only.
	resp, err = http.Get(base + "/api/_cap/catalog.v1/entities/user/default/alice")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"name":"alice"`) {
		t.Errorf("browser catalog.v1 call = %d %s", resp.StatusCode, body)
	}
	resp, err = http.Get(base + "/api/_cap/greet.v1/hello")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 403 || !strings.Contains(string(body), `"capability_reserved"`) {
		t.Errorf("browser greet.v1 call = %d %s, want 403 capability_reserved", resp.StatusCode, body)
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
	list := cli("plugins", "list", "--server", base)
	for _, name := range []string{"alpha", "beta"} {
		found := false
		for _, line := range strings.Split(list, "\n") {
			if f := strings.Fields(line); len(f) == 5 && f[0] == name && f[3] == "ready" {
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

// trustRoot are the plugins the tests give auth.v1, permission.v1 or
// catalog.v1, which kigumi.yml must confirm as the trust root.
var trustRoot = []string{"gate", "guest", "perm", "people"}

// runCore starts kigumi on a config with pluginAccess enabled and the given
// plugin scripts (name -> script path, in order) and waits for health. It
// returns the base URL.
func runCore(t *testing.T, work, kigumi string, names []string, scripts map[string]string) string {
	t.Helper()
	addr := freeAddr(t)
	var sb strings.Builder
	fmt.Fprintf(&sb, "apiVersion: kigumi/v1\nserver:\n  listen: %s\n  contractCheck: enforce\npermissions:\n  pluginAccess: true\nplugins:\n", addr)
	for _, n := range names {
		fmt.Fprintf(&sb, "  - name: %s\n    run: %s\n", n, scripts[n])
		if slices.Contains(trustRoot, n) {
			sb.WriteString("    trustRoot: true\n")
		}
	}
	cfgPath := filepath.Join(work, "kigumi.yml")
	if err := os.WriteFile(cfgPath, []byte(sb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	cmd := exec.Command(kigumi, "run", "-c", cfgPath)
	cmd.Env = append(os.Environ(), "TMPDIR="+work)
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() {
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(20 * time.Second):
			cmd.Process.Kill()
			<-exited
		}
		if t.Failed() {
			t.Logf("kigumi output:\n%s", logs.String())
		}
	})
	base := "http://" + addr
	eventually(t, 10*time.Second, "/_kigumi/health 200", func() bool {
		resp, err := http.Get(base + "/_kigumi/health")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode == 200 && strings.Contains(string(b), `"ok"`)
	})
	return base
}

func status(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestPluginAccess(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end test skipped in short mode")
	}
	work, err := os.MkdirTemp("", "kgpa") // short path: unix socket limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(work) })
	kigumi, echo := filepath.Join(work, "kigumi"), filepath.Join(work, "echo")
	goBuild(t, kigumi, "./cmd/kigumi")
	goBuild(t, echo, "./internal/testplugin/echo")

	names := []string{"alpha", "beta", "gate", "perm"}
	scripts := func(permEnv map[string]string) map[string]string {
		nav := func(n, label string) string {
			return manifest(n, nil, nil, "ui:\n  entry: /\n  nav:\n    label: "+label+"\n")
		}
		return map[string]string{
			"alpha": writePlugin(t, work, echo, "alpha", map[string]string{"ECHO_MANIFEST": nav("alpha", "Alpha")}),
			"beta":  writePlugin(t, work, echo, "beta", map[string]string{"ECHO_MANIFEST": nav("beta", "Beta")}),
			"gate": writePlugin(t, work, echo, "gate", map[string]string{
				"ECHO_MANIFEST": manifest("gate", []string{"auth.v1"}, nil, gateAuth), "ECHO_AUTH_SUB": "alice"}),
			"perm": writePlugin(t, work, echo, "perm", permEnv),
		}
	}
	permManifest := manifest("perm", []string{"permission.v1"}, nil, "")

	t.Run("allow deny and cache", func(t *testing.T) {
		permLog := filepath.Join(work, "perm.log")
		base := runCore(t, work, kigumi, names, scripts(map[string]string{
			"ECHO_MANIFEST": permManifest, "ECHO_PERMISSION_DENY": "beta,gate", "ECHO_PERMISSION_LOG": permLog,
		}))
		calls := func() int {
			b, _ := os.ReadFile(permLog)
			return strings.Count(string(b), "\n")
		}

		if code, body := status(t, base+"/alpha/x"); code != 200 {
			t.Fatalf("allowed plugin: %d %s", code, body)
		}
		if code, body := status(t, base+"/api/alpha/x"); code != 200 {
			t.Fatalf("allowed plugin API: %d %s", code, body)
		}
		for _, p := range []string{"/beta/x", "/api/beta/x"} {
			if code, body := status(t, base+p); code != 403 {
				t.Errorf("GET %s = %d, want 403: %s", p, code, body)
			}
		}
		if code, body := status(t, base+"/gate/login"); code != 200 {
			t.Errorf("auth mount while denied: %d %s", code, body)
		}

		code, body := status(t, base+"/_kigumi/nav")
		if code != 200 || !strings.Contains(body, "Alpha") || strings.Contains(body, "Beta") {
			t.Errorf("nav = %d %s, want Alpha only", code, body)
		}

		// Everything asked so far is cached: no new authorize call.
		before := calls()
		if before == 0 {
			t.Fatal("the provider was never asked")
		}
		for _, p := range []string{"/alpha/y", "/api/alpha/y", "/beta/y"} {
			status(t, base+p)
		}
		if after := calls(); after != before {
			t.Errorf("authorize calls grew from %d to %d within the cache ttl", before, after)
		}
	})

	t.Run("provider failing", func(t *testing.T) {
		base := runCore(t, work, kigumi, names, scripts(map[string]string{
			"ECHO_MANIFEST": permManifest, "ECHO_PERMISSION_FAIL": "1",
		}))
		for _, p := range []string{"/alpha/x", "/api/alpha/x", "/_kigumi/nav"} {
			code, body := status(t, base+p)
			if code != 503 || !strings.Contains(body, "permission_unavailable") {
				t.Errorf("GET %s = %d, want 503 permission_unavailable: %s", p, code, body)
			}
		}
		if code, body := status(t, base+"/gate/login"); code != 200 {
			t.Errorf("auth mount with failing provider: %d %s", code, body)
		}
	})
}

func TestUIShell(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end test skipped in short mode")
	}
	work, err := os.MkdirTemp("", "kgui") // short path: unix socket limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(work) })
	kigumi, echo := filepath.Join(work, "kigumi"), filepath.Join(work, "echo")
	goBuild(t, kigumi, "./cmd/kigumi")
	goBuild(t, echo, "./internal/testplugin/echo")

	// gate logs alice in by its session cookie; guest answers {"guest": true}
	// to its cookie, and to the bearer token "guest", which core must refuse:
	// a request with credentials is never let in as a guest.
	names := []string{"gate", "guest", "shell", "perm"} // perm: runCore turns pluginAccess on
	base := runCore(t, work, kigumi, names, map[string]string{
		"gate": writePlugin(t, work, echo, "gate", map[string]string{
			"ECHO_MANIFEST": manifest("gate", []string{"auth.v1"}, nil,
				"mount: /auth\nui:\n  entry: /login\n  logout: /logout\nauth:\n  label: Sign in with Gate\n  cookies: [gate_s]\n"),
			"ECHO_AUTH_SUB": "alice", "ECHO_AUTH_COOKIE": "gate_s"}),
		"guest": writePlugin(t, work, echo, "guest", map[string]string{
			"ECHO_MANIFEST":   manifest("guest", []string{"auth.v1"}, nil, "ui:\n  entry: /\nauth:\n  label: Continue as guest\n  cookies: [guest_s]\n"),
			"ECHO_AUTH_GUEST": "1", "ECHO_AUTH_COOKIE": "guest_s", "ECHO_AUTH_BEARER": "guest"}),
		"shell": writePlugin(t, work, echo, "shell", map[string]string{
			"ECHO_MANIFEST": manifest("shell", []string{"ui.v1"}, nil, "mount: /home\nui:\n  entry: /\n"),
			"ECHO_UI":       "1"}),
		"perm": writePlugin(t, work, echo, "perm", map[string]string{
			"ECHO_MANIFEST": manifest("perm", []string{"permission.v1"}, nil, ""), "ECHO_PERMISSION_DENY": ""}),
	})

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	get := func(path string, hdr map[string]string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequest("GET", base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}

	if resp, _ := get("/", nil); resp.StatusCode != 302 || resp.Header.Get("Location") != "/home/" {
		t.Errorf("GET / = %d Location %q, want 302 /home/", resp.StatusCode, resp.Header.Get("Location"))
	}

	resp, body := get("/_kigumi/ui/kit.css", map[string]string{"Cookie": "s=1"})
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/css" {
		t.Fatalf("kit.css = %d %q: %s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	if strings.Contains(body, "Cookie") || strings.Contains(body, "X-Kigumi-Identity") {
		t.Errorf("shell received credentials: %s", body)
	}
	if resp.Header.Get("Set-Cookie") != "" || resp.Header.Get("X-Secret") != "" {
		t.Errorf("provider headers leaked: %v", resp.Header)
	}
	if resp, _ := get("/_kigumi/ui/kit.css", map[string]string{"If-None-Match": `"e1"`}); resp.StatusCode != 304 {
		t.Errorf("conditional kit.css = %d, want 304", resp.StatusCode)
	}

	type meResp struct {
		User *struct {
			Sub   string
			Guest bool
		}
		Logins []struct{ Name, Label, Href string }
		Login  *string
		Logout *string
	}
	me := func(hdr map[string]string) (meResp, string) {
		t.Helper()
		resp, body := get("/_kigumi/me", hdr)
		var m meResp
		if err := json.Unmarshal([]byte(body), &m); err != nil || resp.StatusCode != 200 {
			t.Fatalf("/_kigumi/me = %d %s", resp.StatusCode, body)
		}
		return m, body
	}
	str := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		return *p
	}
	alice := map[string]string{"Cookie": "gate_s=1; theme=dark"}
	guest := map[string]string{"Cookie": "guest_s=1"}

	// Nobody logged in: two logins and a shell, so login is the chooser.
	m, body := me(nil)
	if m.User != nil || str(m.Login) != "/home/login" || m.Logout != nil || len(m.Logins) != 2 ||
		m.Logins[0].Name != "gate" || m.Logins[0].Label != "Sign in with Gate" || m.Logins[0].Href != "/auth/login" ||
		m.Logins[1].Name != "guest" || m.Logins[1].Href != "/guest/" {
		t.Errorf("anonymous /_kigumi/me = %s", body)
	}
	if m, body = me(alice); m.User == nil || m.User.Sub != "user:default/alice" || m.User.Guest || str(m.Logout) != "/auth/logout" {
		t.Errorf("alice /_kigumi/me = %s", body)
	}
	if m, body = me(guest); m.User == nil || m.User.Sub != "user:default/guest" || !m.User.Guest || m.Logout != nil {
		t.Errorf("guest /_kigumi/me = %s", body)
	}

	// Unauthenticated UI requests go to the chooser, which stays reachable,
	// like every auth provider's mount.
	if resp, _ := get("/home/x?a=1", nil); resp.StatusCode != 302 || resp.Header.Get("Location") != "/home/login?next=%2Fhome%2Fx%3Fa%3D1" {
		t.Errorf("anonymous /home/x = %d Location %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, body := get("/api/home/x", nil); resp.StatusCode != 401 {
		t.Errorf("anonymous /api/home/x = %d %s", resp.StatusCode, body)
	}
	for _, path := range []string{"/home/login", "/auth/login", "/guest/", "/api/guest/x"} {
		if resp, body := get(path, nil); resp.StatusCode != 200 || strings.Contains(body, "X-Kigumi-Identity") {
			t.Errorf("anonymous %s = %d %s", path, resp.StatusCode, body)
		}
	}

	// Signed-in requests reach plugins, without the gate's session cookie
	// except on the gate itself; a guest is let in, not redirected.
	echoed := func(path string, hdr map[string]string) map[string][]string {
		t.Helper()
		resp, body := get(path, hdr)
		var e struct{ Headers map[string][]string }
		if err := json.Unmarshal([]byte(body), &e); err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s = %d %s", path, resp.StatusCode, body)
		}
		return e.Headers
	}
	if h := echoed("/home/x", alice); strings.Join(h["Cookie"], "|") != "theme=dark" || len(h["X-Kigumi-Identity"]) != 1 {
		t.Errorf("shell got Cookie %q, identity %v", h["Cookie"], h["X-Kigumi-Identity"])
	}
	if h := echoed("/auth/x", alice); strings.Join(h["Cookie"], "|") != "gate_s=1; theme=dark" {
		t.Errorf("gate got Cookie %q", h["Cookie"])
	}
	if h := echoed("/home/x", guest); len(h["X-Kigumi-Identity"]) != 1 {
		t.Errorf("guest not let in: %v", h)
	}
	if resp, body := get("/api/home/x", map[string]string{"Authorization": "Bearer guest"}); resp.StatusCode != 401 {
		t.Errorf("credentials let in as a guest: /api/home/x = %d %s", resp.StatusCode, body)
	}
}

func TestManyProviders(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end test skipped in short mode")
	}
	work, err := os.MkdirTemp("", "kgmp") // short path: unix socket limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(work) })
	kigumi, echo := filepath.Join(work, "kigumi"), filepath.Join(work, "echo")
	goBuild(t, kigumi, "./cmd/kigumi")
	goBuild(t, echo, "./internal/testplugin/echo")

	// agg comes first in kigumi.yml but must be configured after both sources.
	names := []string{"agg", "src-a", "gate", "src-b", "perm"} // perm: runCore turns pluginAccess on
	source := func(n string) string {
		return writePlugin(t, work, echo, n, map[string]string{"ECHO_MANIFEST": manifest(n, []string{"catalog-source.v1"}, nil, "")})
	}
	base := runCore(t, work, kigumi, names, map[string]string{
		"agg": writePlugin(t, work, echo, "agg", map[string]string{
			"ECHO_MANIFEST": manifest("agg", nil, []string{"catalog-source.v1"}, "mount: /agg\n"), "ECHO_RELAY": "1"}),
		"src-a": source("src-a"),
		"src-b": source("src-b"),
		"gate": writePlugin(t, work, echo, "gate", map[string]string{
			"ECHO_MANIFEST": manifest("gate", []string{"auth.v1"}, nil, gateAuth), "ECHO_AUTH_SUB": "alice"}),
		"perm": writePlugin(t, work, echo, "perm", map[string]string{
			"ECHO_MANIFEST": manifest("perm", []string{"permission.v1"}, nil, ""), "ECHO_PERMISSION_DENY": ""}),
	})

	var order []string
	_, body := status(t, base+"/_kigumi/plugins")
	var ss []state
	if err := json.Unmarshal([]byte(body), &ss); err != nil {
		t.Fatalf("plugins: %v: %s", err, body)
	}
	for _, s := range ss {
		if s.Name == "agg" || strings.HasPrefix(s.Name, "src-") {
			order = append(order, s.Name)
		}
	}
	if got := strings.Join(order, ","); got != "src-a,src-b,agg" {
		t.Errorf("configuration order %s, want src-a,src-b,agg", got)
	}

	// Discovery and calls go through agg, which relays them with its token.
	code, body := status(t, base+"/agg/relay/_kigumi/providers/catalog-source.v1")
	want := `{"items":[{"name":"src-a","title":"src-a","status":"ready","mount":"/src-a","isolation":"kit"},{"name":"src-b","title":"src-b","status":"ready","mount":"/src-b","isolation":"kit"}]}`
	if code != 200 || strings.TrimSpace(body) != want {
		t.Errorf("discovery = %d %s, want %s", code, body, want)
	}
	for _, src := range []string{"src-a", "src-b"} {
		code, body := status(t, base+"/agg/relay/_kigumi/cap/catalog-source.v1@"+src+"/documents?x=1")
		var e struct {
			Plugin, Path, Query string
			Headers             map[string][]string
		}
		if err := json.Unmarshal([]byte(body), &e); err != nil || code != 200 {
			t.Fatalf("call %s = %d %s", src, code, body)
		}
		if e.Plugin != src || e.Path != "/_kigumi/cap/catalog-source.v1/documents" || e.Query != "x=1" {
			t.Errorf("call %s reached %q at %q?%s", src, e.Plugin, e.Path, e.Query)
		}
		if got := e.Headers["X-Kigumi-Caller"]; len(got) != 1 || got[0] != "agg" {
			t.Errorf("call %s: X-Kigumi-Caller = %v", src, got)
		}
	}
	errs := []struct {
		path, code string
		status     int
	}{
		{"/agg/relay/_kigumi/cap/catalog-source.v1/documents", "provider_required", 400},
		{"/agg/relay/_kigumi/cap/catalog-source.v1@gate/documents", "capability_not_found", 404},
		{"/api/_cap/catalog-source.v1@src-a/documents", "capability_reserved", 403},
	}
	for _, tt := range errs {
		if code, body := status(t, base+tt.path); code != tt.status || !strings.Contains(body, tt.code) {
			t.Errorf("GET %s = %d %s, want %d %s", tt.path, code, body, tt.status, tt.code)
		}
	}
}

// TestEnvOnlyConfig runs core with no config file: KIGUMI__ variables
// alone set every key, a plugin's mount and secret file too.
func TestEnvOnlyConfig(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end test skipped in short mode")
	}
	work, err := os.MkdirTemp("", "kgenv") // short path: unix socket limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(work) })
	kigumi := filepath.Join(work, "kigumi")
	echo := filepath.Join(work, "echo")
	goBuild(t, kigumi, "./cmd/kigumi")
	goBuild(t, echo, "./internal/testplugin/echo")
	alpha := writePlugin(t, work, echo, "alpha", map[string]string{"ECHO_MANIFEST": manifest("alpha", nil, nil, "")})
	gate := writePlugin(t, work, echo, "gate", map[string]string{"ECHO_MANIFEST": manifest("gate", []string{"auth.v1"}, nil, gateAuth), "ECHO_AUTH_SUB": "alice"})
	mount := filepath.Join(work, "mount")
	if err := os.WriteFile(mount, []byte("/from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	addr := freeAddr(t)
	vars := []string{
		"TMPDIR=" + work,
		"KIGUMI__SERVER__LISTEN=" + addr,
		"KIGUMI__SERVER__DATA_DIR=" + filepath.Join(work, "data"),
		"KIGUMI__PLUGINS__GATE__RUN=" + gate,
		"KIGUMI__PLUGINS__GATE__TRUST_ROOT=true",
		"KIGUMI__PLUGINS__ALPHA__RUN=" + alpha,
		"KIGUMI__PLUGINS__ALPHA__MOUNT_FILE=" + mount,
	}
	// Run where there is no kigumi.yml: the default path is missing.
	var logs bytes.Buffer
	cmd := exec.Command(kigumi, "run")
	cmd.Dir = work
	cmd.Env = append(os.Environ(), vars...)
	cmd.Stdout, cmd.Stderr = &logs, &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() {
		cmd.Process.Kill()
		<-exited
		if t.Failed() {
			t.Logf("kigumi output:\n%s", logs.String())
		}
	})

	base := "http://" + addr
	eventually(t, 10*time.Second, "/from-file/x reaches alpha", func() bool {
		resp, err := http.Get(base + "/from-file/x")
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		var e struct{ Plugin string }
		return resp.StatusCode == 200 && json.NewDecoder(resp.Body).Decode(&e) == nil && e.Plugin == "alpha"
	})
	if !strings.Contains(logs.String(), "KIGUMI__PLUGINS__ALPHA__MOUNT_FILE") || strings.Contains(logs.String(), "/from-file\\n") {
		t.Error("the variables' names are not logged at start")
	}

	show := exec.Command(kigumi, "config", "show", "--origin")
	show.Dir = work
	show.Env = cmd.Env
	out, err := show.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "mount: <redacted> # KIGUMI__PLUGINS__ALPHA__MOUNT_FILE ("+mount+")") {
		t.Errorf("config show (%v):\n%s", err, out)
	}
}
