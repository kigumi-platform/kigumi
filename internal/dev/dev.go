// Package dev is kigumi dev: it builds the plugins kigumi.yml runs when
// their source changes, restarts those that built, applies kigumi.yml when
// it changes, and tells open pages about it.
package dev

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/server"
)

const (
	defaultInterval = 250 * time.Millisecond
	maxOutput       = 32 << 10 // of a build, on pages
)

// Options are a Runner's.
type Options struct {
	// ConfigFile is kigumi.yml's path; Load reads it.
	ConfigFile string
	Load       func() (*config.Config, error)
	// Only are the plugins to watch; empty for every one with source.
	Only []string
	// Rebuilt runs a plugin's program anew and answers once it is ready,
	// or why it isn't; Reload applies kigumi.yml.
	Rebuilt func(ctx context.Context, plugin string) error
	Reload  func(ctx context.Context) (*server.Reload, error)
	Logger  *slog.Logger
	Out     io.Writer // what builds print, when they fail
	// Interval is how often files are looked at; default 250ms.
	Interval time.Duration
}

// Runner watches, builds and restarts.
type Runner struct {
	o       Options
	slots   chan struct{} // held while building
	jobs    sync.WaitGroup
	cfgRoot root
	cfgSeen map[string]seen

	mu      sync.Mutex
	watched map[string]*watch // by program
	state   map[string]server.DevPlugin
	changed time.Time
	outMu   sync.Mutex
}

// watch is a source and what is known of its files.
type watch struct {
	*source
	// Only the one working on it, or under Runner.mu while none is.
	roots  []root
	skip   map[string]bool
	files  map[root]map[string]seen
	ran    string // the program's content when its plugins last started
	dirty  bool   // changed since the build last began
	busy   bool   // being built
	resume bool   // it was not ready when last tried: start it even if the program is the same
}

// New returns a Runner. Prepare it before core starts, then Run it.
func New(o Options) *Runner {
	o.Interval = cmp.Or(o.Interval, defaultInterval)
	return &Runner{
		o: o, cfgRoot: root{path: o.ConfigFile},
		// Each go build uses several processors itself.
		slots:   make(chan struct{}, min(4, max(1, runtime.NumCPU()/2))),
		watched: map[string]*watch{}, state: map[string]server.DevPlugin{}, changed: time.Now(),
	}
}

// State is what pages are told.
func (r *Runner) State() server.DevState {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := server.DevState{Changed: r.changed}
	for _, name := range slices.Sorted(maps.Keys(r.state)) {
		st.Plugins = append(st.Plugins, r.state[name])
	}
	return st
}

// Prepare finds the source of cfg's plugins and builds each whose program is
// missing or older than its source. A failed build is told and does not stop
// the others: core runs what is there. Its error is about Options.Only.
func (r *Runner) Prepare(ctx context.Context, cfg *config.Config) error {
	_, r.cfgSeen = r.look(r.cfgRoot, nil, nil)
	for _, n := range r.o.Only {
		if !slices.ContainsFunc(cfg.Plugins, func(p config.PluginRef) bool { return p.Name == n }) {
			return fmt.Errorf("no plugin %s in %s", n, filepath.Base(r.o.ConfigFile))
		}
	}
	missed, err := r.adopt(ctx, cfg)
	if err != nil {
		return err
	}
	var names []string
	for _, w := range r.watched {
		names = append(names, w.plugins...)
	}
	slices.Sort(names)
	if len(names) > 0 {
		r.o.Logger.Info("watching the source of plugins", "plugins", strings.Join(names, ", "))
	} else {
		r.o.Logger.Warn("no plugin's source found: only kigumi.yml is watched; plugins[].dev.dir says where source is")
	}
	if len(missed) > 0 {
		r.o.Logger.Info("not watched", "plugins", strings.Join(missed, ", "))
	}
	return nil
}

func (r *Runner) look(rt root, before map[string]seen, skip map[string]bool) (bool, map[string]seen) {
	now, changed := scan(rt, before, skip)
	return changed, now
}

