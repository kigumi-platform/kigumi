package core

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/store/storetest"
)

// TestTwoReplicas has a person sign in and out over two replicas of core that
// share a database, then one of them stop.
func TestTwoReplicas(t *testing.T) {
	plain, admin, prefix := storetest.Database(t)
	sso := newFake(t, manifestYAML("sso", []string{"auth.v1"}, nil, "events: {publishes: [{type: sso.thing.changed.v1, description: A thing changed}], subscribes: [sso.*]}\nauth:\n  label: SSO\n  sessions: core\nui:\n  entry: /start\n"), nil)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "key"), []byte(strings.Repeat("k", 40)), 0o600)
	os.WriteFile(filepath.Join(dir, "admin"), []byte(admin), 0o600)
	start := func(name string) (*Core, *httptest.Server) {
		c := newCore(t, parseConfig(t, dir, fmt.Sprintf("server: {dataDir: ./%s, rateLimit: {anonymous: {perMinute: 1, burst: 30}}}\naudit: {instance: %[1]s}\ndatabase: {url: %q, keyFile: key, adminUrlFile: admin, rolePrefix: %s}\nplugins:\n  - {name: sso, url: %q, token: tok, trustRoot: true}\n", name, plain, prefix, sso.URL)))
		if err := c.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		s := httptest.NewServer(c.Handler())
		t.Cleanup(s.Close)
		return c, s
	}
	a, sa := start("a")
	b, sb := start("b")

	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	do := func(method, u, cookie, body string) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(method, u, strings.NewReader(body))
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		if body != "" {
			req.Header.Set("Authorization", "Bearer tok")
		}
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		return resp, string(out)
	}
	for _, s := range []*httptest.Server{sa, sb} {
		eventually(t, "it takes traffic", func() bool {
			resp, _ := do("GET", s.URL+"/_kigumi/health", "", "")
			return resp.StatusCode == http.StatusOK
		})
		if _, body := do("GET", s.URL+"/_kigumi/jwks", "", ""); strings.Count(body, `"kid"`) != 2 {
			t.Errorf("not both replicas' keys: %s", body)
		}
	}
	// What one signs, the other takes.
	tok, err := a.signer.Sign(identity.Identity{Subject: "user:default/alice"}, "sso", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.signer.VerifyFor(tok, "sso", time.Now()); err != nil {
		t.Error(err)
	}

	// Each step of a sign-in at another replica.
	resp, _ := do("GET", sa.URL+"/_kigumi/login?provider=sso&next=/", "", "")
	loc, _ := url.Parse(resp.Header.Get("Location"))
	login := resp.Cookies()[0]
	resp, body := do("POST", sb.URL+"/_kigumi/login/tickets", "", `{"login":"`+loc.Query().Get("login")+`","identity":{"sub":"alice"}}`)
	var ticket struct{ Redirect string }
	if json.Unmarshal([]byte(body), &ticket); resp.StatusCode != http.StatusCreated {
		t.Fatal(resp.StatusCode, body)
	}
	resp, body = do("GET", sa.URL+ticket.Redirect, login.Name+"="+login.Value, "")
	session := ""
	for _, k := range resp.Cookies() {
		if k.MaxAge >= 0 && k.Value != "" {
			session = k.Name + "=" + k.Value
		}
	}
	if resp.StatusCode != http.StatusSeeOther || session == "" {
		t.Fatal(resp.StatusCode, body)
	}
	// Without a session the plugin lets a guest in.
	me := func(s *httptest.Server) bool {
		resp, body := do("GET", s.URL+"/_kigumi/me", session, "")
		return resp.StatusCode == http.StatusOK && strings.Contains(body, "alice")
	}
	if !me(sa) || !me(sb) {
		t.Error("signed in at one replica only")
	}

	// What a caller spent at one replica, it can't spend again at the other.
	limited := func(s *httptest.Server) bool {
		resp, _ := do("GET", s.URL+"/_kigumi/me", "", "")
		return resp.StatusCode == http.StatusTooManyRequests
	}
	for n := 0; !limited(sa); n++ {
		if n > 30 {
			t.Fatal("no limit")
		}
	}
	calls := 0
	eventually(t, "the other replica limits too", func() bool {
		calls++
		time.Sleep(200 * time.Millisecond)
		return limited(sb)
	})
	if calls > 25 {
		t.Errorf("the other replica counted alone: %d calls", calls)
	}

	// What a plugin publishes at one replica, watchers hear at each, in one
	// order and with one version.
	resp, body = do("POST", sa.URL+"/_kigumi/events", "", `{"events":[{"type":"sso.thing.changed.v1","subject":"one"},{"type":"sso.thing.changed.v1","subject":"two"}]}`)
	var published struct {
		Items []struct{ ResourceVersion string }
	}
	if json.Unmarshal([]byte(body), &published); resp.StatusCode != http.StatusAccepted || len(published.Items) != 2 {
		t.Fatal(resp.StatusCode, body)
	}
	req, _ := http.NewRequest("GET", sb.URL+"/_kigumi/events?watch=true&resourceVersion="+published.Items[0].ResourceVersion, nil)
	req.Header.Set("Authorization", "Bearer tok")
	stream, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	for lines := bufio.NewScanner(stream.Body); ; {
		if !lines.Scan() {
			t.Fatal("the other replica's stream ended", stream.StatusCode, lines.Err())
		}
		if strings.Contains(lines.Text(), `"subject":"one"`) {
			t.Error("heard again")
		}
		if strings.Contains(lines.Text(), `"subject":"two"`) {
			if !strings.Contains(lines.Text(), published.Items[1].ResourceVersion) {
				t.Error("another version:", lines.Text())
			}
			break
		}
	}

	// A second core with a's data directory is refused.
	if _, err := LockDataDir(filepath.Join(dir, "a"), 0); !errors.Is(err, ErrInUse) {
		t.Error(err)
	}

	// One is about to stop: the load balancer hears of it while requests
	// still get their answer. The last one has nobody to wait for.
	leaving := leaveFor
	leaveFor = 700 * time.Millisecond
	t.Cleanup(func() { leaveFor = leaving })
	left := make(chan struct{})
	go func() { defer close(left); a.Leave() }()
	eventually(t, "its health check fails", func() bool {
		resp, body := do("GET", sa.URL+"/_kigumi/health", "", "")
		return resp.StatusCode == http.StatusServiceUnavailable && strings.Contains(body, "stopping")
	})
	select {
	case <-left:
		t.Error("it did not wait")
	default:
	}
	if !me(sa) {
		t.Error("no answer while it leaves")
	}
	if resp, _ := do("GET", sb.URL+"/_kigumi/health", "", ""); resp.StatusCode != http.StatusOK {
		t.Error("the other takes no traffic:", resp.StatusCode)
	}
	<-left

	// One stops: nobody notices.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if !me(sb) {
		t.Error("signed out as a replica stopped")
	}
	if _, err := b.signer.VerifyFor(tok, "sso", time.Now()); err != nil {
		t.Error("what a stopped replica signed is refused at once:", err)
	}
	if l, err := b.replicas.List(); err != nil || len(l) != 1 || l[0].Name != "b" {
		t.Error(l, err)
	}
	leaveFor = time.Hour
	b.Leave()
	if resp, _ := do("GET", sb.URL+"/_kigumi/health", "", ""); resp.StatusCode != http.StatusOK {
		t.Error("the last one leaves:", resp.StatusCode)
	}
	if resp, body := do("POST", sb.URL+"/_kigumi/logout", session, ""); resp.StatusCode >= 400 {
		t.Error(resp.StatusCode, body)
	}
	if me(sb) {
		t.Error("signed in after signing out")
	}
}

