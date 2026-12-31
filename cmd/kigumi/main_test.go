package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRun(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{"version", []string{"version"}, 0, "kigumi dev\n", ""},
		{"help", []string{"--help"}, 0, usage(), ""},
		{"help, short", []string{"-h"}, 0, usage(), ""},
		{"help command", []string{"help"}, 0, usage(), ""},
		{"no args", nil, 2, "", "usage:"},
		{"unknown command", []string{"bogus"}, 2, "", "usage:"},
		{"plugins no subcommand", []string{"plugins"}, 2, "", "usage:"},
		{"plugins unknown subcommand", []string{"plugins", "x"}, 2, "", "usage:"},
		{"validate bad flag", []string{"validate", "--nope"}, 2, "", "flag provided but not defined"},
		{"validate extra arg", []string{"validate", "x"}, 2, "", "usage:"},
		{"run bad flag", []string{"run", "--nope"}, 2, "", "flag provided but not defined"},
		{"run missing config", []string{"run", "-c", "/nonexistent/kigumi.yml"}, 1, "", "read config"},
		{"run missing config, long flag", []string{"run", "--config", "/nonexistent/kigumi.yml"}, 1, "", "read config"},
		{"plugin list bad flag", []string{"plugin", "list", "--nope"}, 2, "", "flag provided but not defined"},
		{"run bad log level", []string{"run", "--log-level", "loud"}, 2, "", `--log-level must be debug, info, warn or error, got "loud"`},
		{"plugin list missing config", []string{"plugin", "list", "--config", "/nonexistent/kigumi.yml"}, 1, "", "read config"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)
			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d", code, tt.wantCode)
			}
			if stdout.String() != tt.wantStdout {
				t.Errorf("stdout = %q, want %q", stdout.String(), tt.wantStdout)
			}
			if !strings.Contains(stderr.String(), tt.wantStderr) {
				t.Errorf("stderr = %q, want to contain %q", stderr.String(), tt.wantStderr)
			}
		})
	}
}