// adopt watches cfg's plugins from now on, and builds the new ones. missed
// are those it can't watch, each with why.
func (r *Runner) adopt(ctx context.Context, cfg *config.Config) (missed []string, err error) {
	next := map[string]*watch{}
	for _, ref := range cfg.Plugins {
		if len(r.o.Only) > 0 && !slices.Contains(r.o.Only, ref.Name) {
			continue
		}
		var s *source
		why := errors.New("it runs elsewhere")
		if ref.Run != "" {
			s, why = find(ref)
		}
		if why != nil {
			if len(r.o.Only) > 0 {
				return nil, fmt.Errorf("can't watch %s: %w; plugins[].dev.dir says where its source is", ref.Name, why)
			}
			missed = append(missed, fmt.Sprintf("%s (%v)", ref.Name, why))
			continue
		}
		if w := next[s.run]; w != nil {
			w.plugins = append(w.plugins, ref.Name)
			continue
		}
		next[s.run] = &watch{source: s}
	}

	r.mu.Lock()
	var fresh []*watch
	for run, w := range next {
		if old := r.watched[run]; old != nil && old.dir == w.dir && old.pkg == w.pkg && old.tree == w.tree && slices.Equal(old.build, w.build) {
			old.plugins = w.plugins
			next[run] = old
			continue
		}
		fresh = append(fresh, w)
	}
	r.watched = next
	for name := range r.state {
		if name != filepath.Base(r.o.ConfigFile) && !slices.ContainsFunc(slices.Collect(maps.Values(next)), func(w *watch) bool { return slices.Contains(w.plugins, name) }) {
			delete(r.state, name)
		}
	}
	for _, w := range fresh {
		w.busy = true // Run leaves them until they are prepared
	}
	r.mu.Unlock()

	var wg sync.WaitGroup
	for _, w := range fresh {
		wg.Go(func() {
			r.slots <- struct{}{}
			defer func() { <-r.slots }()
			r.list(ctx, w, time.Now())
			var last time.Time
			for _, files := range w.files {
				if t := newest(files); t.After(last) {
					last = t
				}
			}
			fi, err := os.Stat(w.run)
			if w.build != nil && (err != nil || w.tree || last.After(fi.ModTime())) {
				r.make(ctx, w, w.plugins)
			}
			w.ran = contentSum(w.run)
			r.mu.Lock()
			w.busy = false
			r.mu.Unlock()
		})
	}
	wg.Wait()
	return missed, nil
}

// list looks up what w is built from, which imports and embeds change, and
// takes files it didn't know as they are. w is dirty when one of those
// changed after since.
func (r *Runner) list(ctx context.Context, w *watch, since time.Time) {
	roots := w.source.roots(ctx)
	var skip map[string]bool
	if w.tree {
		skip = ignored(ctx, w.dir)
	}
	files := make(map[root]map[string]seen, len(roots))
	for _, rt := range roots {
		if old, ok := w.files[rt]; ok {
			files[rt] = old
			for p := range skip { // a build wrote it, and git ignores it
				for f := range old {
					if f == p || strings.HasPrefix(f, p+string(filepath.Separator)) {
						delete(old, f)
					}
				}
			}
			continue
		}
		_, files[rt] = r.look(rt, nil, skip)
		if newest(files[rt]).After(since) {
			w.dirty = true
		}
	}
	w.roots, w.skip, w.files = roots, skip, files
}

// Run watches until ctx ends, and then until what it started has stopped.
func (r *Runner) Run(ctx context.Context) {
	defer r.jobs.Wait()
	t := time.NewTicker(r.o.Interval)
	defer t.Stop()
	cfgDirty := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		// What is still changing, as while an editor saves many files or a
		// branch is checked out, waits for a look that finds it at rest.
		changed, now := r.look(r.cfgRoot, r.cfgSeen, nil)
		r.cfgSeen = now
		switch {
		case changed:
			cfgDirty = true
		case cfgDirty && len(now) > 0:
			cfgDirty = false
			r.reload(ctx)
		}
		looked := map[root]map[string]seen{}
		r.mu.Lock()
		for _, w := range r.watched {
			if w.busy {
				continue // it looks itself once it is done
			}
			if r.changes(w, looked) {
				w.dirty = true
				continue
			}
			if !w.dirty {
				continue
			}
			w.busy, w.dirty = true, false
			plugins := slices.Clone(w.plugins) // a reload changes them
			r.jobs.Go(func() { r.rebuild(ctx, w, plugins) })
		}
		r.mu.Unlock()
	}
}

// changes looks at w's files again. Plugins share most of them, those of the
// SDK above all, so looked holds what this round has looked at already.
func (r *Runner) changes(w *watch, looked map[root]map[string]seen) (any bool) {
	for _, rt := range w.roots {
		before := w.files[rt]
		now, ok := looked[rt]
		if ok && !w.tree {
			any = any || differ(before, now)
		} else {
			var changed bool
			changed, now = r.look(rt, before, w.skip)
			any = any || changed
			if looked != nil && !w.tree { // a tree leaves out what its git ignores
				looked[rt] = now
			}
		}
		w.files[rt] = now
	}
	return any
}

