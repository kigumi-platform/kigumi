package dev

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/server"
)

// write puts each file in place at once: a build that runs meanwhile finds the
// old one or the new one, never one that is still empty.
func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	tmp := filepath.Join(t.TempDir(), "new")
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tmp, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, p); err != nil {
			t.Fatal(err)
		}
	}
}

const (
	mainGo   = "package main\n\nfunc main() {}\n"
	makefile = ".PHONY: build\n\nbuild:\n\tgo build -o bin/shop .\n"
)

func TestFind(t *testing.T) {
	for _, c := range []struct {
		name  string
		files map[string]string
		run   string
		dev   *config.PluginDev
		dir   string // relative; "" for none
		build string
	}{
		{"its own folder", map[string]string{"shop/main.go": mainGo}, "shop/bin/shop", nil, "shop", "go build -o RUN ."},
		{"its own Makefile", map[string]string{"shop/main.go": mainGo, "shop/Makefile": makefile}, "shop/bin/shop", nil, "shop", "make build"},
		{"next to bin", map[string]string{"shop/main.go": mainGo}, "bin/shop", nil, "shop", "go build -o RUN ."},
		{"cmd", map[string]string{"cmd/shop/main.go": mainGo}, "bin/shop", nil, "cmd/shop", "go build -o RUN ."},
		{"cmd with a Makefile", map[string]string{"cmd/shop/main.go": mainGo, "Makefile": makefile}, "bin/shop", nil, ".", "make build"},
		{"named by its module", map[string]string{"x/main.go": mainGo, "x/go.mod": "module example.com/shop\n"}, "x/bin/shop", nil, "x", "go build -o RUN ."},
		{"no bin folder", map[string]string{"shop/main.go": mainGo}, "shop/shop", nil, "shop", "go build -o RUN ."},
		{"another program's folder", map[string]string{"x/main.go": mainGo, "x/Makefile": "build:\n\tgo build -o bin/x .\n"}, "x/bin/shop", nil, "", ""},
		{"a library", map[string]string{"shop/shop.go": "package shop\n"}, "shop/bin/shop", nil, "", ""},
		{"a script", map[string]string{"shop/main.go": mainGo, "shop/bin/shop": "#!/bin/sh\n"}, "shop/bin/shop", nil, "", ""},
		{"nothing", nil, "bin/shop", nil, "", ""},
		{"a build variable", map[string]string{"shop/main.go": mainGo, "shop/Makefile": "build := 1\n"}, "shop/bin/shop", nil, "shop", "go build -o RUN ."},
		{"told", map[string]string{"web/x.js": ""}, "run.sh", &config.PluginDev{Dir: "web", Build: "npm run build"}, "web", "sh -c npm run build"},
		{"told where", map[string]string{"y/main.go": mainGo}, "bin/shop", &config.PluginDev{Dir: "y"}, "y", "go build -o RUN DIR"},
		{"told, nothing to build", map[string]string{"py/app.py": ""}, "py/app.py", &config.PluginDev{Dir: "py"}, "py", ""},
		{"told wrong", nil, "bin/shop", &config.PluginDev{Dir: "gone"}, "", ""},
	} {
		dir := t.TempDir()
		write(t, dir, c.files)
		ref := config.PluginRef{Name: "p", Run: filepath.Join(dir, c.run), Dev: c.dev}
		if c.dev != nil {
			ref.Dev = &config.PluginDev{Dir: filepath.Join(dir, c.dev.Dir), Build: c.dev.Build}
		}
		s, err := find(ref)
		if c.dir == "" {
			if err == nil {
				t.Errorf("%s: found %+v", c.name, s)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		want := strings.NewReplacer("RUN", ref.Run, "DIR", filepath.Join(dir, c.dir)).Replace(c.build)
		if s.dir != filepath.Join(dir, c.dir) || strings.Join(s.build, " ") != want {
			t.Errorf("%s: builds in %s with %q, want %s with %q", c.name, s.dir, s.build, c.dir, want)
		}
	}
}

// The files a Go plugin is made of: its packages, those of a module it
// replaces, and what they embed.
func TestRoots(t *testing.T) {
	t.Setenv("GOWORK", "off")
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"p/go.mod":        "module example.com/p\n\ngo 1.24\n\nrequire example.com/lib v0.0.0\n\nreplace example.com/lib => ../lib\n",
		"p/main.go":       "package main\n\nimport (\n\t\"embed\"\n\n\t\"example.com/lib\"\n)\n\n//go:embed web *.yml\nvar files embed.FS\n\nfunc main() { lib.F(); _ = files }\n",
		"p/main_test.go":  "package main\n",
		"p/plugin.yml":    "a",
		"p/web/a/page.js": "a",
		"p/notes.txt":     "a",
		"p/other/o.go":    "package other\n",
		"lib/go.mod":      "module example.com/lib\n\ngo 1.24\n",
		"lib/lib.go":      "package lib\n\nfunc F() {}\n",
		"lib/unused/u.go": "package unused\n",
	})
	s, err := find(config.PluginRef{Name: "p", Run: filepath.Join(dir, "p/bin/p")})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, r := range s.roots(context.Background()) {
		files, _ := scan(r, nil, nil)
		for f := range files {
			rel, _ := filepath.Rel(dir, f)
			got[rel] = true
		}
	}
	for _, f := range []string{"p/go.mod", "p/main.go", "p/plugin.yml", "p/web/a/page.js", "lib/go.mod", "lib/lib.go"} {
		if !got[f] {
			t.Errorf("%s is not watched", f)
		}
	}
	for _, f := range []string{"p/other/o.go", "lib/unused/u.go"} {
		if got[f] {
			t.Errorf("%s is watched, though p is not built from it", f)
		}
	}
}