// TestStartsWithoutDatabase has core's database away as it starts: core
// takes no traffic, and says why.
func TestStartsWithoutDatabase(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "key"), []byte(strings.Repeat("k", 40)), 0o600)
	c := newCore(t, parseConfig(t, dir, "database: {url: \"postgres://127.0.0.1:1/kigumi\", keyFile: key}\n"+guestPlugins(t)))
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	c.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/_kigumi/health", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "database") {
		t.Error(rec.Code, rec.Body)
	}
	if cs := c.storeCondition(); len(cs) != 1 || cs[0].Status != "False" || cs[0].Reason != "Unavailable" || !strings.Contains(cs[0].Message, "refuses the connection") {
		t.Errorf("%+v", cs)
	}
	req := httptest.NewRequest("GET", "/_kigumi/me", nil)
	req.Header.Set("Cookie", "kigumi_sid=x")
	rec = httptest.NewRecorder()
	c.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "auth_unavailable") || len(rec.Result().Cookies()) != 0 {
		t.Errorf("a session that cannot be read: %d %s %v", rec.Code, rec.Body, rec.Result().Cookies())
	}
}

// TestSetUpAgain: core tries again to make a plugin's place in the database,
// though the plugin doesn't ask, and forgets one that isn't configured.
func TestSetUpAgain(t *testing.T) {
	plain, admin, prefix := storetest.Database(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "key"), []byte(strings.Repeat("k", 40)), 0o600)
	c := newCore(t, parseConfig(t, dir, fmt.Sprintf("database: {url: %q, keyFile: key, adminUrlFile: admin, rolePrefix: %s}\n%s", plain, prefix, guestPlugins(t))))
	name := c.conf().Plugins[0].Name
	for _, n := range []string{name, "gone"} {
		if c.setUpDatabase(t.Context(), n) == nil {
			t.Fatal("set up without its admin's URL")
		}
	}
	if cs := c.databaseCondition(); cs[0].Status != "False" || !strings.Contains(cs[0].Message, name) {
		t.Fatalf("%+v", cs)
	}
	was := databaseSetupAgain
	databaseSetupAgain = 20 * time.Millisecond
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); c.retrySetUps(ctx) }()
	defer func() { stop(); <-done; databaseSetupAgain = was }()
	os.WriteFile(filepath.Join(dir, "admin"), []byte(admin), 0o600)
	eventually(t, "it is set up", func() bool { return c.databaseCondition()[0].Status == "True" })
}