// writeProject writes kigumi.yml and, per plugin, a fake binary plus optional plugin.yml.
func writeProject(t *testing.T, cfgBody string, manifests map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, m := range manifests {
		pd := filepath.Join(dir, name)
		if err := os.MkdirAll(pd, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pd, name), nil, 0o755); err != nil {
			t.Fatal(err)
		}
		if m != "" {
			if err := os.WriteFile(filepath.Join(pd, "plugin.yml"), []byte(m), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	path := filepath.Join(dir, "kigumi.yml")
	if err := os.WriteFile(path, []byte("apiVersion: kigumi/v1\n"+cfgBody), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func mf(name, extra string) string {
	return fmt.Sprintf("apiVersion: kigumi/v1\nname: %s\nversion: 1.0.0\n%s", name, extra)
}

func TestValidate(t *testing.T) {
	plugins := "plugins:\n  - name: a\n    run: ./a/a\n  - name: b\n    run: ./b/b\n"
	// withG adds "g", an anonymous auth.v1 provider standing for auth-guest.
	withG := plugins + "  - name: g\n    run: ./g/g\n    trustRoot: true\n"
	// rootA is withG with a in the trust root too, for a providing
	// catalog.v1 or permission.v1.
	rootA := strings.Replace(withG, "run: ./a/a\n", "run: ./a/a\n    trustRoot: true\n", 1)
	tests := []struct {
		name       string
		cfg        string
		manifests  map[string]string
		wantCode   int
		wantStdout []string
		wantStderr []string
	}{
		{"valid", withG,
			map[string]string{"a": mf("a", "provides: [x.v1]\n"), "b": mf("b", "requires: [x.v1]\n")},
			0, []string{"ok"}, nil},
		{"config error", "plugins: []\n", nil,
			1, nil, []string{"at least one plugin is required"}},
		{"unmet requirement", withG,
			map[string]string{"a": mf("a", ""), "b": mf("b", "requires: [x.v1]\n")},
			1, nil, []string{"x.v1"}},
		{"manifest invalid", withG,
			map[string]string{"a": "apiVersion: kigumi/v1\nname: a\n", "b": mf("b", "")},
			1, nil, []string{"a"}},
		{"manifest under its default name", withG,
			map[string]string{"a": mf("zzz", ""), "b": mf("b", "")},
			0, []string{"ok"}, nil},
		{"picker source without picker.v1", withG + "pickers:\n  user: {source: a/entity}\n",
			map[string]string{"a": mf("a", ""), "b": mf("b", "")},
			1, nil, []string{"pickers.user: plugin a does not provide picker.v1"}},
		{"picker source with picker.v1", withG + "pickers:\n  user: {source: a/entity}\n",
			map[string]string{"a": mf("a", "provides: [picker.v1]\n"), "b": mf("b", "")},
			0, []string{"ok"}, nil},
		{"plugin config schema violation", "plugins:\n  - name: a\n    run: ./a/a\n    config:\n      n: x\n",
			map[string]string{"a": mf("a", "configSchema:\n  type: object\n  properties:\n    n:\n      type: integer\n")},
			1, nil, []string{"plugin a"}},
		{"no auth plugin", plugins,
			map[string]string{"a": mf("a", ""), "b": mf("b", "")},
			1, nil, []string{"no auth plugin configured: add an auth plugin, e.g. auth-basic, auth-oidc or auth-guest"}},
		{"auth.guest removed", "auth:\n  guest: true\n" + withG, nil,
			1, nil, []string{"auth.guest was removed", "install the auth-guest plugin"}},
		{"auth provider without auth section", plugins + "  - name: g\n    run: ./g/g\n",
			map[string]string{"a": mf("a", ""), "b": mf("b", ""), "g": mf("g", "provides: [auth.v1]\n")},
			1, nil, []string{"auth: is required for auth.v1 providers"}},
		{"users catalog without provider", "auth:\n  users: catalog\n" + withG,
			map[string]string{"a": mf("a", ""), "b": mf("b", "")},
			1, nil, []string{"auth.users is catalog but no plugin provides catalog.v1"}},
		{"users catalog with provider", "auth:\n  users: catalog\n" + rootA,
			map[string]string{"a": mf("a", "provides: [catalog.v1]\n"), "b": mf("b", "")},
			0, []string{"ok"}, nil},
		{"plugin access without provider", "permissions:\n  pluginAccess: true\n" + withG,
			map[string]string{"a": mf("a", ""), "b": mf("b", "")},
			1, nil, []string{"permissions.pluginAccess is true but no plugin provides permission.v1"}},
		{"plugin access with provider", "permissions:\n  pluginAccess: true\n" + rootA,
			map[string]string{"a": mf("a", "provides: [permission.v1]\n"), "b": mf("b", "")},
			0, []string{"ok"}, nil},
		{"trust root unconfirmed", plugins + "  - name: g\n    run: ./g/g\n",
			map[string]string{"a": mf("a", ""), "b": mf("b", "")},
			1, nil, []string{"plugin g provides auth.v1, so it is in the trust root", "Set trustRoot: true on it"}},
		{"trust root claimed", strings.Replace(withG, "run: ./b/b\n", "run: ./b/b\n    trustRoot: true\n", 1),
			map[string]string{"a": mf("a", ""), "b": mf("b", "")},
			1, nil, []string{"plugin b: trustRoot is only for plugins that provide auth.v1, permission.v1, catalog.v1"}},
		{"delegation narrows", strings.Replace(rootA, "run: ./b/b\n", "run: ./b/b\n    delegation: {catalog.v1: [catalog.entity.read]}\n", 1),
			map[string]string{"a": mf("a", "provides: [catalog.v1]\n"), "b": mf("b", "requires: [catalog.v1]\ndelegation: {catalog.v1: [catalog.entity.read, catalog.entity.discover]}\n")},
			0, []string{"ok"}, nil},
		{"delegation widens", strings.Replace(rootA, "run: ./b/b\n", "run: ./b/b\n    delegation: {catalog.v1: [catalog.problems.read]}\n", 1),
			map[string]string{"a": mf("a", "provides: [catalog.v1]\n"), "b": mf("b", "requires: [catalog.v1]\ndelegation: {catalog.v1: [catalog.entity.read]}\n")},
			1, nil, []string{"plugins.b.delegation.catalog.v1: catalog.problems.read is more than the manifest takes (catalog.entity.read): kigumi.yml only narrows"}},
		{"delegation of a capability not used", strings.Replace(withG, "run: ./b/b\n", "run: ./b/b\n    delegation: {catalog.v1: [catalog.entity.read]}\n", 1),
			map[string]string{"a": mf("a", ""), "b": mf("b", "")},
			1, nil, []string{"plugins.b.delegation.catalog.v1: the plugin neither requires nor uses catalog.v1"}},
		{"declared delegation notes the undeclared", "permissions:\n  delegation: declared\n" + rootA,
			map[string]string{"a": mf("a", "provides: [catalog.v1]\n"), "b": mf("b", "requires: [catalog.v1]\n")},
			0, []string{"note: plugin b declares no delegation for catalog.v1", "ok"}, nil},
		{"manifest unavailable skips graph", plugins,
			map[string]string{"a": mf("a", ""), "b": ""},
			0, []string{"note: graph not checked, manifest unavailable for: b", "ok"}, nil},
		{"external plugin unavailable", "plugins:\n  - name: a\n    run: ./a/a\n  - name: ext\n    url: http://ext:1\n    token: t\n",
			map[string]string{"a": mf("a", "requires: [nothing.v1]\n")},
			0, []string{"note: graph not checked, manifest unavailable for: ext", "ok"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if strings.Contains(tt.cfg, "./g/g") && tt.manifests != nil && tt.manifests["g"] == "" {
				tt.manifests["g"] = mf("g", "provides: [auth.v1]\nauth:\n  label: Guest\n  anonymous: true\n")
			}
			path := writeProject(t, tt.cfg, tt.manifests)
			var stdout, stderr bytes.Buffer
			code := run([]string{"validate", "-c", path}, &stdout, &stderr)
			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d\nstdout: %s\nstderr: %s", code, tt.wantCode, stdout.String(), stderr.String())
			}
			for _, w := range tt.wantStdout {
				if !strings.Contains(stdout.String(), w) {
					t.Errorf("stdout = %q, want to contain %q", stdout.String(), w)
				}
			}
			for _, w := range tt.wantStderr {
				if !strings.Contains(stderr.String(), w) {
					t.Errorf("stderr = %q, want to contain %q", stderr.String(), w)
				}
			}
			if tt.wantCode != 0 && strings.Contains(stdout.String(), "ok") {
				t.Errorf("stdout must not say ok on failure: %q", stdout.String())
			}
		})
	}
}

func coreStub(t *testing.T, authStatus string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/_kigumi/plugins", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `[{"name":"catalog","mount":"/catalog","version":"1.2.0","status":"ready","optional":["permission.v1","x.v1"]},{"name":"auth","mount":"/auth","version":"0.1.0","status":%q}]`, authStatus)
	})
	mux.HandleFunc("/_kigumi/health", func(w http.ResponseWriter, r *http.Request) {
		if authStatus == "unhealthy" { // sign-in down: core can take no traffic
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestPluginsList(t *testing.T) {
	srv := coreStub(t, "ready")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"plugin", "list", "--server", srv.URL}, &stdout, &stderr); code != 0 {
		t.Fatalf("code = %d, stderr %s", code, stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("output = %q", stdout.String())
	}
	if f := strings.Fields(lines[0]); strings.Join(f, " ") != "NAME MOUNT VERSION STATUS OPTIONAL" {
		t.Errorf("header = %q", lines[0])
	}
	if f := strings.Fields(lines[1]); strings.Join(f, " ") != "catalog /catalog 1.2.0 ready permission.v1,x.v1" {
		t.Errorf("row = %q", lines[1])
	}
	if f := strings.Fields(lines[2]); strings.Join(f, " ") != "auth /auth 0.1.0 ready -" {
		t.Errorf("row = %q", lines[2])
	}
}

func TestPluginsListUnreachable(t *testing.T) {
	srv := coreStub(t, "ready")
	addr := srv.URL
	srv.Close()
	var stdout, stderr bytes.Buffer
	if code := run([]string{"plugin", "list", "--server", addr}, &stdout, &stderr); code != 1 {
		t.Errorf("code = %d, want 1", code)
	}
	if stderr.Len() == 0 {
		t.Error("want error on stderr")
	}
}

// A core that answers something else than the plugin list is an error.
func TestPluginsListBadAnswer(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"status", `{}`, http.StatusUnauthorized, "error: core answered 401 Unauthorized"},
		{"not JSON", `<html>`, http.StatusOK, "error: decode response:"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				fmt.Fprint(w, tt.body)
			}))
			defer srv.Close()
			var stdout, stderr bytes.Buffer
			if code := run([]string{"plugin", "list", "--server", srv.URL}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), tt.want) {
				t.Errorf("exit %d, stderr %q, want %q", code, stderr.String(), tt.want)
			}
		})
	}
}

