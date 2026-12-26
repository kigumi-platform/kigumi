package core

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/server"
	"kigumi.sadman.xyz/kigumi/internal/testplugin"
)

// liveCore starts a core whose kigumi.yml is what set last gave it.
func liveCore(t *testing.T, first string, extra map[string]string) (c *Core, set func(body string)) {
	t.Helper()
	dir := t.TempDir()
	var mu sync.Mutex
	body := first
	c = newCore(t, parseConfig(t, dir, first))
	echoEnv(c, extra)
	c.SetLoader(func() (*config.Config, error) {
		mu.Lock()
		defer mu.Unlock()
		return config.Parse([]byte("apiVersion: kigumi/v1\n"+body), dir, func(string) (string, bool) { return "", false })
	})
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return c, func(b string) { mu.Lock(); defer mu.Unlock(); body = b }
}

func reload(t *testing.T, c *Core) *server.Reload {
	t.Helper()
	res, err := c.Reload(context.Background())
	if err != nil {
		var bad *server.RejectedConfig
		if errors.As(err, &bad) {
			t.Fatalf("rejected: %v", bad.Problems)
		}
		t.Fatal(err)
	}
	return res
}

func external(name, url, extra string) string {
	return fmt.Sprintf("  - name: %s\n    url: %s\n    token: tok-%s\n%s", name, url, name, extra)
}

func TestReloadAddsUpdatesAndRemoves(t *testing.T) {
	guest := guestPlugins(t)
	a := newFake(t, manifestYAML("a", []string{"a.v1"}, nil, ""), nil)
	b := newFake(t, manifestYAML("b", nil, nil, "optional: [a.v1]\n"), nil)
	c, set := liveCore(t, guest+external("a", a.URL, ""), nil)
	guestEntry, _ := c.reg.Get("guest")

	set(guest + external("a", a.URL, "    title: New\n    config: {x: 1}\n") + external("b", b.URL, ""))
	res := reload(t, c)
	if !slices.Equal(res.Added, []string{"b"}) || !slices.Equal(res.Updated, []string{"a"}) || len(res.Removed)+len(res.Restarted)+len(res.NeedsRestart)+len(res.Warnings) != 0 {
		t.Errorf("reload = %+v", res)
	}
	if e, _ := c.reg.Get("a"); e.Title != "New" || *a.config.Load() != `{"x":1}` {
		t.Errorf("a has title %q and config %s", e.Title, *a.config.Load())
	}
	if c.reg.Status("b") != registry.StatusReady {
		t.Errorf("b = %s", c.reg.Status("b"))
	}
	if e, _ := c.reg.Get("guest"); e != guestEntry {
		t.Error("a plugin that did not change was touched")
	}

	set(guest + external("b", b.URL, ""))
	res = reload(t, c)
	if !slices.Equal(res.Removed, []string{"a"}) || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "plugin b uses a.v1") {
		t.Errorf("removal = %+v", res)
	}
	if c.reg.Status("a") != "" || c.reg.HasProvider("a.v1") {
		t.Error("a is still there")
	}
	if _, ok := c.reg.ByToken("tok-a"); ok {
		t.Error("a removed plugin's token still works")
	}
	if res = reload(t, c); len(res.Added)+len(res.Removed)+len(res.Restarted)+len(res.Updated) != 0 {
		t.Errorf("the same file changed %+v", res)
	}
}

func TestReloadRejectsWithoutChange(t *testing.T) {
	guest := guestPlugins(t)
	a := newFake(t, manifestYAML("a", nil, nil, "configSchema:\n  type: object\n  additionalProperties: false\n  properties:\n    n: {type: integer}\n"), nil)
	good := guest + external("a", a.URL, "")
	c, set := liveCore(t, good, nil)
	pushes := a.pushes.Load()
	for name, body := range map[string]string{
		"not YAML":                     "plugins: [",
		"unknown key":                  good + "nope: 1\n",
		"no sign-in":                   "plugins:\n" + external("a", a.URL, ""),
		"no sign-in, a plugin unknown": "plugins:\n" + external("a", a.URL, "") + external("x", "http://127.0.0.1:1", ""),
		"missing provider":             guest + external("a", a.URL, "    requires: [gone.v1]\n"),
		"plugin config":                guest + external("a", a.URL, "    config: {n: hunter2}\n"),
	} {
		set(body)
		_, err := c.Reload(context.Background())
		var bad *server.RejectedConfig
		if !errors.As(err, &bad) || len(bad.Problems) == 0 {
			t.Errorf("%s: %v, want rejected with problems", name, err)
			continue
		}
		if strings.Contains(strings.Join(bad.Problems, " "), "hunter2") {
			t.Errorf("%s: the answer shows a config value: %v", name, bad.Problems)
		}
		if a.pushes.Load() != pushes || c.reg.Status("a") != registry.StatusReady || c.reg.Status("guest") != registry.StatusReady {
			t.Errorf("%s: a rejected file changed something", name)
		}
	}
	if cond := c.reloadCondition(); cond.Reason != "Rejected" {
		t.Errorf("condition = %+v", cond)
	}
	set(good + "timezone: Asia/Tokyo\n")
	if res := reload(t, c); !slices.Equal(res.NeedsRestart, []string{"timezone"}) || c.conf().Timezone == "Asia/Tokyo" {
		t.Errorf("reload = %+v, zone %s", res, c.conf().Timezone)
	}
	if cond := c.reloadCondition(); cond.Reason != "RestartNeeded" || !strings.Contains(cond.Message, "timezone") {
		t.Errorf("condition = %+v", cond)
	}
	set(good)
	if reload(t, c); c.reloadCondition().Status != "True" {
		t.Errorf("condition = %+v after undoing it", c.reloadCondition())
	}
}

