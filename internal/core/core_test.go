package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/server"
	"kigumi.sadman.xyz/kigumi/internal/testplugin"
)

func parseConfig(t *testing.T, dir, body string) *config.Config {
	t.Helper()
	cfg, err := config.Parse([]byte("apiVersion: kigumi/v1\n"+body), dir, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func newCore(t *testing.T, cfg *config.Config) *Core {
	t.Helper()
	c, err := New(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	c.startupTimeout = 3 * time.Second
	c.pollInterval = 20 * time.Millisecond
	c.monitorInterval = 50 * time.Millisecond
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		c.Shutdown(ctx)
	})
	return c
}

// fakePlugin is an external plugin that records the order in which it is configured.
type fakePlugin struct {
	*httptest.Server
	manifest atomic.Pointer[string]
	healthy  atomic.Bool
	pushes   atomic.Int32
	config   atomic.Pointer[string] // body of the last config push
	onConfig func(f *fakePlugin)    // when set, called on each config push
	capCalls atomic.Int32           // requests received under /_kigumi/cap/
	check    func() bool            // when set, health is 200 only if it returns true
}

func newFake(t *testing.T, manifest string, log *configLog) *fakePlugin {
	t.Helper()
	f := &fakePlugin{}
	f.manifest.Store(&manifest)
	name := ""
	for _, l := range strings.Split(manifest, "\n") {
		if v, ok := strings.CutPrefix(l, "name: "); ok {
			name = v
		}
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/_kigumi/cap/") {
			f.capCalls.Add(1)
		}
		switch r.URL.Path {
		case "/_kigumi/cap/auth.v1/authenticate":
			fmt.Fprint(w, `{"guest":true}`)
		case "/_kigumi/manifest":
			fmt.Fprint(w, *f.manifest.Load())
		case "/_kigumi/health":
			if !f.healthy.Load() || (f.check != nil && !f.check()) {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		case "/_kigumi/config":
			body, _ := io.ReadAll(r.Body)
			b := string(body)
			f.config.Store(&b)
			if f.onConfig != nil {
				f.onConfig(f)
			}
			f.pushes.Add(1)
			if log != nil {
				log.add(name)
			}
			f.healthy.Store(true)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

type configLog struct {
	mu    sync.Mutex
	names []string
}

func (l *configLog) add(n string) { l.mu.Lock(); l.names = append(l.names, n); l.mu.Unlock() }
func (l *configLog) get() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.names...)
}

func manifestYAML(name string, provides, requires []string, extra string) string {
	j := func(s []string) string { b, _ := json.Marshal(s); return string(b) }
	return fmt.Sprintf("apiVersion: kigumi/v1\nname: %s\nversion: 1.0.0\nprovides: %s\nrequires: %s\n%s", name, j(provides), j(requires), extra)
}

// guestPlugins starts a fake anonymous auth.v1 provider "guest", standing for
// auth-guest, and returns the start of a plugins list naming it.
func guestPlugins(t *testing.T) string {
	t.Helper()
	f := newFake(t, manifestYAML("guest", []string{"auth.v1"}, nil, "auth:\n  label: Guest\n  anonymous: true\n"), nil)
	return "plugins:\n  - name: guest\n    url: " + f.URL + "\n    token: tok\n    trustRoot: true\n"
}

// condition is name's Started or Dependencies condition, or core's own for
// name "", as Status shows it: "Reason: message", "" for none.
func condition(c *Core, name string) string {
	if name == "" {
		if cond := c.configCondition(c.reg); cond.Status != "True" {
			return cond.Reason + ": " + cond.Message
		}
		return ""
	}
	for _, d := range c.reg.Details() {
		if d.Name != name {
			continue
		}
		for _, cond := range d.Conditions {
			if cond.Status == "False" && (cond.Type == registry.ConditionStarted || cond.Type == registry.ConditionDependencies) {
				return cond.Reason + ": " + cond.Message
			}
		}
	}
	return ""
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("not in 10s: %s", what)
}

func health(c *Core) int {
	rec := httptest.NewRecorder()
	c.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/_kigumi/health", nil))
	return rec.Code
}

// Plugins may be named in any order, and may need each other.
func TestBootAnyOrder(t *testing.T) {
	a := newFake(t, manifestYAML("a", []string{"cap-a.v1"}, []string{"cap-b.v1"}, ""), nil)
	b := newFake(t, manifestYAML("b", []string{"cap-b.v1"}, []string{"cap-a.v1"}, ""), nil)
	user := newFake(t, manifestYAML("user", nil, []string{"cap-a.v1"}, ""), nil)
	cfg := parseConfig(t, t.TempDir(), fmt.Sprintf(guestPlugins(t)+"  - name: user\n    url: %s\n    token: tok\n  - name: a\n    url: %s\n    token: tok\n  - name: b\n    url: %s\n    token: tok\n", user.URL, a.URL, b.URL))
	c := newCore(t, cfg)
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, s := range c.reg.States() {
		if s.Status != registry.StatusReady {
			t.Errorf("%s status = %s, want ready", s.Name, s.Status)
		}
	}
	rec := httptest.NewRecorder()
	c.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/_kigumi/plugins", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"name":"user"`) {
		t.Errorf("plugins endpoint: %d %s", rec.Code, rec.Body)
	}
}

// TestRetry: a bad manifest is asked for once; a deadline that cuts a call
// short does not hide why the calls before it failed.
func TestRetry(t *testing.T) {
	c := newCore(t, parseConfig(t, t.TempDir(), guestPlugins(t)))
	calls := 0
	bad := &plugin.BadManifestError{}
	once, cancelOnce := context.WithTimeout(context.Background(), time.Second) // a retried one fails, not hangs
	defer cancelOnce()
	if err := c.retry(once, func() error { calls++; return fmt.Errorf("wrapped: %w", bad) }); !errors.As(err, &bad) || calls != 1 {
		t.Errorf("bad manifest: %v after %d calls, want it after 1", err, calls)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err := c.retry(ctx, func() error {
		if dl, _ := ctx.Deadline(); time.Until(dl) < 30*time.Millisecond {
			<-ctx.Done() // a call still out when the deadline comes
			return fmt.Errorf("get manifest: %w", ctx.Err())
		}
		return errors.New("connection refused")
	})
	if err == nil || err.Error() != "connection refused" {
		t.Errorf("cut short: %v, want connection refused", err)
	}
}

// A plugin that cannot run, or has something wrong in kigumi.yml, says so in
// its status and leaves core and the other plugins working.
func TestBootWithBrokenPlugin(t *testing.T) {
	tests := []struct {
		name     string
		manifest string
		cfgExtra string // extra plugin fields
		top      string // top-level config before plugins; "none" also leaves out the guest provider
		runs     bool   // p is configured all the same
		core     bool   // the condition is core's, not p's
		want     string
		health   int
	}{
		{"unmet requirement", manifestYAML("p", nil, []string{"missing.v1"}, ""), "", "", true, false, "ProviderNotInstalled: no plugin provides missing.v1", 200},
		{"config adds requirement", manifestYAML("p", nil, nil, ""), "    requires: [nope.v1]\n", "", true, false, "ProviderNotInstalled: no plugin provides nope.v1", 200},
		{"localFs external refused", manifestYAML("p", nil, nil, "runtime:\n  localFs: true\n"), "", "", false, false, "Refused: manifest requires localFs", 200},
		{"name mismatch", manifestYAML("other", nil, nil, ""), "", "", false, false, `Refused: manifest name is "other"`, 200},
		{"trust root not confirmed", manifestYAML("p", []string{"permission.v1"}, nil, ""), "", "", false, false, "Refused: plugin p provides permission.v1", 503},
		{"trust root for nothing", manifestYAML("p", nil, nil, ""), "    trustRoot: true\n", "", false, false, "Refused: plugin p: trustRoot is only for", 200},
		{"conflicting mount", manifestYAML("p", nil, nil, ""), "    mount: /guest/x\n", "", false, false, "Conflict: ", 200},
		{"no auth plugin", manifestYAML("p", nil, nil, ""), "", "none", true, true,
			"no auth plugin configured: add an auth plugin, e.g. auth-basic, auth-oidc or auth-guest", 503},
		{"auth provider without auth section", manifestYAML("p", []string{"auth.v1"}, nil, ""), "", "none", false, false, "ManifestInvalid: ", 503},
		{"catalog users without catalog", manifestYAML("p", nil, nil, ""), "", "auth:\n  users: catalog\n", true, true,
			"auth.users is catalog but no plugin provides catalog.v1", 200},
		{"plugin access without permission provider", manifestYAML("p", nil, nil, ""), "", "permissions:\n  pluginAccess: true\n", true, true,
			"permissions.pluginAccess is true but no plugin provides permission.v1", 503},
		{"invalid plugin config", manifestYAML("p", nil, nil, "configSchema:\n  type: object\n  required: [x]\n"), "", "", false, false, "ConfigInvalid: ", 200},
		{"nav without pages", manifestYAML("p", nil, nil, ""), "    nav: {order: 5}\n", "", true, false, "", 200},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t, tc.manifest, nil)
			plugins := "plugins:\n"
			if tc.top != "none" {
				plugins = tc.top + guestPlugins(t)
			}
			cfg := parseConfig(t, t.TempDir(), fmt.Sprintf("%s  - name: p\n    url: %s\n    token: tok\n%s", plugins, f.URL, tc.cfgExtra))
			c := newCore(t, cfg)
			if err := c.Start(context.Background()); err != nil {
				t.Fatalf("one plugin stopped core: %v", err)
			}
			who := "p"
			if tc.core {
				who = ""
			}
			if tc.want == "" {
				if got := condition(c, who); got != "" {
					t.Errorf("condition = %q, want none", got)
				}
			} else {
				eventually(t, tc.want, func() bool { return strings.Contains(condition(c, who), tc.want) })
			}
			// With no manifest file to tell, p may be in before the plugin it conflicts with.
			if got := f.pushes.Load() > 0; got != tc.runs && !strings.HasPrefix(tc.want, "Conflict") {
				t.Errorf("configured = %v, want %v", got, tc.runs)
			}
			if got := health(c); got != tc.health {
				t.Errorf("health = %d, want %d", got, tc.health)
			}
			if tc.top != "none" && c.reg.Status("guest") != registry.StatusReady {
				t.Errorf("guest = %s: p broke another plugin", c.reg.Status("guest"))
			}
		})
	}
}