// --config derives the address from server.listen.
func TestPluginsAddrFromConfig(t *testing.T) {
	srv := coreStub(t, "ready")
	path := writeProject(t, "server:\n  listen: "+strings.TrimPrefix(srv.URL, "http://")+"\nplugins:\n  - name: a\n    run: ./a/a\n", nil)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"plugin", "list", "--config", path}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "catalog") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}

func TestPluginsHealth(t *testing.T) {
	tests := []struct {
		name, authStatus string
		wantCode         int
		wantLines        []string
	}{
		{"all ready", "ready", 0, []string{"catalog ready", "auth ready"}},
		{"one degraded", "degraded", 0, []string{"catalog ready", "auth degraded"}},
		{"core not ready", "unhealthy", 1, []string{"catalog ready", "auth unhealthy"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := coreStub(t, tt.authStatus)
			var stdout, stderr bytes.Buffer
			if code := run([]string{"plugin", "health", "--server", srv.URL}, &stdout, &stderr); code != tt.wantCode {
				t.Fatalf("code = %d, want %d, stderr %s", code, tt.wantCode, stderr.String())
			}
			lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
			if len(lines) != len(tt.wantLines) {
				t.Fatalf("stdout = %q", stdout.String())
			}
			for i, l := range lines {
				if got := strings.Join(strings.Fields(l), " "); got != tt.wantLines[i] {
					t.Errorf("line %d = %q, want %q", i, got, tt.wantLines[i])
				}
			}
		})
	}
	t.Run("unreachable", func(t *testing.T) {
		srv := coreStub(t, "ready")
		addr := srv.URL
		srv.Close()
		var stdout, stderr bytes.Buffer
		if code := run([]string{"plugin", "health", "--server", addr}, &stdout, &stderr); code != 1 {
			t.Errorf("code = %d, want 1", code)
		}
		if stderr.Len() == 0 {
			t.Error("want error on stderr")
		}
	})
}

