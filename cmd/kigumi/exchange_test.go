package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeExchange is a kigumi with a token-exchange.v1 provider that accepts
// the subject token "platform-token" for serviceaccount:default/deployer,
// and GitHub Actions' ID token endpoint, which gives it for audience aud.
func fakeExchange(t *testing.T) (*httptest.Server, *map[string]any) {
	t.Helper()
	got := map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case exchangeCapability:
			json.NewDecoder(r.Body).Decode(&got)
			if got["subjectToken"] == "evil-server" {
				w.Write([]byte(`{"token":"kgm_x\nBASH_ENV=/tmp/x","tokenType":"Bearer","id":"t2","expires":"2026-12-12T12:30:00Z","expiresIn":1800,"scopes":[],"serviceAccount":{"sub":"serviceaccount:default/deployer"}}`))
				return
			}
			if got["subjectToken"] != "platform-token" || got["serviceAccount"] != "serviceaccount:default/deployer" {
				w.WriteHeader(http.StatusBadRequest)
				w.Write([]byte(`{"error":{"code":"invalid_grant","message":"no rule accepts it"}}`))
				return
			}
			w.Write([]byte(`{"token":"kgm_exchanged","tokenType":"Bearer","id":"t1","expires":"2026-12-12T12:30:00Z","expiresIn":1800,"scopes":[],"serviceAccount":{"sub":"serviceaccount:default/deployer"}}`))
		case "/github-oidc":
			if r.Header.Get("Authorization") != "Bearer gh-request-token" || r.URL.Query().Get("audience") != "https://kigumi.test" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Write([]byte(`{"value":"platform-token"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func TestAuthExchange(t *testing.T) {
	srv, got := fakeExchange(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "token")
	os.WriteFile(file, []byte("platform-token\n"), 0o600)
	acct := "serviceaccount:default/deployer"
	run1 := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := run(append([]string{"auth", "exchange", "--server", srv.URL}, args...), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	// From a file: the token alone.
	if code, out, errOut := run1("--service-account", acct, "--token-file", file, "--lifetime", "10m", "--scope", "catalog:read", "--permission", "workflow.run.start"); code != 0 || out != "kgm_exchanged\n" {
		t.Fatalf("file: %d %q %q", code, out, errOut)
	}
	if (*got)["lifetimeSeconds"] != 600.0 || (*got)["scopes"].([]any)[0] != "catalog:read" || (*got)["permissions"].([]any)[0] != "workflow.run.start" {
		t.Errorf("request %v", *got)
	}
	// From the environment, as JSON.
	t.Setenv("CI_ID_TOKEN", "platform-token")
	if code, out, _ := run1("--service-account", acct, "--token-env", "CI_ID_TOKEN", "--json"); code != 0 || !strings.Contains(out, `"expiresIn": 1800`) {
		t.Errorf("env: %d %s", code, out)
	}
	// From GitHub Actions, into $GITHUB_ENV, masked.
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", srv.URL+"/github-oidc?api-version=2.0")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "gh-request-token")
	envFile := filepath.Join(dir, "github_env")
	os.WriteFile(envFile, nil, 0o600)
	t.Setenv("GITHUB_ENV", envFile)
	if code, out, errOut := run1("--service-account", acct, "--github-actions", "--audience", "https://kigumi.test", "--github-env"); code != 0 || out != "::add-mask::kgm_exchanged\n" {
		t.Fatalf("github: %d %q %q", code, out, errOut)
	}
	if b, _ := os.ReadFile(envFile); string(b) != "KIGUMI_API_TOKEN=kgm_exchanged\nKIGUMI_SERVER="+srv.URL+"\n" {
		t.Errorf("GITHUB_ENV: %q", b)
	}
	// A token with a newline never reaches $GITHUB_ENV.
	t.Setenv("CI_ID_TOKEN", "evil-server")
	if code, out, errOut := run1("--service-account", acct, "--token-env", "CI_ID_TOKEN", "--github-env"); code != 1 || out != "" || !strings.Contains(errOut, "malformed token") {
		t.Errorf("malformed: %d %q %q", code, out, errOut)
	}
	if b, _ := os.ReadFile(envFile); strings.Contains(string(b), "BASH_ENV") {
		t.Errorf("GITHUB_ENV: %q", b)
	}
	// GitHub's request token never goes in clear to another machine.
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", "http://github.example/oidc")
	if code, _, errOut := run1("--service-account", acct, "--github-actions", "--audience", "https://kigumi.test"); code != 1 || !strings.Contains(errOut, "not https") {
		t.Errorf("plain http: %d %q", code, errOut)
	}
	// Refused: why, and where to look.
	t.Setenv("CI_ID_TOKEN", "other")
	if code, _, errOut := run1("--service-account", acct, "--token-env", "CI_ID_TOKEN"); code != 1 || !strings.Contains(errOut, "refused the token: no rule accepts it") || !strings.Contains(errOut, "spec.federation") {
		t.Errorf("refused: %d %s", code, errOut)
	}
	// Usage errors.
	for _, args := range [][]string{
		{"--token-file", file},
		{"--service-account", "user:default/alice", "--token-file", file},
		{"--service-account", acct},
		{"--service-account", acct, "--token-file", file, "--token-env", "X"},
		{"--service-account", acct, "--github-actions"},
		{"--service-account", acct, "--token-file", file, "--audience", "x"},
		{"--service-account", acct, "--token-file", file, "--lifetime", "13h"},
		{"--service-account", acct, "--token-file", file, "--github-env", "--json"},
	} {
		if code, _, _ := run1(args...); code != 2 {
			t.Errorf("%v: %d, want 2", args, code)
		}
	}
	// Plain http elsewhere is refused.
	var stdout, stderr bytes.Buffer
	if code := run([]string{"auth", "exchange", "--server", "http://kigumi.example.com", "--service-account", acct, "--token-file", file}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "plain http") {
		t.Errorf("http: %d %s", code, stderr.String())
	}
}