// Two plugins that cannot run together: the first in kigumi.yml runs, however
// late it comes, and the other takes over by itself once it is out of the way.
func TestConflictKeepsTheEarlierPlugin(t *testing.T) {
	first := newFake(t, manifestYAML("first", []string{"notes.v1"}, nil, ""), nil)
	second := newFake(t, manifestYAML("second", []string{"notes.v1"}, nil, ""), nil)
	good := *first.manifest.Load()
	bad := "not: [a manifest"
	first.manifest.Store(&bad)
	c := newCore(t, parseConfig(t, t.TempDir(), fmt.Sprintf(guestPlugins(t)+"  - name: first\n    url: %s\n    token: tok1\n  - name: second\n    url: %s\n    token: tok2\n", first.URL, second.URL)))
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	provider := func() string {
		if e, ok := c.reg.Provider("notes.v1"); ok {
			return e.Name
		}
		return ""
	}
	if provider() != "second" {
		t.Fatalf("notes.v1 is %q while first is broken and nothing says what it is, want second", provider())
	}
	first.manifest.Store(&good)
	eventually(t, "first takes its place", func() bool {
		return provider() == "first" && c.reg.Status("first") == registry.StatusReady && strings.HasPrefix(condition(c, "second"), "Conflict: ")
	})
}