func TestResolveAddr(t *testing.T) {
	dir := t.TempDir()
	write := func(listen string) string {
		p := filepath.Join(dir, strings.NewReplacer(":", "_", ".", "_").Replace(listen)+".yml")
		body := fmt.Sprintf("apiVersion: kigumi/v1\nserver:\n  listen: %q\nplugins:\n  - name: a\n    run: ./a\n", listen)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	tests := []struct {
		name, cfg, want string
	}{
		{"config empty host", write(":9090"), "http://127.0.0.1:9090"},
		{"config with host", write("10.0.0.5:9091"), "http://10.0.0.5:9091"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveAddr(tt.cfg)
			if err != nil || got != tt.want {
				t.Errorf("resolveAddr = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestServe(t *testing.T) {
	ext := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_kigumi/manifest" {
			fmt.Fprint(w, mf("p", "provides: [auth.v1]\nauth:\n  label: P\n"))
		}
	}))
	defer ext.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := ln.Addr().String()
	ln.Close()
	path := writeProject(t, fmt.Sprintf("server:\n  listen: %s\nplugins:\n  - name: p\n    url: %s\n    token: t\n    trustRoot: true\n", listen, ext.URL), nil)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	var stderr bytes.Buffer
	go func() { done <- runCmd(ctx, []string{"-c", path}, io.Discard, &stderr) }()

	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get("http://" + listen + "/_kigumi/plugins")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("core never served: %v\n%s", err, stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("exit code = %d\n%s", code, stderr.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not return after cancel")
	}
}

func TestServeBootError(t *testing.T) {
	ext := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, mf("p", ""))
	}))
	defer ext.Close()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	free.Close()
	path := writeProject(t, "server:\n  listen: "+addr+"\nplugins:\n  - name: p\n    url: "+ext.URL+"\n    token: t\ntelemetry:\n  metrics:\n    tokenFile: "+filepath.Join(t.TempDir(), "none")+"\n", nil)
	var stderr bytes.Buffer
	if code := runCmd(context.Background(), []string{"-c", path}, io.Discard, &stderr); code != 1 {
		t.Errorf("code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "telemetry.metrics.tokenFile") {
		t.Errorf("stderr = %q", stderr.String())
	}
	// serve listened before the failed boot; it must have closed the server.
	if conn, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		conn.Close()
		t.Errorf("%s still accepts connections after serve returned", addr)
	}
}