// A managed plugin whose config changed gets a new process; one removed is
// ended, and its data stays.
func TestReloadManaged(t *testing.T) {
	guest := guestPlugins(t)
	bin := testplugin.Build(t)
	echo := func(name, extra string) string { return "  - name: " + name + "\n    run: " + bin + "\n" + extra }
	c, set := liveCore(t, guest+echo("one", "")+echo("two", ""), map[string]string{
		"one": manifestYAML("one", nil, nil, ""), "two": manifestYAML("two", nil, nil, ""),
	})
	pid := func(name string) int { return c.pluginPIDs()[name] }
	one, two := pid("one"), pid("two")
	proc := c.procs["two"]

	set(guest + echo("one", "") + echo("two", "    config: {x: 1}\n"))
	if res := reload(t, c); !slices.Equal(res.Restarted, []string{"two"}) {
		t.Fatalf("reload = %+v", res)
	}
	if pid("one") != one || pid("two") == two || pid("two") == 0 || proc.Running() {
		t.Errorf("pids one %d->%d, two %d->%d", one, pid("one"), two, pid("two"))
	}
	eventually(t, "two is ready", func() bool { return c.reg.Status("two") == registry.StatusReady })

	set(guest + echo("one", ""))
	reload(t, c)
	if pid("two") != 0 || len(c.procs) != 1 {
		t.Error("a removed plugin still has a process")
	}
	if _, err := os.Stat(filepath.Join(c.conf().Server.DataDir, "two")); err != nil {
		t.Errorf("its data: %v", err)
	}
	rec := httptest.NewRecorder()
	c.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/two/x", nil))
	if rec.Code != 404 {
		t.Errorf("its pages answer %d, want 404", rec.Code)
	}
}

// Limits kigumi.yml sets a plugin change with a reload.
func TestReloadChangesWhatPluginsMayDo(t *testing.T) {
	guest := guestPlugins(t)
	a := newFake(t, manifestYAML("a", nil, nil, ""), nil)
	c, set := liveCore(t, guest+external("a", a.URL, "    exportEvents: true\n"), nil)
	if !c.settings.Load().ExportEvents["a"] {
		t.Fatal("not set at start")
	}
	set(guest + external("a", a.URL, ""))
	if reload(t, c); c.settings.Load().ExportEvents["a"] {
		t.Error("a may still export events")
	}
}

// An upgraded plugin's new capabilities count without a restart of core.
func TestUpgradedManifestIsAdmittedAgain(t *testing.T) {
	guest := guestPlugins(t)
	a := newFake(t, manifestYAML("a", []string{"a.v1"}, nil, ""), nil)
	c, _ := liveCore(t, guest+external("a", a.URL, ""), nil)
	next := manifestYAML("a", []string{"a.v1", "b.v1"}, nil, "")
	a.manifest.Store(&next)
	a.healthy.Store(false) // as a new process is
	eventually(t, "b.v1 has a provider", func() bool {
		_, ok := c.reg.Provider("b.v1")
		return ok && c.reg.Status("a") == registry.StatusReady
	})
}

// Reloads, a shutdown and calls at once leave nothing running.
func TestReloadWhileShuttingDown(t *testing.T) {
	guest := guestPlugins(t)
	bin := testplugin.Build(t)
	echo := "  - name: one\n    run: " + bin + "\n"
	c, set := liveCore(t, guest+echo, map[string]string{"one": manifestYAML("one", nil, nil, "")})
	proc := c.procs["one"]
	set(guest + echo + "    config: {x: 1}\n")
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() { c.Reload(context.Background()) })
		wg.Go(func() { c.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/one/x", nil)) })
	}
	c.Shutdown(context.Background())
	wg.Wait()
	if proc.Running() || len(c.pluginPIDs()) != 0 {
		t.Errorf("still running: %v", c.pluginPIDs())
	}
}

// Each condition core reports, and why it is False, is in the monitoring
// guide.
func TestCoreConditionsDocumented(t *testing.T) {
	doc, err := os.ReadFile("../../docs/operations/monitoring.md")
	if err != nil {
		t.Fatal(err)
	}
	src := map[string]string{"reload.go": "reloadCondition", "lifecycle.go": "configCondition"}
	for file, fn := range src {
		code, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		_, body, _ := strings.Cut(string(code), ") "+fn+"(")
		body, _, _ = strings.Cut(body, "\n}\n")
		found := 0
		for _, re := range []string{`Type: "(\w+)"`, `"False", "(\w+)"`} {
			for _, m := range regexp.MustCompile(re).FindAllStringSubmatch(body, -1) {
				found++
				if !strings.Contains(string(doc), "`"+m[1]+"`") {
					t.Errorf("docs/operations/monitoring.md does not have %s", m[1])
				}
			}
		}
		if found < 2 {
			t.Errorf("no condition found in %s", fn)
		}
	}
}
