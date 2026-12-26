package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/server"
)

// drainGrace is how long an external plugin that leaves may still use its
// token, for the requests it has open. A managed one has until its process
// ended.
const drainGrace = 2 * time.Second

// SetLoader tells core how to read kigumi.yml again, for Reload. Call it
// before Start; without it core reloads nothing.
func (c *Core) SetLoader(load func() (*config.Config, error)) { c.load = load }

// conf is kigumi.yml as core uses it now. A reload swaps it whole.
func (c *Core) conf() *config.Config { return c.cfg.Load() }

// useConfig makes cfg the one core uses, for conf and the server at once.
func (c *Core) useConfig(cfg *config.Config) {
	metrics := map[string]*config.PluginMetrics{}
	for _, ref := range cfg.Plugins {
		metrics[ref.Name] = ref.TelemetryMetrics()
	}
	c.settings.Store(&server.PluginSettings{
		IdentityPrefixes: cfg.IdentityPrefixes(), BoundAccounts: cfg.ServiceAccounts(), AssumeAccounts: cfg.AssumeServiceAccounts(),
		ExportEvents: cfg.ExportEvents(), Delegation: cfg.Delegation(), DelegationDeclared: cfg.Permissions.Delegation == config.DelegationDeclared,
		Metrics: metrics,
	})
	c.cfg.Store(cfg)
}

// Check is what is wrong with cfg, given the manifests of its plugins that
// are known. What plugins need of each other is only checked when all are.
func Check(cfg *config.Config, manifests map[string]*manifest.Manifest) []string {
	var problems []string
	add := func(err error) {
		if err != nil {
			problems = append(problems, strings.Split(err.Error(), "\n")...)
		}
	}
	for _, ref := range cfg.Plugins {
		if m := manifests[ref.Name]; m != nil {
			if _, err := m.ResolveConfig(ref.Config); err != nil {
				problems = append(problems, fmt.Sprintf("plugin %s: %v", ref.Name, err))
			}
		}
	}
	for _, err := range ConfigProblems(cfg, manifests) {
		add(err)
	}
	if len(problems) == 0 && !slices.ContainsFunc(cfg.Plugins, func(r config.PluginRef) bool { return manifests[r.Name] == nil }) {
		var nodes []graph.Node
		for _, ref := range cfg.Plugins {
			nodes = append(nodes, *nodeOf(ref, manifests[ref.Name]))
		}
		g, err := graph.Resolve(nodes)
		if err != nil {
			problems = append(problems, err.Error())
		} else if len(g.AllProviders["auth.v1"]) == 0 {
			problems = append(problems, config.NoAuthProvider)
		} else if _, ok := g.Providers["catalog.v1"]; !ok && cfg.Auth.Users == "catalog" {
			problems = append(problems, "auth.users is catalog but no plugin provides catalog.v1")
		} else if _, ok := g.Providers["permission.v1"]; cfg.Permissions.ProviderProblem(ok) != "" {
			problems = append(problems, cfg.Permissions.ProviderProblem(ok))
		} else if msg := cfg.IdentityPrefixProblem(g.AllProviders["auth.v1"]); msg != "" {
			problems = append(problems, msg)
		} else {
			add(CheckTrustRoot(cfg.Plugins, g))
		}
	}
	add(CheckDelegation(cfg.Plugins, manifests))
	return problems
}

// change is what a reload does to one plugin.
type change int

const (
	unchanged change = iota
	update           // the running plugin takes it
	replace          // it stops, and starts as kigumi.yml has it now
)

// changeOf is what the settings that differ between old and next, both of
// one plugin, need. token is the one it runs with.
func changeOf(old, next config.PluginRef, token string) change {
	fields := config.Diff(old, next)
	for _, f := range fields {
		top, _, _ := strings.Cut(f, ".")
		switch top {
		case "run", "url", "token", "tokenFile":
			return replace
		case "env", "config", "telemetry", "database":
			// A process has its environment and config from its start. An
			// external plugin is sent its config again.
			if next.Run != "" {
				return replace
			}
		}
	}
	if next.TokenFile != "" && token != "" {
		if now, err := pluginToken(next); err == nil && now != token {
			return replace // rotated: the same file, another token
		}
	}
	if len(fields) > 0 {
		return update
	}
	return unchanged
}