func TestNavConfig(t *testing.T) {
	f := newFake(t, manifestYAML("p", nil, nil, "ui:\n  entry: /\n"), nil)
	g := newFake(t, manifestYAML("q", nil, nil, ""), nil)
	cfg := parseConfig(t, t.TempDir(), fmt.Sprintf(guestPlugins(t)+"  - name: p\n    url: %s\n    token: tok\n    title: Tools (prod)\n    nav: {label: Tools, order: 5}\n  - name: q\n    url: %s\n    token: tok\n    nav: {hidden: true}\n", f.URL, g.URL))
	c := newCore(t, cfg)
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e, _ := c.reg.Get("p")
	if n := e.NavEntry(); n == nil || n.Label != "Tools" || n.Order != 5 {
		t.Errorf("nav = %+v", n)
	}
	// The title names the plugin; the nav keeps its label.
	if e.Title != "Tools (prod)" {
		t.Errorf("title = %q", e.Title)
	}
}

func TestExternalLocalFSAllowedWithSharedFS(t *testing.T) {
	f := newFake(t, manifestYAML("p", nil, nil, "runtime:\n  localFs: true\n"), nil)
	cfg := parseConfig(t, t.TempDir(), fmt.Sprintf(guestPlugins(t)+"  - name: p\n    url: %s\n    token: tok\n    sharedFs: true\n", f.URL))
	if err := newCore(t, cfg).Start(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAuthProviderSatisfiesGuard(t *testing.T) {
	f := newFake(t, manifestYAML("login", []string{"auth.v1"}, nil, "auth:\n  label: Login\n"), nil)
	cfg := parseConfig(t, t.TempDir(), fmt.Sprintf("plugins:\n  - name: login\n    url: %s\n    token: tok\n    trustRoot: true\n", f.URL))
	if err := newCore(t, cfg).Start(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// An auth provider may take its sign-in label and icon from config, which it
// only has after core read its manifest; core takes them over once the plugin
// is configured, and nothing else from the auth section.
func TestAuthDisplayFollowsConfig(t *testing.T) {
	f := newFake(t, manifestYAML("login", []string{"auth.v1"}, nil, "auth:\n  label: Default\n  cookies: [a]\n"), nil)
	f.onConfig = func(f *fakePlugin) {
		m := manifestYAML("login", []string{"auth.v1"}, nil, "auth:\n  label: Sign in with Acme\n  icon: shield\n  cookies: [b]\n")
		f.manifest.Store(&m)
	}
	cfg := parseConfig(t, t.TempDir(), fmt.Sprintf("plugins:\n  - name: login\n    url: %s\n    token: tok\n    trustRoot: true\n", f.URL))
	c := newCore(t, cfg)
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	e, _ := c.reg.Get("login")
	if a := e.Manifest.Auth; a.Label != "Sign in with Acme" || a.Icon != "shield" || !slices.Equal(a.Cookies, []string{"a"}) {
		t.Fatalf("auth = %+v, want the new label and icon and the cookies from start", a)
	}
}

// A plugin that does not answer, or never gets healthy, holds nobody up for
// longer than the startup timeout, and works once it is well.
func TestBootWithSilentPlugin(t *testing.T) {
	for _, tc := range []struct{ name, broken, want string }{
		{"manifest unavailable", "/_kigumi/manifest", "ManifestUnavailable: "},
		{"config not taken", "/_kigumi/config", "ConfigNotTaken: "},
		{"never healthy", "/_kigumi/health", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var well atomic.Bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == tc.broken && !well.Load():
					w.WriteHeader(500)
				case r.URL.Path == "/_kigumi/manifest":
					fmt.Fprint(w, manifestYAML("p", nil, nil, ""))
				}
			}))
			defer srv.Close()
			c := newCore(t, parseConfig(t, t.TempDir(), fmt.Sprintf(guestPlugins(t)+"  - name: p\n    url: %s\n    token: tok\n", srv.URL)))
			c.startupTimeout = 200 * time.Millisecond
			if err := c.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := condition(c, "p"); !strings.HasPrefix(got, tc.want) || c.reg.Status("p") == registry.StatusReady {
				t.Errorf("p is %s, %q, want %q", c.reg.Status("p"), got, tc.want)
			}
			if health(c) != 200 {
				t.Error("a plugin outside the trust root made core not ready")
			}
			well.Store(true)
			eventually(t, "p is ready", func() bool { return c.reg.Status("p") == registry.StatusReady && condition(c, "p") == "" })
		})
	}
}