func TestScan(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"a.txt": "a", "sub/b.txt": "b", "node_modules/x.js": "x", ".git/head": "x", "dist/out.js": "x"})
	r, skip := root{path: dir, deep: true}, map[string]bool{filepath.Join(dir, "dist"): true}
	files, _ := scan(r, nil, skip)
	if len(files) != 2 {
		t.Fatalf("files: %v", files)
	}
	step := func(what string, want bool) {
		t.Helper()
		var changed bool
		if files, changed = scan(r, files, skip); changed != want {
			t.Errorf("%s: changed %v, want %v", what, changed, want)
		}
	}
	step("nothing", false)
	later := time.Now().Add(time.Hour)
	os.Chtimes(filepath.Join(dir, "a.txt"), later, later)
	step("saved unchanged", false)
	write(t, dir, map[string]string{"a.txt": "c"})
	step("another content", true)
	write(t, dir, map[string]string{"new.txt": ""})
	step("a new file", true)
	os.Remove(filepath.Join(dir, "sub/b.txt"))
	step("a file gone", true)
	write(t, dir, map[string]string{".swp": "x", "a.txt~": "x", "dist/out.js": "y"})
	step("an editor's files and a build's", false)
}

// rig runs a Runner over plugins built by sh, with core played here.
type rig struct {
	t    *testing.T
	dir  string
	r    *Runner
	logs *syncBuffer

	mu       sync.Mutex
	ran      []string // plugins started again, in order
	fail     error    // what Rebuilt answers
	reloads  int
	rejected error
	needs    []string
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

const rigConfig = "apiVersion: kigumi/v1\nplugins:\n" + shop

const shop = "  - name: shop\n    run: ./out\n    dev: {dir: src, build: 'cat in.txt; grep -q bad in.txt && exit 1; cp in.txt ../out'}\n"

func newRig(t *testing.T, only ...string) *rig {
	g := &rig{t: t, dir: t.TempDir(), logs: &syncBuffer{}}
	write(t, g.dir, map[string]string{"kigumi.yml": rigConfig, "src/in.txt": "one"})
	file := filepath.Join(g.dir, "kigumi.yml")
	g.r = New(Options{
		ConfigFile: file, Only: only, Out: g.logs, Interval: 10 * time.Millisecond,
		Logger: slog.New(slog.NewTextHandler(g.logs, nil)),
		Load:   func() (*config.Config, error) { return config.Load(file) },
		Rebuilt: func(_ context.Context, name string) error {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.ran = append(g.ran, name)
			return g.fail
		},
		Reload: func(context.Context) (*server.Reload, error) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.reloads++
			return &server.Reload{NeedsRestart: g.needs}, g.rejected
		},
	})
	return g
}