// Reload reads kigumi.yml again and applies what changed. A file with a
// problem is a *server.RejectedConfig and changes nothing. Plugins that did
// not change keep running. Settings only a restart applies are named in the
// answer and in core's status.
func (c *Core) Reload(ctx context.Context) (*server.Reload, error) {
	c.reloadMu.Lock()
	defer c.reloadMu.Unlock()
	c.mu.Lock()
	reg, mon := c.reg, c.mon
	c.mu.Unlock()
	if !c.ready.Load() || c.isStopped() {
		return nil, errors.New("core is starting or stopping; reload when it is ready")
	}
	// Whoever asked may be gone before it is done, or be a page of a plugin
	// that restarts: a reload is never left half done.
	ctx = context.WithoutCancel(ctx)
	reject := func(problems []string) (*server.Reload, error) {
		c.reloads[resultRejected].Add(1)
		c.setReloadState(true, nil)
		c.logger.Error("kigumi.yml not reloaded: it has problems, and core goes on with the last one", "problems", strings.Join(problems, "; "))
		return nil, &server.RejectedConfig{Problems: problems}
	}
	file, err := c.load()
	if err != nil {
		return reject(strings.Split(err.Error(), "\n"))
	}
	old := c.conf()
	next := old.WithLive(file)

	oldRefs := map[string]config.PluginRef{}
	for _, r := range old.Plugins {
		oldRefs[r.Name] = r
	}
	changes := map[string]change{}
	res := &server.Reload{Added: []string{}, Removed: []string{}, Restarted: []string{}, Updated: []string{}, NeedsRestart: config.Diff(*next, *file), Warnings: []string{}}
	if res.NeedsRestart == nil {
		res.NeedsRestart = []string{}
	}
	for _, r := range next.Plugins {
		was, ok := oldRefs[r.Name]
		delete(oldRefs, r.Name)
		if !ok {
			changes[r.Name] = replace
			res.Added = append(res.Added, r.Name)
			continue
		}
		token := ""
		if e, ok := reg.Get(r.Name); ok {
			token = e.Token
		}
		changes[r.Name] = changeOf(was, r, token)
		switch {
		case changes[r.Name] == replace && r.Run != "":
			res.Restarted = append(res.Restarted, r.Name)
		case changes[r.Name] != unchanged:
			res.Updated = append(res.Updated, r.Name)
		}
	}
	res.Removed = append(res.Removed, slices.Sorted(maps.Keys(oldRefs))...)

	manifests := c.manifestsFor(next, changes)
	problems := c.checkReload(file, next, manifests)
	if len(problems) == 0 && provides(c.runningManifests(), "auth.v1") && !provides(manifests, "auth.v1") {
		// Check leaves this open while a manifest is unknown. Here nobody
		// could sign in to reload again.
		problems = []string{config.NoAuthProvider + "; if an external plugin does, set its plugins[].manifest"}
	}
	if len(problems) > 0 {
		return reject(problems)
	}
	res.Warnings = append(res.Warnings, lostProviders(old, next, c.runningManifests(), manifests)...)

	tried := c.apply(ctx, mon, reg, next, changes)
	if err := c.auditConfigLoad(); err != nil {
		c.logger.Error("audit event not recorded", "type", "core.config.load", "error", err)
	}
	c.reloads[resultApplied].Add(1)
	c.setReloadState(false, res.NeedsRestart)
	select {
	case <-tried:
	case <-time.After(2 * c.startupTimeout):
	}
	for _, d := range reg.Details() {
		if changes[d.Name] == unchanged {
			continue
		}
		for _, cond := range d.Conditions {
			if cond.Type == registry.ConditionStarted && cond.Status == "False" {
				res.Warnings = append(res.Warnings, "plugin "+d.Name+" cannot run: "+cond.Message)
			}
		}
	}
	c.warnConfig(reg)
	c.logger.Info("kigumi.yml reloaded", "added", res.Added, "removed", res.Removed, "restarted", res.Restarted, "updated", res.Updated, "needsRestart", res.NeedsRestart)
	return res, nil
}