// Nothing that can be read says what a broken trust-root plugin provides:
// its capabilities must be unavailable, never "not installed", which plugins
// take as permissions being off.
func TestUnknownTrustRootFailsClosed(t *testing.T) {
	perm := newFake(t, manifestYAML("perm", []string{"permission.v1"}, nil, ""), nil)
	good := *perm.manifest.Load()
	bad := "nope"
	perm.manifest.Store(&bad)
	app := newFake(t, manifestYAML("app", nil, nil, "optional: [permission.v1]\n"), nil)
	c := newCore(t, parseConfig(t, t.TempDir(), fmt.Sprintf(guestPlugins(t)+"  - name: perm\n    url: %s\n    token: tok1\n    trustRoot: true\n  - name: app\n    url: %s\n    token: tok2\n", perm.URL, app.URL)))
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	call := func() int {
		req := httptest.NewRequest("POST", "/_kigumi/cap/permission.v1/authorize", strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer tok2")
		rec := httptest.NewRecorder()
		c.Handler().ServeHTTP(rec, req)
		return rec.Code
	}
	if got := call(); got != 503 {
		t.Errorf("permission.v1 answers %d while its plugin is broken, want 503", got)
	}
	if got := health(c); got != 503 {
		t.Errorf("health = %d without permissions, want 503", got)
	}
	perm.manifest.Store(&good)
	eventually(t, "core is ready with perm back", func() bool { return health(c) == 200 && call() != 503 })
}

func TestStartTwice(t *testing.T) {
	f := newFake(t, manifestYAML("p", nil, nil, ""), nil)
	cfg := parseConfig(t, t.TempDir(), fmt.Sprintf(guestPlugins(t)+"  - name: p\n    url: %s\n    token: tok\n", f.URL))
	c := newCore(t, cfg)
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(context.Background()); err == nil {
		t.Fatal("second Start should fail")
	}
}

func TestMonitorRepushesConfigAfterRecovery(t *testing.T) {
	f := newFake(t, manifestYAML("p", nil, nil, ""), nil)
	cfg := parseConfig(t, t.TempDir(), fmt.Sprintf(guestPlugins(t)+"  - name: p\n    url: %s\n    token: tok\n", f.URL))
	c := newCore(t, cfg)
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := f.pushes.Load()
	f.healthy.Store(false)
	deadline := time.Now().Add(3 * time.Second)
	for f.pushes.Load() == before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if f.pushes.Load() == before {
		t.Fatal("config was not pushed again after the plugin went unhealthy")
	}
}

// A plugin upgraded while core runs comes back with a new manifest: its
// config is resolved against the new schema, so a default the old manifest
// had (and the new one rejects) is not pushed to it.
func TestMonitorRepushResolvesAgainstNewManifest(t *testing.T) {
	schema := func(prop, def string) string {
		return fmt.Sprintf("configSchema:\n  type: object\n  additionalProperties: false\n  properties:\n    title: {type: string}\n    %s: {type: string, default: %q}\n", prop, def)
	}
	f := newFake(t, manifestYAML("p", nil, nil, schema("accent", "#111111")), nil)
	cfg := parseConfig(t, t.TempDir(), fmt.Sprintf(guestPlugins(t)+"  - name: p\n    url: %s\n    token: tok\n    config: {title: demo}\n", f.URL))
	c := newCore(t, cfg)
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := *f.config.Load(); got != `{"accent":"#111111","title":"demo"}` {
		t.Fatalf("first push = %s", got)
	}

	upgraded := strings.Replace(manifestYAML("p", nil, nil, schema("primary", "#222222")), "version: 1.0.0", "version: 2.0.0", 1)
	f.manifest.Store(&upgraded)
	before := f.pushes.Load()
	f.healthy.Store(false)
	deadline := time.Now().Add(3 * time.Second)
	for f.pushes.Load() == before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := *f.config.Load(); got != `{"primary":"#222222","title":"demo"}` {
		t.Fatalf("re-push = %s", got)
	}
	e, _ := c.reg.Get("p")
	if e.Manifest.Version != "2.0.0" || e.Config["primary"] != "#222222" || e.Config["accent"] != nil {
		t.Fatalf("registry not updated: version %s config %v", e.Manifest.Version, e.Config)
	}
}

// A restarted plugin whose new schema rejects the configured values is not
// pushed anything: it stays unhealthy rather than run with a config nobody
// wrote.
func TestMonitorRepushSkipsConfigInvalidForNewManifest(t *testing.T) {
	strict := "configSchema:\n  type: object\n  additionalProperties: false\n  properties:\n    other: {type: string}\n"
	f := newFake(t, manifestYAML("p", nil, nil, "configSchema:\n  type: object\n  properties:\n    title: {type: string}\n"), nil)
	cfg := parseConfig(t, t.TempDir(), fmt.Sprintf(guestPlugins(t)+"  - name: p\n    url: %s\n    token: tok\n    config: {title: demo}\n", f.URL))
	c := newCore(t, cfg)
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	upgraded := manifestYAML("p", nil, nil, strict)
	f.manifest.Store(&upgraded)
	before := f.pushes.Load()
	f.healthy.Store(false)
	time.Sleep(300 * time.Millisecond) // several monitor ticks
	if n := f.pushes.Load(); n != before {
		t.Fatalf("pushed %d times a config the new schema rejects", n-before)
	}
}

// managed plugin tests boot the real echo binary.

func echoConfig(t *testing.T, dir string, names ...string) *config.Config {
	t.Helper()
	bin := testplugin.Build(t)
	var sb strings.Builder
	sb.WriteString(guestPlugins(t))
	for _, n := range names {
		fmt.Fprintf(&sb, "  - name: %s\n    run: %s\n", n, bin)
	}
	return parseConfig(t, dir, sb.String())
}

func echoEnv(c *Core, manifests map[string]string) {
	c.extraEnv = map[string]map[string]string{}
	for n, m := range manifests {
		c.extraEnv[n] = map[string]string{"ECHO_MANIFEST": m}
	}
}

func TestManagedPluginsBootDataDirAndShutdown(t *testing.T) {
	dir := t.TempDir()
	// pre-create a data dir with wider permissions; boot must tighten it
	if err := os.MkdirAll(filepath.Join(dir, "data", "echo-a"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := echoConfig(t, dir, "echo-a", "echo-b")
	cfg.Server.Listen = "0.0.0.0:18080"
	cfg.Server.BaseURL = "https://idp.example.com"
	cfg.Telemetry.Log.Level = "warn"
	for i := range cfg.Plugins {
		if cfg.Plugins[i].Name == "echo-b" {
			cfg.Plugins[i].Telemetry = &config.PluginTelemetry{Log: &config.PluginLog{Level: "debug"}}
		}
	}
	c := newCore(t, cfg)
	echoEnv(c, map[string]string{
		"echo-a": manifestYAML("echo-a", []string{"cap-a.v1"}, nil, ""),
		"echo-b": manifestYAML("echo-b", nil, []string{"cap-a.v1"}, ""),
	})
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}

	for _, n := range []string{"echo-a", "echo-b"} {
		fi, err := os.Stat(filepath.Join(dir, "data", n))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o700 {
			t.Errorf("%s data dir mode = %v, want 0700", n, fi.Mode().Perm())
		}
		rec := httptest.NewRecorder()
		c.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/"+n+"/x", nil))
		var got struct {
			DataDir string
			Env     []string
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s: %v: %s", n, err, rec.Body)
		}
		if want := filepath.Join(dir, "data", n); got.DataDir != want {
			t.Errorf("%s KIGUMI_DATA_DIR = %q, want %q", n, got.DataDir, want)
		}
		// Plugins reach core on loopback, never through the public URL.
		level := map[string]string{"echo-a": "warn", "echo-b": "debug"}[n] // telemetry.log.level, or the plugin's own
		for _, want := range []string{"KIGUMI_CORE=http://127.0.0.1:18080", "KIGUMI_BASE_URL=https://idp.example.com", "KIGUMI_LOG_LEVEL=" + level, "KIGUMI_TIMEZONE=UTC"} {
			if !slices.Contains(got.Env, want) {
				t.Errorf("%s env missing %s", n, want)
			}
		}
	}

	runtimeDir := c.runtimeDir
	if fi, err := os.Stat(runtimeDir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("runtime dir: %v %v", fi, err)
	}
	procs := c.procs
	if len(procs) != 2 {
		t.Fatalf("procs = %d", len(procs))
	}
	for _, p := range procs {
		if !p.Running() {
			t.Fatal("plugin process not running after Start")
		}
	}
	for i := 0; i < 2; i++ { // idempotent
		if err := c.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for n, p := range procs {
		if p.Running() {
			t.Errorf("%s still running after Shutdown", n)
		}
	}
	if _, err := os.Stat(runtimeDir); !os.IsNotExist(err) {
		t.Errorf("runtime dir not removed: %v", err)
	}
	for _, s := range c.reg.States() {
		if s.Status != registry.StatusStopped {
			t.Errorf("%s status = %s, want stopped", s.Name, s.Status)
		}
	}
}

// A program that keeps exiting says so, rather than that it is silent.
func TestManagedPluginThatExits(t *testing.T) {
	c := newCore(t, parseConfig(t, t.TempDir(), guestPlugins(t)+"  - name: gone\n    run: /bin/false\n"))
	c.startupTimeout = 200 * time.Millisecond
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "ProgramExits", func() bool { return strings.HasPrefix(condition(c, "gone"), "ProgramExits: ") })
	if health(c) != 200 {
		t.Error("it made core not ready")
	}
}

// A program that is missing keeps core up, and runs once it is there.
func TestManagedPluginMissingThenInstalled(t *testing.T) {
	dir := t.TempDir()
	run := filepath.Join(dir, "later")
	c := newCore(t, parseConfig(t, dir, guestPlugins(t)+"  - name: echo-a\n    run: "+run+"\n"))
	echoEnv(c, map[string]string{"echo-a": manifestYAML("echo-a", nil, nil, "")})
	c.startupTimeout = 200 * time.Millisecond
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := condition(c, "echo-a"); !strings.HasPrefix(got, "StartFailed: ") || strings.Contains(got, dir) {
		t.Errorf("condition = %q, want StartFailed without the path", got)
	}
	if err := os.Symlink(testplugin.Build(t), run); err != nil {
		t.Fatal(err)
	}
	eventually(t, "echo-a is ready", func() bool { return c.reg.Status("echo-a") == registry.StatusReady })
}

func TestHandlerHealthIsGatedUntilReady(t *testing.T) {
	// A published handler over an empty registry would answer 200 for health;
	// the ready gate keeps it 503 until boot has finished.
	f := newFake(t, manifestYAML("p", nil, nil, ""), nil)
	c := newCore(t, parseConfig(t, t.TempDir(), fmt.Sprintf(guestPlugins(t)+"  - name: p\n    url: %s\n    token: tok\n", f.URL)))
	g, err := graph.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	h := server.New(server.Options{Registry: registry.New(g), Signer: c.signer})
	c.handler.Store(&h)

	tests := []struct {
		name  string
		ready bool
		path  string
		code  int
	}{
		{"health before ready", false, "/_kigumi/health", 503},
		{"jwks before ready", false, "/_kigumi/jwks", 200},
		{"health after ready, no sign-in", true, "/_kigumi/health", 503},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c.ready.Store(tt.ready)
			rec := httptest.NewRecorder()
			c.Handler().ServeHTTP(rec, httptest.NewRequest("GET", tt.path, nil))
			if rec.Code != tt.code {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			if tt.code == 503 && strings.Contains(rec.Body.String(), `"starting"`) == tt.ready || !tt.ready && tt.code == 503 && !strings.Contains(rec.Body.String(), `"starting"`) {
				t.Errorf("body %s", rec.Body)
			}
		})
	}
}

func TestShutdownDuringStart(t *testing.T) {
	t.Run("before managed plugins start", func(t *testing.T) {
		c := newCore(t, echoConfig(t, t.TempDir(), "echo-a"))
		if err := c.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		err := c.Start(context.Background())
		if !errors.Is(err, errShuttingDown) {
			t.Fatalf("Start error = %v, want %v", err, errShuttingDown)
		}
		if len(c.procs) != 0 {
			t.Errorf("started %d processes after Shutdown", len(c.procs))
		}
	})
	t.Run("while a plugin starts", func(t *testing.T) {
		var c *Core
		var once sync.Once
		f := newFake(t, manifestYAML("p", nil, nil, ""), nil)
		f.check = func() bool {
			once.Do(func() { c.Shutdown(context.Background()) })
			return true
		}
		c = newCore(t, parseConfig(t, t.TempDir(), fmt.Sprintf(guestPlugins(t)+"  - name: p\n    url: %s\n    token: tok\n", f.URL)))
		if err := c.Start(context.Background()); !errors.Is(err, errShuttingDown) {
			t.Fatalf("Start error = %v, want %v", err, errShuttingDown)
		}
		if c.ready.Load() {
			t.Error("core reports ready after Shutdown")
		}
	})
}

func TestShutdownDuringStartLeavesNoRuntimeDir(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	c := newCore(t, echoConfig(t, t.TempDir(), "echo-a"))
	if err := c.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(context.Background()); !errors.Is(err, errShuttingDown) {
		t.Fatalf("Start error = %v, want %v", err, errShuttingDown)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("runtime dir leaked: %v", left)
	}
}

func TestShutdownStopsBootPromptly(t *testing.T) {
	cfgFor := func(urls ...string) string {
		body := guestPlugins(t)
		for i, u := range urls {
			body += fmt.Sprintf("  - name: p%d\n    url: %s\n    token: tok\n", i, u)
		}
		return body
	}
	t.Run("while waiting for a manifest", func(t *testing.T) {
		down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
		t.Cleanup(down.Close)
		c := newCore(t, parseConfig(t, t.TempDir(), cfgFor(down.URL)))
		c.startupTimeout = 30 * time.Second
		go func() { time.Sleep(100 * time.Millisecond); c.Shutdown(context.Background()) }()
		start := time.Now()
		if err := c.Start(context.Background()); !errors.Is(err, errShuttingDown) {
			t.Fatalf("Start error = %v, want %v", err, errShuttingDown)
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("boot took %v to stop", d)
		}
	})
	t.Run("no config pushed after Shutdown", func(t *testing.T) {
		f := newFake(t, manifestYAML("p0", nil, nil, ""), nil)
		c := newCore(t, parseConfig(t, t.TempDir(), cfgFor(f.URL)))
		if err := c.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
		c.Shutdown(context.Background())
		before := f.pushes.Load()
		f.healthy.Store(false)
		time.Sleep(200 * time.Millisecond) // several monitor ticks
		if n := f.pushes.Load(); n != before {
			t.Errorf("%d config pushes after Shutdown", n-before)
		}
	})
}

func TestSetListenAddrBuildsKigumiCore(t *testing.T) {
	tests := []struct {
		name string
		addr net.Addr // nil: not set, derive from server.listen
		want string
	}{
		{"derived from listen", nil, "http://127.0.0.1:18080"},
		{"bound :0", &net.TCPAddr{IP: net.IPv6unspecified, Port: 43001}, "http://[::1]:43001"},
		{"bound 0.0.0.0", &net.TCPAddr{IP: net.IPv4zero, Port: 43002}, "http://127.0.0.1:43002"},
		{"bound [::]", &net.TCPAddr{IP: net.IPv6unspecified, Port: 43003}, "http://[::1]:43003"},
		{"bound specific ip", &net.TCPAddr{IP: net.ParseIP("10.1.2.3"), Port: 43004}, "http://10.1.2.3:43004"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := echoConfig(t, t.TempDir(), "echo-a")
			cfg.Server.Listen = "0.0.0.0:18080"
			c := newCore(t, cfg)
			echoEnv(c, map[string]string{"echo-a": manifestYAML("echo-a", nil, nil, "")})
			if tc.addr != nil {
				c.SetListenAddr(tc.addr)
			}
			if err := c.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			c.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/echo-a/x", nil))
			if want := "KIGUMI_CORE=" + tc.want; !strings.Contains(rec.Body.String(), want) {
				t.Errorf("plugin env lacks %s: %s", want, rec.Body)
			}
		})
	}
}