func (g *rig) prepare() error {
	cfg, err := g.r.o.Load()
	if err != nil {
		g.t.Fatal(err)
	}
	return g.r.Prepare(context.Background(), cfg)
}

func (g *rig) start() {
	g.t.Helper()
	if err := g.prepare(); err != nil {
		g.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); g.r.Run(ctx) }()
	g.t.Cleanup(func() { cancel(); <-done })
}

func (g *rig) eventually(what string, ok func() bool) {
	g.t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			g.t.Fatalf("no %s; state %+v\n%s", what, g.r.State(), g.logs)
		}
	}
}

func (g *rig) starts() int { g.mu.Lock(); defer g.mu.Unlock(); return len(g.ran) }

func (g *rig) state(name string) (server.DevPlugin, bool) {
	for _, p := range g.r.State().Plugins {
		if p.Name == name {
			return p, true
		}
	}
	return server.DevPlugin{}, false
}

func (g *rig) out() string { b, _ := os.ReadFile(filepath.Join(g.dir, "out")); return string(b) }

// kigumi dev started by a make doesn't hand that make's flags to builds.
func TestBuildUnderMake(t *testing.T) {
	t.Setenv("MAKEFLAGS", "n")
	t.Setenv("MAKELEVEL", "1")
	g := newRig(t)
	write(t, g.dir, map[string]string{"kigumi.yml": "apiVersion: kigumi/v1\nplugins:\n  - name: shop\n    run: ./out\n    dev: {dir: src, build: 'echo \"$MAKEFLAGS$MAKELEVEL.\" > ../out'}\n"})
	if err := g.prepare(); err != nil {
		t.Fatal(err)
	}
	if g.out() != ".\n" {
		t.Errorf("a build got %q", g.out())
	}
}

func TestBuildAndRestart(t *testing.T) {
	g := newRig(t)
	g.start()
	if g.out() != "one" || g.starts() != 0 {
		t.Fatalf("before core starts: built %q, %d restarts", g.out(), g.starts())
	}
	before := g.r.State().Changed

	write(t, g.dir, map[string]string{"src/in.txt": "two"})
	g.eventually("restart", func() bool { return g.starts() == 1 && g.r.State().Changed.After(before) })
	if g.out() != "two" || len(g.r.State().Plugins) != 0 {
		t.Errorf("built %q, state %+v", g.out(), g.r.State())
	}

	// A build that fails is told, and what runs is left alone.
	write(t, g.dir, map[string]string{"src/in.txt": "\x1b[31mbad\x1b[0m"})
	g.eventually("failed build", func() bool { p, _ := g.state("shop"); return p.State == server.DevBuildFailed })
	if p, _ := g.state("shop"); p.Output != "bad" {
		t.Errorf("output %q, want it without colours", p.Output)
	}
	if g.starts() != 1 || g.out() != "two" {
		t.Errorf("after a failed build: %d restarts, %q runs", g.starts(), g.out())
	}

	// Built, but it doesn't run; then the same program is tried again.
	g.mu.Lock()
	g.fail = errors.New("it stops")
	g.mu.Unlock()
	write(t, g.dir, map[string]string{"src/in.txt": "three"})
	g.eventually("plugin that doesn't run", func() bool { p, _ := g.state("shop"); return p.State == server.DevNotReady && p.Output == "it stops" })
	g.mu.Lock()
	g.fail = nil
	g.mu.Unlock()
	write(t, g.dir, map[string]string{"src/other.txt": "x"})
	g.eventually("recovery", func() bool { _, bad := g.state("shop"); return !bad && g.starts() == 3 })
}