// checkReload is what is wrong with file, alone and with the settings core
// keeps until a restart (next). Its messages name no value of a plugin's
// config, which may be a secret: those go to the log.
func (c *Core) checkReload(file, next *config.Config, manifests map[string]*manifest.Manifest) []string {
	var problems []string
	for _, ref := range next.Plugins {
		if m := manifests[ref.Name]; m != nil {
			if _, err := m.ResolveConfig(ref.Config); err != nil {
				c.logger.Error("plugin config does not fit its schema", "plugin", ref.Name, "error", err)
				problems = append(problems, "plugin "+ref.Name+": its config does not fit its config schema; kigumi validate and core's log have the details")
			}
		}
		if ref.TokenFile != "" {
			if _, err := pluginToken(ref); err != nil {
				problems = append(problems, err.Error())
			}
		}
	}
	if len(problems) > 0 {
		return problems
	}
	for _, p := range slices.Concat(Check(next, manifests), Check(file, manifests)) {
		if !slices.Contains(problems, p) {
			problems = append(problems, p)
		}
	}
	return problems
}

func provides(manifests map[string]*manifest.Manifest, capability string) bool {
	for _, m := range manifests {
		if slices.Contains(m.Provides, capability) {
			return true
		}
	}
	return false
}

func (c *Core) runningManifests() map[string]*manifest.Manifest {
	c.wireMu.Lock()
	defer c.wireMu.Unlock()
	out := map[string]*manifest.Manifest{}
	for _, u := range c.units {
		if u.m != nil {
			out[u.name] = u.m
		}
	}
	return out
}

// manifestsFor is what is known of next's plugins: the running manifest of
// one that goes on, the file's of one that starts.
func (c *Core) manifestsFor(next *config.Config, changes map[string]change) map[string]*manifest.Manifest {
	running := c.runningManifests()
	out := map[string]*manifest.Manifest{}
	for _, ref := range next.Plugins {
		m := running[ref.Name]
		if m == nil || changes[ref.Name] == replace {
			if f := fileManifest(ref); f != nil {
				m = f
			} else if changes[ref.Name] == replace && ref.Run != "" {
				m = nil // another program may be another plugin
			}
		}
		if m != nil {
			out[ref.Name] = m
		}
	}
	return out
}

// lostProviders warns of plugins that use a capability, without requiring
// it, whose last provider leaves.
func lostProviders(old, next *config.Config, was, will map[string]*manifest.Manifest) []string {
	provided := func(cfg *config.Config, ms map[string]*manifest.Manifest) map[string]bool {
		out := map[string]bool{}
		for _, r := range cfg.Plugins {
			if m := ms[r.Name]; m != nil {
				for _, c := range m.Provides {
					out[c] = true
				}
			}
		}
		return out
	}
	before, after := provided(old, was), provided(next, will)
	var out []string
	for _, r := range next.Plugins {
		m := will[r.Name]
		if m == nil {
			continue
		}
		for _, c := range m.Optional {
			if before[c] && !after[c] {
				out = append(out, fmt.Sprintf("plugin %s uses %s, which no plugin provides any more", r.Name, c))
			}
		}
	}
	return out
}

