package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"kigumi.sadman.xyz/kigumi/spec"
)

// TestMain points the credentials store at a directory of its own, so no
// test reads or writes the user's.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "kigumi-cli-test")
	if err != nil {
		panic(err)
	}
	os.Setenv("KIGUMI_CONFIG_DIR", dir)
	os.Unsetenv("KIGUMI_API_TOKEN")
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// fakeLogin fakes a kigumi with a cli-login.v1 provider: it checks the
// requests as a provider must (PKCE S256, the loopback code, single use)
// and answers token as pending says, then with a token.
type fakeLogin struct {
	t *testing.T

	mu        sync.Mutex
	start     loginStart
	loginID   string
	code      string
	pending   []string // token answers before approval, such as authorization_pending
	deny      bool     // the person denies a loopback login
	polls     []time.Time
	logouts   []string
	logoutErr int // status logout answers with, 0 for 200
	meStatus  int // status /_kigumi/me answers with, 0 for 200
	meUser    string
	noCap     bool     // no provider: 404 capability_not_found
	maxDays   int      // start refuses more days than this, when set
	approve   []string // the scopes the person approves, when they narrow them
	perms     []string // the permission list the person adds
	expires   string   // the token's end, when not the default
	agents    []string // each request's path and User-Agent
}

func newFakeLogin(t *testing.T) (*fakeLogin, *httptest.Server) {
	f := &fakeLogin{t: t, loginID: "login-0123456789abcdef", code: "code-1", meUser: `{"sub":"user:default/alice","name":"Alice","groups":[],"guest":false}`}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func writeErr(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"error":{"code":%q,"message":"%s happened"}}`, code, code)
}

func (f *fakeLogin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.agents = append(f.agents, r.URL.Path+" "+r.Header.Get("User-Agent"))
	if f.noCap && strings.HasPrefix(r.URL.Path, loginCapability) {
		writeErr(w, 404, "capability_not_found")
		return
	}
	switch r.URL.Path {
	case loginCapability + "start":
		f.start = loginStart{}
		if err := json.NewDecoder(r.Body).Decode(&f.start); err != nil {
			writeErr(w, 400, "bad_request")
			return
		}
		s := f.start
		if s.CodeChallengeMethod != "S256" || len(s.CodeChallenge) != 43 || s.Client.Name != "kigumi CLI" || s.Client.Host == "" || len(s.Client.Host) > 64 {
			writeErr(w, 400, "bad_request")
			return
		}
		if f.maxDays > 0 && s.ExpiresInDays > f.maxDays {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			fmt.Fprintf(w, `{"error":{"code":"bad_request","message":"CLI tokens last at most %d days"}}`, f.maxDays)
			return
		}
		ans := map[string]any{"loginId": f.loginID, "expiresIn": 60, "interval": 1}
		if s.Flow == "loopback" {
			if !strings.HasPrefix(s.RedirectURI, "http://127.0.0.1:") || !strings.HasSuffix(s.RedirectURI, "/callback") || len(s.State) < 16 {
				writeErr(w, 400, "bad_request")
				return
			}
			ans["authorizeUrl"] = "/tokens/approve?login=" + f.loginID
		} else {
			ans["userCode"], ans["verificationUri"], ans["verificationUriComplete"] = "WDJB-MJHT", "/tokens/device", "/tokens/device?code=WDJB-MJHT"
		}
		json.NewEncoder(w).Encode(ans)
	case "/tokens/approve":
		// The tool, done, sends the browser back with how it ended.
		if res := r.URL.Query().Get("result"); res != "" {
			fmt.Fprintf(w, "page: result=%s, query %s", res, r.URL.RawQuery)
			return
		}
		// The person approves (or denies) in their browser, which goes back
		// to the tool.
		q := url.Values{"state": {f.start.State}}
		if f.deny {
			q.Set("error", "access_denied")
		} else {
			q.Set("code", f.code)
		}
		http.Redirect(w, r, f.start.RedirectURI+"?"+q.Encode(), http.StatusFound)
	case loginCapability + "token":
		var req loginTokenRequest
		json.NewDecoder(r.Body).Decode(&req)
		f.polls = append(f.polls, time.Now())
		sum := sha256.Sum256([]byte(req.CodeVerifier))
		if req.LoginID != f.loginID || base64.RawURLEncoding.EncodeToString(sum[:]) != f.start.CodeChallenge ||
			f.start.Flow == "loopback" && req.Code != f.code || f.start.Flow == "device" && req.Code != "" {
			writeErr(w, 400, "invalid_grant")
			return
		}
		if len(f.pending) > 0 {
			code := f.pending[0]
			f.pending = f.pending[1:]
			writeErr(w, 400, code)
			return
		}
		f.loginID = "spent" // given once
		approved := f.start.Scopes
		if f.approve != nil {
			approved = f.approve
		}
		scopes, _ := json.Marshal(approved)
		perms, _ := json.Marshal(f.perms)
		expires := "2030-01-02T00:00:00Z"
		if f.expires != "" {
			expires = f.expires
		}
		fmt.Fprintf(w, `{"token":"kgm_secret","id":"tok-1","name":"%s on %s","expires":%q,"scopes":%s,"permissions":%s,"user":{"sub":"user:default/alice","name":"Alice"}}`, f.start.Client.Name, f.start.Client.Host, expires, scopes, perms)
	case loginCapability + "logout":
		var req struct{ Token string }
		json.NewDecoder(r.Body).Decode(&req)
		if f.logoutErr != 0 {
			writeErr(w, f.logoutErr, "provider_unavailable")
			return
		}
		f.logouts = append(f.logouts, req.Token)
		fmt.Fprint(w, `{"revoked":true}`)
	case "/_kigumi/me":
		if f.meStatus != 0 {
			writeErr(w, f.meStatus, "invalid_credential")
			return
		}
		if r.Header.Get("Authorization") != "Bearer kgm_secret" {
			fmt.Fprint(w, `{"user":null}`)
			return
		}
		fmt.Fprintf(w, `{"user":%s}`, f.meUser)
	default:
		http.NotFound(w, r)
	}
}

// loginEnv gives a test a credentials store of its own and a fast clock,
// as on a desktop (a display, no SSH), and plays the browser: it fetches
// the page login opens, following the redirect back to login's listener,
// and records what that listener answered.
func loginEnv(t *testing.T) (page func() string) {
	t.Helper()
	t.Setenv("KIGUMI_CONFIG_DIR", t.TempDir())
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_TTY", "")
	t.Setenv("DISPLAY", ":0")
	oldOpen, oldSecond := openBrowser, serverSecond
	t.Cleanup(func() { openBrowser, serverSecond = oldOpen, oldSecond })
	serverSecond = 10 * time.Millisecond
	var mu sync.Mutex
	var body string
	done := make(chan struct{}, 1)
	openBrowser = func(u string) error {
		go func() {
			defer func() { done <- struct{}{} }()
			resp, err := http.Get(u)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			mu.Lock()
			body = string(b)
			mu.Unlock()
		}()
		return nil
	}
	return func() string {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		mu.Lock()
		defer mu.Unlock()
		return body
	}
}

func readStore(t *testing.T) credentials {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(os.Getenv("KIGUMI_CONFIG_DIR"), "credentials.json"))
	if err != nil {
		t.Fatal(err)
	}
	var c credentials
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestLoginLoopback(t *testing.T) {
	page := loginEnv(t)
	f, srv := newFakeLogin(t)
	var stdout, stderr bytes.Buffer
	code := run([]string{"auth", "login", "--scope", "catalog:read", "--scope", "docs:read", "--days", "7", "--server", srv.URL + "/"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if got := page(); got != "page: result=signed-in, query result=signed-in" {
		t.Errorf("browser page = %q", got)
	}
	if f.start.Flow != "loopback" || strings.Join(f.start.Scopes, ",") != "catalog:read,docs:read" || f.start.ExpiresInDays != 7 {
		t.Errorf("start = %+v", f.start)
	}
	if !strings.Contains(stdout.String(), "Opening "+srv.URL+"/tokens/approve?login=") {
		t.Errorf("stdout lacks the address: %s", stdout.String())
	}
	if want := "Signed in to " + srv.URL + " as Alice.\n\nToken:   kigumi CLI on " + clientHost() + "\nScopes:  catalog:read, docs:read\nExpires: 2030-01-0"; !strings.Contains(stdout.String(), want) {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	c := readStore(t)
	l := c.Servers[srv.URL]
	if c.Default != srv.URL || l == nil || l.Token != "kgm_secret" || l.ID != "tok-1" || l.User.Sub != "user:default/alice" || len(l.Scopes) != 2 {
		t.Errorf("store = %+v %+v", c, l)
	}
	if runtime.GOOS != "windows" {
		dir := os.Getenv("KIGUMI_CONFIG_DIR")
		st, _ := os.Stat(filepath.Join(dir, "credentials.json"))
		if st.Mode().Perm() != 0o600 {
			t.Errorf("file mode %v", st.Mode())
		}
		entries, _ := os.ReadDir(dir)
		if len(entries) != 1 {
			t.Errorf("left behind: %v", entries)
		}
	}
	// A store directory login makes is the user's alone.
	sub := filepath.Join(t.TempDir(), "new")
	t.Setenv("KIGUMI_CONFIG_DIR", sub)
	if code := run([]string{"auth", "login", "--server", srv.URL}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	page()
	if st, err := os.Stat(sub); runtime.GOOS != "windows" && (err != nil || st.Mode().Perm() != 0o700) {
		t.Errorf("dir %v %v", st, err)
	}
	if strings.Join(f.start.Scopes, ",") != "*:read" || f.start.ExpiresInDays != 0 {
		t.Errorf("default start = %+v", f.start)
	}
}

// A request to the listener without the login's state is not the answer:
// login keeps waiting for the real one.
func TestLoginLoopbackWrongState(t *testing.T) {
	page := loginEnv(t)
	_, srv := newFakeLogin(t)
	real := openBrowser
	var stray int
	openBrowser = func(u string) error {
		// Where the approval would send the browser, with another state.
		noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := noFollow.Get(u)
		if err != nil {
			return err
		}
		resp.Body.Close()
		loc, _ := url.Parse(resp.Header.Get("Location"))
		q := loc.Query()
		q.Set("state", "not-the-state-0000")
		loc.RawQuery = q.Encode()
		if bad, err := http.Get(loc.String()); err == nil {
			stray = bad.StatusCode
			bad.Body.Close()
		}
		return real(u)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"auth", "login", "--server", srv.URL}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	page()
	if stray != http.StatusBadRequest {
		t.Errorf("stray callback: %d", stray)
	}
}

// A loopback login that cannot take its token, such as when the person
// has too many, sends the browser back saying it failed.
func TestLoginLoopbackTokenFails(t *testing.T) {
	page := loginEnv(t)
	f, srv := newFakeLogin(t)
	f.pending = []string{"too_many_tokens"}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"auth", "login", "--server", srv.URL}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "too_many_tokens happened") {
		t.Errorf("exit %d: %s", code, stderr.String())
	}
	if got := page(); got != "page: result=failed, query result=failed" {
		t.Errorf("browser page = %q", got)
	}
}

func TestLoginLoopbackDenied(t *testing.T) {
	page := loginEnv(t)
	f, srv := newFakeLogin(t)
	f.deny = true
	var stdout, stderr bytes.Buffer
	if code := run([]string{"auth", "login", "--server", srv.URL}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "the sign-in was denied") {
		t.Errorf("exit %d: %s", code, stderr.String())
	}
	if got := page(); got != "page: result=denied, query result=denied" {
		t.Errorf("browser page = %q", got)
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("KIGUMI_CONFIG_DIR"), "credentials.json")); err == nil {
		t.Error("a denied login was stored")
	}
}

// Ctrl-C while waiting for the browser ends login cleanly.
func TestLoginCanceled(t *testing.T) {
	loginEnv(t)
	_, srv := newFakeLogin(t)
	ctx, cancel := context.WithCancel(context.Background())
	openBrowser = func(string) error { cancel(); return nil }
	var stdout, stderr bytes.Buffer
	if code := login(ctx, []string{"--server", srv.URL}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "login canceled") {
		t.Errorf("exit %d: %s", code, stderr.String())
	}
}

func TestLoginDevice(t *testing.T) {
	loginEnv(t)
	f, srv := newFakeLogin(t)
	f.pending = []string{"authorization_pending", "slow_down", "authorization_pending"}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"auth", "login", "--device", "--full-access", "--server", srv.URL}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	for _, want := range []string{"on any device:\n\n    " + srv.URL + "/tokens/device\n", "    │ WDJB-MJHT │\n", "The code works until ", "Waiting for you to authorize it", srv.URL + "/tokens/device?code=WDJB-MJHT", "Signed in to " + srv.URL + " as Alice"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout.String())
		}
	}
	if f.start.Flow != "device" || f.start.Scopes == nil || len(f.start.Scopes) != 0 {
		t.Errorf("start = %+v", f.start)
	}
	// After slow_down, kigumi waits 5 more of the server's seconds.
	if len(f.polls) != 4 || f.polls[2].Sub(f.polls[1]) < 6*serverSecond {
		t.Errorf("polls = %v", f.polls)
	}
	if l := readStore(t).Servers[srv.URL]; l == nil || len(l.Scopes) != 0 {
		t.Errorf("stored %+v", l)
	}
}

// Over SSH, or without a display on Linux, login shows a code without
// being asked.
func TestLoginDeviceDetected(t *testing.T) {
	loginEnv(t)
	t.Setenv("SSH_CONNECTION", "192.0.2.1 50000 192.0.2.2 22")
	f, srv := newFakeLogin(t)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"auth", "login", "--server", srv.URL}, &stdout, &stderr); code != 0 || f.start.Flow != "device" {
		t.Errorf("exit %d, flow %q: %s", code, f.start.Flow, stderr.String())
	}
	t.Setenv("SSH_CONNECTION", "")
	if wantDevice() {
		t.Error("a desktop asks for the device flow")
	}
	if runtime.GOOS == "linux" {
		t.Setenv("DISPLAY", "")
		t.Setenv("WAYLAND_DISPLAY", "")
		t.Setenv("WSL_DISTRO_NAME", "")
		t.Setenv("WSL_INTEROP", "")
		if !wantDevice() {
			t.Error("no display: not the device flow")
		}
		t.Setenv("WSL_DISTRO_NAME", "Ubuntu")
		if wantDevice() {
			t.Error("WSL: the device flow")
		}
	}
}

func TestLoginRefusals(t *testing.T) {
	loginEnv(t)
	for _, tt := range []struct {
		code       string
		wantStderr string
	}{
		{"access_denied", "the sign-in was denied"},
		{"expired_token", "the sign-in expired"},
		{"invalid_grant", "the server no longer knows this sign-in"},
		{"too_many_tokens", "the sign-in failed: too_many_tokens happened (too_many_tokens)"},
	} {
		f, srv := newFakeLogin(t)
		f.pending = []string{"authorization_pending", tt.code}
		var stdout, stderr bytes.Buffer
		if code := run([]string{"auth", "login", "--device", "--server", srv.URL}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), tt.wantStderr) {
			t.Errorf("%s: exit %d: %s", tt.code, code, stderr.String())
		}
	}
	if _, err := os.Stat(filepath.Join(os.Getenv("KIGUMI_CONFIG_DIR"), "credentials.json")); err == nil {
		t.Error("a refused login was stored")
	}
	// Without a cli-login.v1 provider, tokens come from the web UI.
	f, srv := newFakeLogin(t)
	f.noCap = true
	var stdout, stderr bytes.Buffer
	if code := run([]string{"auth", "login", "--server", srv.URL}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "export it as KIGUMI_API_TOKEN") {
		t.Errorf("no provider: exit %d: %s", code, stderr.String())
	}
	for _, args := range [][]string{
		{"--scope", "core", "--server", srv.URL},
		{"--scope", "*", "--server", srv.URL},
		{"--scope", "full", "--server", srv.URL},
		{"--scope", "", "--server", srv.URL},
		{"--scope", "catalog:admin", "--server", srv.URL},
		{"--server", "http://kigumi.example.com"},
		{"--full-access", "--scope", "x:read", "--server", srv.URL},
		{"--days", "-1", "--server", srv.URL},
		{"--server", "ftp://kigumi.example.com"},
		{},
	} {
		stderr.Reset()
		if code := run(append([]string{"auth", "login"}, args...), &stdout, &stderr); code != 2 {
			t.Errorf("%v: exit %d: %s", args, code, stderr.String())
		}
	}
	stderr.Reset()
	run([]string{"auth", "login", "--server", "http://kigumi.example.com/"}, &stdout, &stderr)
	if !strings.Contains(stderr.String(), "plain http, which would send the token in clear") {
		t.Errorf("http: %s", stderr.String())
	}
}

func TestNormalizeServer(t *testing.T) {
	for in, want := range map[string]string{
		"https://Kigumi.Example.com/":     "https://kigumi.example.com",
		"kigumi.example.com":              "https://kigumi.example.com",
		"https://kigumi.example.com:443/": "https://kigumi.example.com",
		"http://127.0.0.1:8080/idp//":     "http://127.0.0.1:8080/idp",
		"HTTP://[::1]:80":                 "http://[::1]",
	} {
		if got, err := normalizeServer(in); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"https://u:p@x.example", "https://x.example/?a=1", "https://x.example/#f", "file:///x"} {
		if _, err := normalizeServer(in); err == nil {
			t.Errorf("%s: no error", in)
		}
	}
	for u, want := range map[string]bool{"http://localhost:1": true, "http://127.8.0.1": true, "http://[::1]": true, "http://kigumi.example.com": false, "http://10.0.0.1": false} {
		if loopbackServer(u) != want {
			t.Errorf("loopback %s: want %v", u, want)
		}
	}
}

// storeLogins writes logins for servers, the first the default, whose
// tokens end at noon 30 days from today.
func storeLogins(t *testing.T, servers ...string) {
	t.Helper()
	storeLoginsExpiring(t, noonIn(30), servers...)
}

// noonIn is noon, here, days from today.
func noonIn(days int) time.Time {
	y, m, d := time.Now().Date()
	return time.Date(y, m, d+days, 12, 0, 0, 0, time.Local)
}

func storeLoginsExpiring(t *testing.T, expires time.Time, servers ...string) {
	t.Helper()
	c := &credentials{Servers: map[string]*storedLogin{}}
	for i, s := range servers {
		c.Servers[s] = &storedLogin{Token: "kgm_secret", ID: fmt.Sprint("tok-", i), Name: "kigumi on laptop", User: loginUser{Sub: "user:default/alice"}, Scopes: []string{"*:read"}, Expires: expires}
	}
	if len(servers) > 0 {
		c.Default = servers[0]
	}
	if err := c.save(); err != nil {
		t.Fatal(err)
	}
}

// Like ssh with a private key, kigumi refuses a store others may read.
func TestCredentialsPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix modes")
	}
	loginEnv(t)
	storeLogins(t, "https://kigumi.example.com")
	path := filepath.Join(os.Getenv("KIGUMI_CONFIG_DIR"), "credentials.json")
	if _, err := loadCredentials(); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0o644, 0o640, 0o602} {
		os.Chmod(path, mode)
		_, err := loadCredentials()
		if err == nil || !strings.Contains(err.Error(), "chmod 600 "+path) {
			t.Errorf("mode %o: %v", mode, err)
		}
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"auth", "status"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "accessible by others") {
		t.Errorf("auth status: exit %d: %s", code, stderr.String())
	}
	if _, err := callServer("GET", "https://kigumi.example.com", "/schema", nil, io.Discard); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("callServer: %v", err)
	}
}

func TestLogout(t *testing.T) {
	loginEnv(t)
	f, srv := newFakeLogin(t)
	other := "https://other.example.com"
	storeLogins(t, srv.URL, other)
	t.Setenv("KIGUMI_API_TOKEN", "kgm_env")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"auth", "logout"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if len(f.logouts) != 1 || f.logouts[0] != "kgm_secret" || !strings.Contains(stdout.String(), "Signed out of "+srv.URL+". Token kigumi on laptop ended.") {
		t.Errorf("logouts %v: %s", f.logouts, stdout.String())
	}
	if !strings.Contains(stderr.String(), "KIGUMI_API_TOKEN or KIGUMI_API_TOKEN_FILE is set; logout only ends logins") {
		t.Errorf("no note on KIGUMI_API_TOKEN: %s", stderr.String())
	}
	if c := readStore(t); c.Servers[srv.URL] != nil || c.Default != other || c.Servers[other] == nil {
		t.Errorf("store = %+v", c)
	}
	stderr.Reset()
	if code := run([]string{"auth", "logout", "--server", srv.URL}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "Not logged in to "+srv.URL) {
		t.Errorf("again: exit %d: %s", code, stderr.String())
	}
}

// When the server cannot end the token, the login is kept, and --local
// forgets it without asking the server.
func TestLogoutFails(t *testing.T) {
	loginEnv(t)
	f, srv := newFakeLogin(t)
	f.logoutErr = 503
	storeLogins(t, srv.URL)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"auth", "logout", "--server", srv.URL + "/"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "kigumi auth logout --local --server "+srv.URL) {
		t.Errorf("exit %d: %s", code, stderr.String())
	}
	if readStore(t).Servers[srv.URL] == nil {
		t.Fatal("the login was dropped")
	}
	srv.Close()
	stderr.Reset()
	if code := run([]string{"auth", "logout", "--server", srv.URL}, &stdout, &stderr); code != 1 || readStore(t).Servers[srv.URL] == nil {
		t.Errorf("unreachable: exit %d: %s", code, stderr.String())
	}
	if code := run([]string{"auth", "logout", "--local", "--server", srv.URL}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "still works until") {
		t.Errorf("--local: exit %d: %s", code, stdout.String())
	}
	if c := readStore(t); len(c.Servers) != 0 || c.Default != "" {
		t.Errorf("store = %+v", c)
	}
}

func TestAuthStatus(t *testing.T) {
	loginEnv(t)
	f, srv := newFakeLogin(t)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"auth", "status"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "Not logged in to any kigumi") {
		t.Errorf("no login: exit %d: %s", code, stderr.String())
	}
	storeLogins(t, srv.URL)
	stdout.Reset()
	if code := run([]string{"auth", "status"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	for _, want := range []string{"Server:  " + srv.URL, "Token:   kigumi on laptop (tok-0)", "Scopes:  *:read", "(30 days left)", "User:    Alice (user:default/alice)"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout.String())
		}
	}
	// A token the server no longer takes: 401, or no user.
	for _, broken := range []func(){func() { f.meStatus = 401 }, func() { f.meStatus = 0; f.meUser = "null" }} {
		broken()
		stdout.Reset()
		if code := run([]string{"auth", "status", "--server", srv.URL}, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), "the token no longer works. Sign in again with: kigumi auth login --server "+srv.URL) {
			t.Errorf("exit %d: %s", code, stdout.String())
		}
	}
	t.Setenv("KIGUMI_API_TOKEN", "kgm_env")
	stdout.Reset()
	stderr.Reset()
	run([]string{"auth", "status"}, &stdout, &stderr)
	if !strings.Contains(stderr.String(), "KIGUMI_API_TOKEN or KIGUMI_API_TOKEN_FILE is set") {
		t.Errorf("no note on KIGUMI_API_TOKEN: %s", stderr.String())
	}
}

// The --server commands send a stored token only to the server it was
// made for, and KIGUMI_API_TOKEN wins over it.
func TestCallServerStoredToken(t *testing.T) {
	loginEnv(t)
	var mu sync.Mutex
	got := map[string]string{}
	handler := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			got[name] = r.Header.Get("Authorization")
			mu.Unlock()
			fmt.Fprint(w, `{}`)
		})
	}
	a := httptest.NewServer(handler("a"))
	defer a.Close()
	b := httptest.NewServer(handler("b"))
	defer b.Close()
	storeLogins(t, a.URL)
	for _, s := range []string{a.URL + "/", b.URL} {
		if _, err := callServer("GET", s, "/schema", nil, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	if got["a"] != "Bearer kgm_secret" || got["b"] != "" {
		t.Errorf("authorization = %v", got)
	}
	t.Setenv("KIGUMI_API_TOKEN", "kgm_env")
	callServer("GET", a.URL, "/schema", nil, io.Discard)
	if got["a"] != "Bearer kgm_env" {
		t.Errorf("with KIGUMI_API_TOKEN: %v", got)
	}
}

// Every request the CLI makes to a server names it, as the approval page
// shows the person: login's, logout's, auth status's and callServer's.
func TestUserAgent(t *testing.T) {
	page := loginEnv(t)
	f, srv := newFakeLogin(t)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"auth", "login", "--server", srv.URL}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	page()
	run([]string{"auth", "status"}, &stdout, &stderr)
	callServer("GET", srv.URL, "/schema", nil, io.Discard)
	run([]string{"auth", "logout"}, &stdout, &stderr)
	want := " kigumi/dev (" + runtime.GOOS + "/" + runtime.GOARCH + ")"
	paths := map[string]bool{}
	for _, a := range f.agents {
		path, _, _ := strings.Cut(a, " ")
		paths[path] = true
		// The browser's fetch of the approval page is the browser's.
		if path != "/tokens/approve" && !strings.HasSuffix(a, want) {
			t.Errorf("%s, want User-Agent%s", a, want)
		}
	}
	for _, p := range []string{loginCapability + "start", loginCapability + "token", loginCapability + "logout", "/_kigumi/me", "/api/_cap/catalog.v1/schema"} {
		if !paths[p] {
			t.Errorf("no request to %s: %v", p, f.agents)
		}
	}
}

// The person may approve less than asked: login prints what was approved,
// says where it is less, and keeps the approved values.
func TestLoginNarrowed(t *testing.T) {
	loginEnv(t)
	f, srv := newFakeLogin(t)
	f.approve = []string{"catalog:read"}
	f.perms = []string{"catalog.entity.read"}
	f.expires = noonIn(3).UTC().Format(time.RFC3339)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"auth", "login", "--device", "--scope", "catalog:write", "--scope", "core:read", "--days", "30", "--server", srv.URL}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	for _, want := range []string{
		"Scopes:  catalog:read\nPermissions: catalog.entity.read\n",
		"\nAuthorized less than asked:\n  - scopes catalog:read instead of catalog:write, core:read\n  - limited to permissions catalog.entity.read\n  - expires " + noonIn(3).Format("2006-01-02") + " instead of in 30 days\n",
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout.String())
		}
	}
	if l := readStore(t).Servers[srv.URL]; l == nil || strings.Join(l.Scopes, ",") != "catalog:read" || strings.Join(l.Permissions, ",") != "catalog.entity.read" || !l.Expires.Equal(noonIn(3)) {
		t.Errorf("stored %+v", l)
	}
	// As asked: no note.
	_, srv2 := newFakeLogin(t)
	stdout.Reset()
	run([]string{"auth", "login", "--device", "--server", srv2.URL}, &stdout, &stderr)
	if !strings.Contains(stdout.String(), "Scopes:  *:read\nExpires: ") || strings.Contains(stdout.String(), "less than asked") {
		t.Errorf("as asked:\n%s", stdout.String())
	}
}

// A start the server refuses, such as for more days than it allows, says
// the server's message.
func TestLoginTooManyDays(t *testing.T) {
	loginEnv(t)
	f, srv := newFakeLogin(t)
	f.maxDays = 30
	var stdout, stderr bytes.Buffer
	if code := run([]string{"auth", "login", "--days", "90", "--server", srv.URL}, &stdout, &stderr); code != 1 ||
		!strings.Contains(stderr.String(), srv.URL+" refused to start the sign-in: CLI tokens last at most 30 days (bad_request)") {
		t.Errorf("exit %d: %s", code, stderr.String())
	}
}

// A stored token near its end is warned of, without failing; one that has
// ended is never sent.
func TestStoredTokenExpiry(t *testing.T) {
	loginEnv(t)
	var mu sync.Mutex
	var auth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auth = append(auth, r.Header.Get("Authorization"))
		mu.Unlock()
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	for _, tt := range []struct {
		days int
		want string
	}{
		{30, ""},
		{7, ""},
		{6, "expires in 6 days"},
		{3, "expires in 3 days"},
	} {
		storeLoginsExpiring(t, noonIn(tt.days), srv.URL)
		var stderr bytes.Buffer
		if _, err := callServer("GET", srv.URL, "/schema", nil, &stderr); err != nil {
			t.Fatalf("%d days: %v", tt.days, err)
		}
		want := ""
		if tt.want != "" {
			want = "warning: your kigumi sign-in for " + srv.URL + " " + tt.want + " (" + noonIn(tt.days).Format("2006-01-02") + "); run kigumi auth login --server " + srv.URL + " to renew\n"
		}
		if stderr.String() != want {
			t.Errorf("%d days: stderr %q, want %q", tt.days, stderr.String(), want)
		}
	}
	// Today and tomorrow are said so.
	now := time.Date(2026, 11, 22, 9, 0, 0, 0, time.Local)
	for exp, want := range map[time.Time]string{
		now.Add(3 * time.Hour):  "expires today (2026-11-22)",
		now.Add(26 * time.Hour): "expires tomorrow (2026-11-23)",
		now.Add(-time.Hour):     "error: your kigumi sign-in for https://k.example expired on 2026-11-22; run kigumi auth login --server https://k.example",
	} {
		if got := expiryNotice("https://k.example", &storedLogin{Expires: exp}, now); !strings.Contains(got, want) {
			t.Errorf("%v: %q, want %q", exp, got, want)
		}
	}
	// Ended: refused, and nothing sent.
	storeLoginsExpiring(t, time.Now().Add(-time.Hour), srv.URL)
	auth = nil
	_, err := callServer("GET", srv.URL, "/schema", nil, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "expired on") || !strings.Contains(err.Error(), "run kigumi auth login --server "+srv.URL) || len(auth) != 0 {
		t.Errorf("expired: %v, sent %v", err, auth)
	}
	// KIGUMI_API_TOKEN is not the stored login: no warning.
	t.Setenv("KIGUMI_API_TOKEN", "kgm_env")
	storeLoginsExpiring(t, noonIn(2), srv.URL)
	var stderr bytes.Buffer
	if _, err := callServer("GET", srv.URL, "/schema", nil, &stderr); err != nil || stderr.Len() != 0 {
		t.Errorf("with KIGUMI_API_TOKEN: %v %q", err, stderr.String())
	}
}

// auth status shows a token near its end prominently, and one that has
// ended without asking the server.
func TestAuthStatusExpiry(t *testing.T) {
	loginEnv(t)
	f, srv := newFakeLogin(t)
	storeLoginsExpiring(t, noonIn(2), srv.URL)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"auth", "status"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "\nwarning: your kigumi sign-in for "+srv.URL+" expires in 2 days") {
		t.Errorf("exit %d: %s", code, stdout.String())
	}
	storeLoginsExpiring(t, time.Now().Add(-time.Hour), srv.URL)
	f.agents = nil
	stdout.Reset()
	if code := run([]string{"auth", "status"}, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), "expired on") || len(f.agents) != 0 {
		t.Errorf("expired: exit %d, requests %v: %s", code, f.agents, stdout.String())
	}
}

// The outcomes a loopback login sends the browser back with are the
// contract's LoginResult, all of them.
func TestLoginResultsInContract(t *testing.T) {
	b, err := spec.FS.ReadFile("capabilities/cli-login.v1/openapi.yml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas struct {
				LoginResult struct {
					Enum []string `yaml:"enum"`
				} `yaml:"LoginResult"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if got := doc.Components.Schemas.LoginResult.Enum; !slices.Equal(got, loginResults) {
		t.Errorf("contract LoginResult = %v, loginResults = %v", got, loginResults)
	}
}