// Plugins that share a module are looked at together, and each is built when
// it changes, also one that was busy while another saw the change.
func TestSharedSource(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"lib/lib.go": "package lib\n"})
	lib := root{path: filepath.Join(dir, "lib"), code: true}
	r := New(Options{})
	first, _ := scan(lib, nil, nil)
	plugin := func() *watch {
		return &watch{source: &source{}, roots: []root{lib}, files: map[root]map[string]seen{lib: first}}
	}
	a, b, busy := plugin(), plugin(), plugin()
	round := func(ws ...*watch) (out []bool) {
		looked := map[root]map[string]seen{}
		for _, w := range ws {
			out = append(out, r.changes(w, looked))
		}
		return out
	}
	if got := round(a, b); !slices.Equal(got, []bool{false, false}) {
		t.Errorf("nothing changed: %v", got)
	}
	write(t, dir, map[string]string{"lib/lib.go": "package lib // changed\n"})
	if got := round(a, b); !slices.Equal(got, []bool{true, true}) {
		t.Errorf("a shared file changed: %v", got)
	}
	if got := round(a, busy, b); !slices.Equal(got, []bool{false, true, false}) {
		t.Errorf("one that was busy meanwhile: %v", got)
	}
}

func TestConfigChanges(t *testing.T) {
	g := newRig(t)
	g.start()
	file := func() (server.DevPlugin, bool) { return g.state("kigumi.yml") }

	// A plugin it adds is built before core is told.
	write(t, g.dir, map[string]string{"src2/in.txt": "x", "kigumi.yml": rigConfig + strings.NewReplacer("shop", "second", "src", "src2", "out", "out2").Replace(shop)})
	g.eventually("reload", func() bool { g.mu.Lock(); defer g.mu.Unlock(); return g.reloads == 1 })
	if _, err := os.Stat(filepath.Join(g.dir, "out2")); err != nil {
		t.Error(err)
	}
	write(t, g.dir, map[string]string{"src2/in.txt": "y"})
	g.eventually("restart of the new plugin", func() bool { g.mu.Lock(); defer g.mu.Unlock(); return slices.Equal(g.ran, []string{"second"}) })

	g.mu.Lock()
	g.rejected = &server.RejectedConfig{Problems: []string{"line 9: nope", "line 10: nor this"}}
	g.mu.Unlock()
	write(t, g.dir, map[string]string{"kigumi.yml": rigConfig + "# 1\n"})
	g.eventually("rejected config", func() bool {
		p, _ := file()
		return p.State == server.DevConfigRejected && p.Output == "line 9: nope\nline 10: nor this"
	})

	g.mu.Lock()
	g.rejected, g.needs = nil, []string{"server.listen"}
	g.mu.Unlock()
	write(t, g.dir, map[string]string{"kigumi.yml": rigConfig + "# 2\n"})
	g.eventually("settings that wait", func() bool { p, _ := file(); return p.State == server.DevRestartNeeded && p.Output == "server.listen" })

	g.mu.Lock()
	g.needs = nil
	g.mu.Unlock()
	write(t, g.dir, map[string]string{"kigumi.yml": rigConfig})
	g.eventually("clean state", func() bool { _, bad := file(); return !bad })
}

func TestOnly(t *testing.T) {
	if err := newRig(t, "nope").prepare(); err == nil || !strings.Contains(err.Error(), "no plugin nope in kigumi.yml") {
		t.Errorf("an unknown plugin: %v", err)
	}
	g := newRig(t, "shop")
	write(t, g.dir, map[string]string{"kigumi.yml": "apiVersion: kigumi/v1\nplugins:\n  - name: shop\n    run: ./nothing\n"})
	if err := g.prepare(); err == nil || !strings.Contains(err.Error(), "plugins[].dev.dir") {
		t.Errorf("a plugin without source: %v", err)
	}
}

// Ctrl-C ends a build and everything it started.
func TestStopDuringBuild(t *testing.T) {
	g := newRig(t)
	g.start()
	write(t, g.dir, map[string]string{"kigumi.yml": strings.Replace(rigConfig, "cat in.txt;", "sleep 60;", 1)})
	ctx, cancel := context.WithCancel(context.Background())
	r := New(Options{ConfigFile: filepath.Join(g.dir, "kigumi.yml"), Load: g.r.o.Load, Logger: slog.New(slog.DiscardHandler), Out: io.Discard})
	cfg, err := r.o.Load()
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	r.Prepare(ctx, cfg)
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("it took %v to stop", d)
	}
}

func TestShorten(t *testing.T) {
	s := shorten("first"+strings.Repeat("x", 5000)+"last", 1000)
	if len(s) > 1000 || !strings.HasPrefix(s, "first") || !strings.HasSuffix(s, "last") {
		t.Errorf("%d bytes: %q", len(s), s)
	}
}