// apply moves core from its config to next. The channel closes once every
// plugin that changed had a first try.
//
// The order keeps every moment safe: plugins that leave stop and lose their
// token under the old settings, so none runs without the limits kigumi.yml
// set it; then the settings change; then plugins start under the new ones.
func (c *Core) apply(ctx, mon context.Context, reg *registry.Registry, next *config.Config, changes map[string]change) <-chan struct{} {
	c.wireMu.Lock()
	olds := map[string]*unit{}
	for _, u := range c.units {
		olds[u.name] = u
	}
	var units, start, leave []*unit
	var expected []registry.Expected
	for _, ref := range next.Plugins {
		u := olds[ref.Name]
		delete(olds, ref.Name)
		x := registry.Expected{Name: ref.Name, TrustRoot: ref.TrustRoot, Keep: changes[ref.Name] != replace}
		if changes[ref.Name] == replace {
			if u != nil {
				leave = append(leave, u)
			}
			u = newUnit(ref)
			start = append(start, u)
		}
		if u.node != nil {
			x.Mount, x.Provides = u.node.Mount, u.node.Provides
		}
		units, expected = append(units, u), append(expected, x)
	}
	for _, u := range olds {
		leave = append(leave, u)
	}
	c.wireMu.Unlock()

	// Their loops first, so none brings its plugin back.
	for _, u := range leave {
		u.stop()
	}
	for _, u := range leave {
		<-u.done
		reg.Drain(u.name)
	}
	c.wireMu.Lock()
	c.units = units
	reg.SetExpected(expected, requiredCapabilities(next))
	c.rebuild(reg)
	c.wireMu.Unlock()
	var wg sync.WaitGroup
	for _, u := range leave {
		wg.Go(func() { c.end(ctx, reg, u.name) })
	}
	wg.Wait()

	c.useConfig(next)

	var tried sync.WaitGroup
	for _, u := range start {
		tried.Add(1)
		c.launch(mon, reg, u, tried.Done)
	}
	for _, ref := range next.Plugins {
		if changes[ref.Name] == update {
			tried.Add(1)
			u := units[slices.IndexFunc(units, func(u *unit) bool { return u.name == ref.Name })]
			u.next.Store(&refUpdate{ref, sync.OnceFunc(tried.Done)})
			u.again()
		}
	}
	// A conflict may be gone with a plugin that left, or with the order.
	for _, u := range units {
		u.again()
	}
	all := make(chan struct{})
	go func() { tried.Wait(); close(all) }()
	return all
}

// end stops a plugin that left, gives its open requests time, and then takes
// its token. Its data directory stays.
func (c *Core) end(ctx context.Context, reg *registry.Registry, name string) {
	c.mu.Lock()
	p := c.procs[name]
	c.mu.Unlock()
	if p != nil {
		sctx, cancel := context.WithTimeout(ctx, failedStartStopTimeout)
		defer cancel()
		if err := p.Stop(sctx); err != nil {
			c.logger.Error("plugin did not stop cleanly", "plugin", name, "error", err)
		}
		c.mu.Lock()
		delete(c.procs, name)
		c.startOrder = slices.DeleteFunc(c.startOrder, func(n string) bool { return n == name })
		c.mu.Unlock()
	} else if _, ok := reg.Caller(name); ok {
		time.Sleep(drainGrace)
	}
	reg.Forget(name)
}

// The results kigumi_config_reloads_total counts.
const (
	resultApplied = iota
	resultRejected
)

func (c *Core) setReloadState(rejected bool, needsRestart []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rejected = rejected
	if !rejected {
		c.needsRestart = needsRestart
	}
}

// reloadCondition says whether core runs with kigumi.yml as it was last read.
func (c *Core) reloadCondition() plugin.Condition {
	c.mu.Lock()
	defer c.mu.Unlock()
	cond := plugin.Condition{Type: "ConfigCurrent", Status: "True", Reason: "Current"}
	switch {
	case c.rejected:
		cond.Status, cond.Reason, cond.Severity = "False", "Rejected", plugin.SeverityWarning
		cond.Message = "the last reload found problems in kigumi.yml; core goes on with the one before"
	case len(c.needsRestart) > 0:
		cond.Status, cond.Reason, cond.Severity = "False", "RestartNeeded", plugin.SeverityInfo
		cond.Message = "restart core to apply " + strings.Join(c.needsRestart, ", ")
	}
	return cond
}