func TestRequirerCallsProviderWhileConfiguring(t *testing.T) {
	var coreURL atomic.Value
	var healthDuringBoot atomic.Int32
	provider := newFake(t, manifestYAML("provider", []string{"cap-a.v1"}, nil, ""), nil)
	consumer := newFake(t, manifestYAML("consumer", []string{"cap-b.v1"}, []string{"cap-a.v1"}, ""), nil)
	// The consumer is healthy only once the provider answered a capability
	// call made through core, which must already be listening.
	consumer.check = func() bool {
		base, _ := coreURL.Load().(string)
		if resp, err := http.Get(base + "/_kigumi/health"); err == nil {
			// The first check only: core checks again once it has started.
			healthDuringBoot.CompareAndSwap(0, int32(resp.StatusCode))
			resp.Body.Close()
		}
		req, _ := http.NewRequest("GET", base+"/_kigumi/cap/cap-a.v1/ping", nil)
		req.Header.Set("Authorization", "Bearer tok-consumer")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}
	cfg := parseConfig(t, t.TempDir(), fmt.Sprintf(guestPlugins(t)+"  - name: consumer\n    url: %s\n    token: tok-consumer\n  - name: provider\n    url: %s\n    token: tok-provider\n", consumer.URL, provider.URL))
	c := newCore(t, cfg)
	srv := httptest.NewServer(c.Handler())
	t.Cleanup(srv.Close)
	coreURL.Store(srv.URL)

	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if provider.capCalls.Load() == 0 {
		t.Error("provider never received the capability call")
	}
	if got := healthDuringBoot.Load(); got != http.StatusServiceUnavailable {
		t.Errorf("/_kigumi/health during boot = %d, want 503", got)
	}
	resp, err := http.Get(srv.URL + "/_kigumi/health")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("/_kigumi/health after boot = %d, want 200", resp.StatusCode)
	}
}

