package core

import (
	"context"
	"errors"
	"slices"
	"sync"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// Each replica of a plugin that runs elsewhere gets its config from core
// before it gets traffic, and core reads its manifest first: during an upgrade
// some replicas are of another version. One that can stand in for the version
// core goes by takes traffic beside it. Any other gets its config too, so it
// is ready and the platform goes on replacing the old ones, and takes over
// when the last of those is gone.

// pushConfig gives the plugin its config, every replica of it when it has
// several. It fails when none took it.
func (c *Core) pushConfig(ctx context.Context, reg *registry.Registry, client *plugin.Client, name string, resolved map[string]any) error {
	if !client.Replicated() {
		return client.PushConfig(ctx, resolved)
	}
	if p := client.Probe(ctx); !p.Answered {
		return p.Err
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var failed error
	took := 0
	for _, r := range client.Replicas() {
		wg.Go(func() {
			err := c.takeReplica(ctx, reg, name, r)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				took++
			} else if failed == nil {
				failed = err
			}
		})
	}
	wg.Wait()
	if took == 0 && failed == nil {
		failed = errors.New("no replica answers")
	}
	if took > 0 {
		return nil
	}
	return failed
}

// takeReplica reads r's manifest, sends it its config and lets it take
// traffic when it can stand in for the version core goes by.
func (c *Core) takeReplica(ctx context.Context, reg *registry.Registry, name string, r *plugin.Replica) error {
	e, ok := reg.Get(name)
	if !ok {
		return errors.New("the plugin is not there any more")
	}
	m, err := r.Manifest(ctx)
	if err != nil {
		if bad := (*plugin.BadManifestError)(nil); errors.As(err, &bad) {
			c.logger.Error("a replica of a plugin can't be used", "plugin", name, "replica", r.Label(), "error", err)
			r.Take(nil, plugin.HeldInvalid)
		}
		return err
	}
	if m.Name != name {
		c.logger.Error("a replica of a plugin can't be used: it is another plugin", "plugin", name, "replica", r.Label(), "is", m.Name)
		r.Take(m, plugin.HeldInvalid)
		return errors.New("its replica is plugin " + m.Name)
	}
	cfg, err := m.ResolveConfig(e.RawConfig)
	if err != nil {
		c.logger.Error("a replica of a plugin can't be used: the plugin's config does not fit it", "plugin", name, "replica", r.Label(), "version", m.Version, "error", err)
		r.Take(m, plugin.HeldInvalid)
		return err
	}
	if err := r.PushConfig(ctx, cfg); err != nil {
		return err
	}
	held := ""
	if !standsIn(e.Manifest, m) {
		held = plugin.HeldVersion
	}
	r.Take(m, held)
	c.logger.Info("a replica of a plugin has its config", "plugin", name, "replica", r.Label(), "version", m.Version, "waits", held)
	return nil
}

// standsIn reports whether a replica with manifest m can answer what core
// sends to one with manifest old: it has all that offers, in the same place,
// and needs nothing more.
func standsIn(old, m *manifest.Manifest) bool {
	within := func(all, some []string) bool {
		return !slices.ContainsFunc(some, func(x string) bool { return !slices.Contains(all, x) })
	}
	return within(m.Provides, old.Provides) && within(old.Requires, m.Requires) && old.Mount == m.Mount && old.Runtime == m.Runtime
}

// tendReplicas gives new replicas of name their config, and goes on with
// another version once none of the one core goes by is left.
func (c *Core) tendReplicas(ctx context.Context, reg *registry.Registry, name string) {
	e, ok := reg.Get(name)
	if !ok {
		return
	}
	for _, r := range e.Client.Untaken() {
		r.Work(func() {
			tctx, cancel := context.WithTimeout(ctx, c.startupTimeout)
			defer cancel()
			if err := c.takeReplica(tctx, reg, name, r); err != nil && ctx.Err() == nil {
				c.logger.Warn("a replica of a plugin did not take its config; core tries again", "plugin", name, "replica", r.Label(), "error", err)
			}
		})
	}
	m := e.Client.Successor(e.Manifest.Version)
	if m == nil {
		return
	}
	c.logger.Info("plugin goes on with another version", "plugin", name, "from", e.Manifest.Version, "to", m.Version)
	if rewired(e.Manifest, m) {
		c.refresh(name)
		return
	}
	if _, err := c.reresolve(reg, e, m); err != nil {
		c.logger.Warn("plugin can't go on with another version", "plugin", name, "version", m.Version, "error", err)
	}
}

// configSettled sends the plugins that run elsewhere their config again, from
// one replica of core: while the replicas had different ones, as in a rolling
// change of kigumi.yml, one with the old config may have been the last to send
// it.
func (c *Core) configSettled() {
	if !c.replicas.First() {
		return
	}
	c.wireMu.Lock()
	defer c.wireMu.Unlock()
	for _, u := range c.units {
		if u.elsewhere {
			c.logger.Info("every replica of core has the same config again, so the plugin gets it once more", "plugin", u.name)
			u.stale.Store(true)
			u.again()
		}
	}
}