func TestServeListenErrorBeforeBoot(t *testing.T) {
	var manifestHits atomic.Int32
	ext := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		manifestHits.Add(1)
		fmt.Fprint(w, mf("p", ""))
	}))
	defer ext.Close()
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	path := writeProject(t, fmt.Sprintf("server:\n  listen: %s\nplugins:\n  - name: p\n    url: %s\n    token: t\n", busy.Addr(), ext.URL), nil)
	var stderr bytes.Buffer
	if code := runCmd(context.Background(), []string{"-c", path}, io.Discard, &stderr); code != 1 {
		t.Errorf("code = %d, want 1", code)
	}
	if manifestHits.Load() != 0 {
		t.Errorf("plugin was contacted %d times before the listen error", manifestHits.Load())
	}
}

func TestValidateStrictAndManifest(t *testing.T) {
	guest := mf("g", "provides: [auth.v1]\nauth:\n  label: Guest\n  anonymous: true\n")
	ext := "  - name: ext\n    url: http://ext:1\n    token: t\n"
	schema := "configSchema:\n  type: object\n  additionalProperties: false\n  properties:\n    n: {type: integer}\n"
	for _, tt := range []struct {
		name, cfg, args string
		manifests       map[string]string
		code            int
		want            string
	}{
		{"unchecked is a note", "plugins:\n  - name: g\n    run: ./g/g\n    trustRoot: true\n" + ext, "", map[string]string{"g": guest}, 0, "note: graph not checked, manifest unavailable for: ext"},
		{"unchecked fails strict", "plugins:\n  - name: g\n    run: ./g/g\n    trustRoot: true\n" + ext, "-strict", map[string]string{"g": guest}, 1, "manifest unavailable for: ext"},
		{"external with a manifest", "plugins:\n  - name: g\n    run: ./g/g\n    trustRoot: true\n" + ext + "    manifest: ./ext/plugin.yml\n    config: {n: 1}\n", "-strict",
			map[string]string{"g": guest, "ext": mf("ext", schema)}, 0, "ok"},
		{"external config checked", "plugins:\n  - name: g\n    run: ./g/g\n    trustRoot: true\n" + ext + "    manifest: ./ext/plugin.yml\n    config: {n: x}\n", "-strict",
			map[string]string{"g": guest, "ext": mf("ext", schema)}, 1, "plugin ext"},
		{"manifest file missing", "plugins:\n  - name: g\n    run: ./g/g\n    trustRoot: true\n" + ext + "    manifest: ./nope.yml\n", "",
			map[string]string{"g": guest}, 1, "nope.yml"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := writeProject(t, tt.cfg, tt.manifests)
			args := []string{"validate", "-c", path}
			if tt.args != "" {
				args = append(args, tt.args)
			}
			var stdout, stderr bytes.Buffer
			code := run(args, &stdout, &stderr)
			if out := stdout.String() + stderr.String(); code != tt.code || !strings.Contains(out, tt.want) {
				t.Errorf("exit %d, want %d; output %q, want %q", code, tt.code, out, tt.want)
			}
		})
	}
}