// rebuild builds w and restarts plugins, w's.
func (r *Runner) rebuild(ctx context.Context, w *watch, plugins []string) {
	r.slots <- struct{}{}
	held := true
	release := func() {
		if held {
			held = false
			<-r.slots
		}
	}
	defer release()
	defer func() {
		r.mu.Lock()
		w.busy = false
		r.mu.Unlock()
	}()
	start := time.Now()
	r.set(server.DevBuilding, "", plugins...)
	if w.build != nil && !r.make(ctx, w, plugins) {
		r.list(ctx, w, start)
		return
	}
	release()
	r.list(ctx, w, start)
	if r.changes(w, nil) || w.dirty {
		w.dirty = true
		return // changed again meanwhile: only the last one is worth a restart
	}
	program := contentSum(w.run)
	if !w.tree && !w.resume && program == w.ran {
		r.clear(plugins...) // a comment, say
		return
	}
	w.ran, w.resume = program, false
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, name := range plugins {
		wg.Go(func() {
			err := r.o.Rebuilt(ctx, name)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				mu.Lock()
				w.resume = true
				mu.Unlock()
				r.set(server.DevNotReady, err.Error(), name)
				r.o.Logger.Error("plugin was built, but doesn't run", "plugin", name, "error", err)
				return
			}
			r.clear(name)
			r.touch()
			r.o.Logger.Info("plugin rebuilt and ready", "plugin", name, "took", time.Since(start).Round(10*time.Millisecond).String())
		})
	}
	wg.Wait()
}

// make builds w, and tells why when it can't.
func (r *Runner) make(ctx context.Context, w *watch, plugins []string) bool {
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, w.build[0], w.build[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = w.dir, &out, &out
	// Started by a make itself, as with "make dev", a build is not part of it.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(v string) bool {
		name, _, _ := strings.Cut(v, "=")
		return slices.Contains([]string{"MAKEFLAGS", "MFLAGS", "MAKELEVEL", "MAKEOVERRIDES"}, name)
	})
	// A build is often a shell that starts others: all of them end with it.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return false
	}
	text := shorten(plain(out.String()), maxOutput)
	if err == nil {
		if _, serr := os.Stat(w.run); serr != nil {
			err = fmt.Errorf("it built, but there is no %s", w.run)
			text = strings.TrimSpace(text + "\n" + err.Error())
		}
	}
	if err == nil {
		return true
	}
	if text == "" {
		text = err.Error()
	}
	r.set(server.DevBuildFailed, text, plugins...)
	r.outMu.Lock()
	defer r.outMu.Unlock()
	r.o.Logger.Error("plugin didn't build", "plugin", strings.Join(plugins, ", "), "command", strings.Join(w.build, " "), "dir", w.dir)
	fmt.Fprintln(r.o.Out, text)
	return false
}

// reload applies a changed kigumi.yml, after building the plugins it adds.
func (r *Runner) reload(ctx context.Context) {
	file := filepath.Base(r.o.ConfigFile)
	reject := func(why string) { r.set(server.DevConfigRejected, why, file) }
	cfg, err := r.o.Load()
	if err == nil {
		if _, aerr := r.adopt(ctx, cfg); aerr != nil {
			r.o.Logger.Warn("kigumi.yml changed", "error", aerr)
		}
	}
	res, err := r.o.Reload(ctx) // it logs what it does, and what is wrong
	var bad *server.RejectedConfig
	switch {
	case ctx.Err() != nil:
	case errors.As(err, &bad):
		reject(strings.Join(bad.Problems, "\n"))
	case err != nil:
		reject(err.Error())
		r.o.Logger.Error("kigumi.yml not applied", "error", err)
	case len(res.NeedsRestart) > 0:
		r.set(server.DevRestartNeeded, strings.Join(res.NeedsRestart, "\n"), file)
		r.o.Logger.Warn("stop kigumi dev and start it again to apply all of kigumi.yml", "settings", strings.Join(res.NeedsRestart, ", "))
		r.touch()
	default:
		r.clear(file)
		r.touch()
	}
}

func (r *Runner) set(state, output string, names ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, n := range names {
		r.state[n] = server.DevPlugin{Name: n, State: state, Since: time.Now().UTC(), Output: output}
	}
}

func (r *Runner) clear(names ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, n := range names {
		delete(r.state, n)
	}
}

// touch says open pages are out of date.
func (r *Runner) touch() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.changed = time.Now()
}

var escapes = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

// plain is s without a terminal's colours.
func plain(s string) string { return strings.TrimSpace(escapes.ReplaceAllString(s, "")) }

// shorten cuts the middle out of s, as a build's first and last lines tell
// the most.
func shorten(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	const cut = "\n[...]\n"
	half := (limit - len(cut)) / 2
	return strings.ToValidUTF8(s[:half], "") + cut + strings.ToValidUTF8(s[len(s)-half:], "")
}