// TestManagedEnv: a managed plugin's spans go where core's do, as
// plugins[].telemetry.tracing says, with plugins[].env last; KIGUMI_* stay core's.
func TestManagedEnv(t *testing.T) {
	cfg := parseConfig(t, t.TempDir(), "telemetry:\n  tracing: {endpoint: http://collector:4318, sampleRatio: 0.5}\n"+guestPlugins(t))
	c := newCore(t, cfg)
	getenv := func(string) string { return "" }
	ratio, off := 0.1, false
	env := c.managedEnv(config.PluginRef{Name: "catalog", Telemetry: &config.PluginTelemetry{Tracing: &config.PluginTracing{SampleRatio: &ratio}},
		Env: map[string]string{"OTEL_EXPORTER_OTLP_HEADERS": "authorization=x", "OTEL_SERVICE_NAME": "my-catalog"}}, "/d", "info", getenv)
	for k, want := range map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector:4318", "OTEL_TRACES_SAMPLER_ARG": "0.1",
		"OTEL_EXPORTER_OTLP_HEADERS": "authorization=x", "OTEL_SERVICE_NAME": "my-catalog",
		"KIGUMI_DATA_DIR": "/d", "KIGUMI_LOG_LEVEL": "info",
	} {
		if env[k] != want {
			t.Errorf("%s = %q, want %q", k, env[k], want)
		}
	}
	env = c.managedEnv(config.PluginRef{Name: "catalog", Telemetry: &config.PluginTelemetry{Tracing: &config.PluginTracing{Enabled: &off}}}, "/d", "info", getenv)
	for k := range env {
		if strings.HasPrefix(k, "OTEL_") {
			t.Errorf("tracing.enabled false, yet %s", k)
		}
	}
	if env := c.managedEnv(config.PluginRef{Name: "catalog"}, "/d", "info", getenv); env["OTEL_TRACES_SAMPLER_ARG"] != "0.5" || env["OTEL_SERVICE_NAME"] != "catalog" {
		t.Errorf("defaults: %v", env)
	}
}