// Help asked for goes to stdout and is no failure; a bad flag is.
func TestHelp(t *testing.T) {
	for _, args := range [][]string{
		{"help", "validate"}, {"validate", "--help"}, {"run", "-h"}, {"schema", "--help"},
		{"help", "plugin", "list"}, {"help", "catalog"}, {"catalog", "--help"}, {"catalog", "schema", "--help"},
		{"help", "catalog", "validate"}, {"audit", "verify", "--help"}, {"help", "audit", "verify"},
		{"audit", "--help"}, {"audit", "query", "--help"}, {"help", "audit", "export"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "usage") || stderr.Len() > 0 {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, stdout.String(), stderr.String())
		}
	}
	// Long flags are written with --; -c stays short.
	var stdout, stderr bytes.Buffer
	run([]string{"validate", "-h"}, &stdout, &stderr)
	for _, want := range []string{"  --strict\n", "  --config string\n", "  -c string\n"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("validate -h lacks %q: %s", want, stdout.String())
		}
	}
	stdout.Reset()
	if code := run([]string{"help", "bogus"}, &stdout, &stderr); code != 2 || stdout.Len() > 0 {
		t.Errorf("help bogus: exit %d, stdout %q", code, stdout.String())
	}
}

// Help asked for anywhere shows help and runs nothing, after a command's
// arguments too, as the docs' commands are checked by asking for it.
func TestHelpAnywhere(t *testing.T) {
	for _, args := range [][]string{
		{"plugin", "status", "core", "--help"},
		{"audit", "hold", "release", "--help"},
		{"audit", "hold", "release", "hold-1", "--reason", "x", "--help"},
		{"audit", "restriction", "create", "-h"},
		{"audit", "restriction", "lift", "restriction-1", "--help"},
		{"audit", "verify", "/nonexistent", "--help"},
	} {
		var out, errOut bytes.Buffer
		if code := run(args, &out, &errOut); code != 0 || !strings.Contains(out.String(), "usage") || errOut.Len() != 0 {
			t.Errorf("%v: %d %q %q", args, code, out.String(), errOut.String())
		}
	}
}

// A command run with the same writer for both isn't asked for help.
func TestSameWriter(t *testing.T) {
	var out bytes.Buffer
	if code := run([]string{"version"}, &out, &out); code != 0 || !strings.HasPrefix(out.String(), "kigumi ") || strings.Contains(out.String(), "flags") {
		t.Errorf("%d %q", code, out.String())
	}
	out.Reset()
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	if _, ok := parse(fs, nil, "usage", &out, &out); !ok || out.Len() > 0 {
		t.Errorf("taken for help: %q", out.String())
	}
}