// A plugin that keeps records gets its own login, and one that says it
// keeps none gets nothing.
func TestDatabaseEnv(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "key"), []byte(strings.Repeat("k", 40)), 0o600)
	os.WriteFile(filepath.Join(dir, "own"), []byte("postgres://me:pw@other/db\n"), 0o600)
	cfg, err := config.Parse([]byte(`apiVersion: kigumi/v1
database: {url: "postgres://127.0.0.1/kigumi", keyFile: key, migrate: manual}
plugins:
  - {name: auth-token, run: ./a, database: {maxConnections: 3}}
  - {name: catalog, run: ./b, database: {urlFile: own}}
`), dir, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	d, err := PluginDatabase(cfg, cfg.Plugins[0])
	if err != nil {
		t.Fatal(err)
	}
	env := DatabaseEnv(d)
	if !strings.HasPrefix(env["KIGUMI_DATABASE_URL"], "postgres://kigumi_auth_token_") || env["KIGUMI_DATABASE_MIGRATE"] != "manual" || env["KIGUMI_DATABASE_MAX_CONNECTIONS"] != "3" {
		t.Errorf("%v", env)
	}
	if d, err := PluginDatabase(cfg, cfg.Plugins[1]); err != nil || d.URL != "postgres://me:pw@other/db" || d.MaxConnections != 10 {
		t.Errorf("%+v %v", d, err)
	}
	os.Remove(filepath.Join(dir, "key"))
	if _, err := PluginDatabase(cfg, cfg.Plugins[0]); err == nil || !strings.Contains(err.Error(), "database.keyFile") {
		t.Error(err)
	}
	cfg.Database = nil
	if d, err := PluginDatabase(cfg, cfg.Plugins[0]); err != nil || d != nil {
		t.Errorf("%+v %v", d, err)
	}
	os.WriteFile(filepath.Join(dir, "plugin.yml"), []byte("name: a\nversion: 1.0.0\n"), 0o644)
	if keepsRecords(cfg.Plugins[0]) {
		t.Error("a plugin without database: true gets a login")
	}
}
