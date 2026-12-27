package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// Each plugin of kigumi.yml has a loop of its own (run) that works towards
// one state: started, its manifest read and checked, its place in the graph
// taken, its config pushed. What fails is recorded as the plugin's problem
// and tried again, and nothing waits for it. Once a plugin is configured the
// registry's monitor takes over; the loop only runs again when the graph
// drops the plugin.

const (
	bringUpBackoffMin = 500 * time.Millisecond
	bringUpBackoffMax = 30 * time.Second
	// silentTries is how many tries in a row a managed plugin may leave
	// its manifest unanswered before core restarts it.
	silentTries = 3
)

// Why core cannot run a plugin: the reasons of its Started condition.
const (
	problemStart    = "StartFailed"
	problemExits    = "ProgramExits"
	problemSilent   = "ManifestUnavailable"
	problemManifest = "ManifestInvalid"
	problemRefused  = "Refused"
	problemConflict = "Conflict"
	problemConfig   = "ConfigInvalid"
	problemPush     = "ConfigNotTaken"
)

// unit is one plugin of kigumi.yml as its loop runs it.
type unit struct {
	name string
	// elsewhere is whether its url says where it runs; a reload that changes
	// that makes another unit.
	elsewhere bool
	kick      chan struct{} // holds one: try again now
	// next is what a reload changed; the loop takes it. stale says to read
	// the manifest and admit the plugin again.
	next  atomic.Pointer[refUpdate]
	stale atomic.Bool
	stop  context.CancelFunc
	done  chan struct{} // closed once the loop ended

	// Only the loop uses these, once it runs.
	ref        config.PluginRef
	client     *plugin.Client
	token      string
	configured bool
	silent     int // tries in a row without a manifest

	// Under Core.wireMu.
	node *graph.Node // its place in the graph: its manifest file's guess, then its manifest's
	m    *manifest.Manifest
}

// refUpdate is a plugin's changed settings; tried is called once the loop
// worked on them.
type refUpdate struct {
	ref   config.PluginRef
	tried func()
}

// newUnit is ref's, holding the place in the graph its manifest file says it
// takes, so a later plugin that conflicts with it does not get in while it
// starts.
func newUnit(ref config.PluginRef) *unit {
	u := &unit{name: ref.Name, elsewhere: ref.URL != "", ref: ref, kick: make(chan struct{}, 1), done: make(chan struct{}), stop: func() {}}
	if m := fileManifest(ref); m != nil {
		u.node = nodeOf(ref, m)
	}
	return u
}

// fileManifest is what ref's manifest file says of it, nil without one.
func fileManifest(ref config.PluginRef) *manifest.Manifest {
	f := ref.ManifestFile()
	if f == "" {
		return nil
	}
	m, err := manifest.LoadFile(f)
	if err != nil {
		return nil
	}
	m.Name = ref.Name // the file has its default name
	return m
}

// nodeOf is ref's place in the graph with manifest m.
func nodeOf(ref config.PluginRef, m *manifest.Manifest) *graph.Node {
	mount := ref.Mount
	if mount == "" {
		mount = m.DefaultMount()
	}
	reqs := slices.Concat(m.Requires, ref.Requires)
	slices.Sort(reqs)
	return &graph.Node{Name: ref.Name, Provides: m.Provides, Requires: slices.Compact(reqs), Optional: m.Optional, Mount: mount}
}

// launch starts u's loop, unless core is stopping.
func (c *Core) launch(ctx context.Context, reg *registry.Registry, u *unit, tried func()) {
	ctx, cancel := context.WithCancel(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		cancel()
		close(u.done)
		tried()
		return
	}
	u.stop = cancel
	c.loops.Go(func() {
		defer close(u.done)
		defer cancel()
		c.run(ctx, reg, u, tried)
	})
}

// again has u's loop try now rather than after its wait.
func (u *unit) again() {
	select {
	case u.kick <- struct{}{}:
	default:
	}
}

// problem is why a try failed: what admins see, and err for the log.
type problem struct {
	reason, message string
	err             error
}

// run works on u until ctx ends. tried is called once, after the first try.
func (c *Core) run(ctx context.Context, reg *registry.Registry, u *unit, tried func()) {
	tried = sync.OnceFunc(tried)
	defer tried()
	defer func() {
		if n := u.next.Swap(nil); n != nil {
			n.tried()
		}
	}()
	backoff := bringUpBackoffMin
	for {
		n := u.next.Swap(nil)
		if n != nil {
			u.ref, u.configured = n.ref, false
		}
		if u.stale.Swap(false) {
			u.configured = false
		}
		p := c.bringUp(ctx, reg, u)
		if ctx.Err() != nil {
			if n != nil {
				n.tried()
			}
			return
		}
		var wait <-chan time.Time
		if p == nil {
			reg.ClearProblem(u.ref.Name)
			backoff = bringUpBackoffMin
		} else {
			if reg.SetProblem(u.ref.Name, registry.Problem{Reason: p.reason, Message: p.message}) {
				c.logger.Error("plugin cannot run; the others go on", "plugin", u.ref.Name, "reason", p.reason, "error", p.err)
			}
			// Spread out, so plugins that failed together don't retry together.
			wait = time.After(backoff/2 + rand.N(backoff/2+1))
			backoff = min(backoff*2, bringUpBackoffMax)
		}
		tried()
		if n != nil {
			n.tried()
		}
		select {
		case <-ctx.Done():
			return
		case <-u.kick:
		case <-wait:
		}
	}
}

// bringUp takes u from wherever it is to configured; nil when it is there.
func (c *Core) bringUp(ctx context.Context, reg *registry.Registry, u *unit) *problem {
	name := u.ref.Name
	if _, ok := reg.Get(name); ok && u.configured {
		return nil
	}
	u.configured = false
	if u.client == nil {
		if err := c.connect(ctx, u); err != nil {
			return &problem{problemStart, startMessage(err), err}
		}
	}
	reg.SetStarting(name, u.token)

	mctx, cancel := context.WithTimeout(ctx, c.startupTimeout)
	defer cancel()
	var m *manifest.Manifest
	if err := c.retry(mctx, func() (err error) { m, err = u.client.Manifest(mctx); return }); err != nil {
		if bad := (*plugin.BadManifestError)(nil); errors.As(err, &bad) {
			return &problem{problemManifest, "its manifest is not valid; core's log has the details", err}
		}
		if u.silent++; u.silent >= silentTries {
			u.silent = 0
			c.mu.Lock()
			p := c.procs[name]
			c.mu.Unlock()
			if p != nil {
				p.Kill() // its supervisor starts it again
			}
		}
		c.mu.Lock()
		p := c.procs[name]
		c.mu.Unlock()
		if p != nil && p.StartError() != nil {
			return &problem{problemStart, startMessage(p.StartError()), p.StartError()}
		}
		if p != nil && !p.Running() {
			return &problem{problemExits, "its program stops soon after it starts; its last log lines tell why", err}
		}
		return &problem{problemSilent, "it does not answer; core keeps trying", fmt.Errorf("fetch manifest: %w", err)}
	}
	u.silent = 0
	node := nodeOf(u.ref, m)
	mount, reqs := node.Mount, node.Requires
	reg.SetKnown(name, mount, m.Provides)
	c.manifestCopyDrift(u.ref, m)
	if err := c.admissible(u.ref, m); err != nil {
		c.wire(reg, u, nil, nil)
		return &problem{problemRefused, strings.ReplaceAll(err.Error(), "\n", "; "), err}
	}
	if err := c.wire(reg, u, m, node); err != nil {
		return &problem{problemConflict, strings.ReplaceAll(err.Error(), "\n", "; "), err}
	}

	resolved, err := m.ResolveConfig(u.ref.Config)
	if err != nil {
		// Its place in the graph stays taken: another plugin must not
		// become the provider because this one's config has a typo.
		return &problem{problemConfig, "its config in kigumi.yml does not fit its config schema; core's log has the details", err}
	}
	c.setEnvConfig(name, resolved)
	// Registered before the push so the plugin can call its providers with
	// its token while it becomes healthy; it stays "starting" until then.
	if !c.register(reg, u, &registry.Entry{Name: name, Mount: mount, Manifest: m, Client: u.client, Requires: reqs, Optional: m.Optional, Config: resolved, RawConfig: u.ref.Config, Token: u.token, Isolation: u.ref.Isolation, Nav: u.ref.Nav, Title: u.ref.Title}) {
		return &problem{problemConflict, "an earlier plugin in kigumi.yml took its place", errors.New("dropped from the graph while starting")}
	}
	pctx, pcancel := context.WithTimeout(ctx, c.startupTimeout)
	defer pcancel()
	if err := c.pushConfig(pctx, reg, u.client, name, resolved); err != nil {
		return &problem{problemPush, "it did not take its config; core keeps trying", fmt.Errorf("push config: %w", err)}
	}
	reg.ClearProblem(name)
	reg.SetConfigured(name)
	u.configured = true

	hctx, hcancel := context.WithTimeout(ctx, c.startupTimeout)
	defer hcancel()
	if err := c.retry(hctx, func() error { return u.client.Health(hctx) }); err != nil {
		if ctx.Err() == nil {
			c.logger.Warn("plugin is not ready yet; the others go on", "plugin", name, "error", err)
		}
		return nil // the monitor watches it from here
	}
	reg.SetHealth(name, true, nil)
	if m.Auth != nil {
		// The manifest was read before the plugin had its config, so a
		// configured sign-in label and icon are only visible now.
		if m, err := u.client.Manifest(hctx); err == nil {
			adoptAuthDisplay(reg, name, m)
		}
	}
	return nil
}

// connect makes u's client, starting its process when core runs it.
func (c *Core) connect(ctx context.Context, u *unit) error {
	token, err := pluginToken(u.ref)
	if err != nil {
		return err
	}
	var client *plugin.Client
	if u.ref.Run != "" {
		if token, err = identity.GenerateToken(); err != nil {
			return fmt.Errorf("generate token: %w", err)
		}
		client, err = c.startManaged(ctx, u, token)
	} else {
		client, err = plugin.NewURLClient(u.ref.Name, u.ref.URL, token)
	}
	if err != nil {
		return err
	}
	if c.lookup != nil {
		client.SetLookup(c.lookup)
	}
	if c.contracts != nil {
		client.WrapTransport(c.contracts.Wrap(u.ref.Name))
	}
	client.WrapTransport(c.tracing.Wrap(u.ref.Name))
	u.client, u.token = client, token
	return nil
}

// startMessage is err, a failed start, for admins: no paths.
func startMessage(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "a file it needs to start is missing; core's log names it"
	case errors.Is(err, fs.ErrPermission):
		return "core has no permission to start it; core's log has the details"
	}
	return "it cannot be started; core's log has the details"
}

// admissible says why a plugin with manifest m may not run as ref, or nil.
func (c *Core) admissible(ref config.PluginRef, m *manifest.Manifest) error {
	var errs []error
	if m.Name != ref.Name {
		errs = append(errs, fmt.Errorf("manifest name is %q, must equal the configured name", m.Name))
	}
	if err := localFSProblem(ref, m); err != nil {
		errs = append(errs, err)
	}
	if ref.Identity != nil && !slices.Contains(m.Provides, "auth.v1") {
		errs = append(errs, errors.New("identity is only for auth plugins (auth.v1 providers)"))
	}
	if err := trustRootProblem(ref, m.Provides); err != nil {
		errs = append(errs, err)
	}
	if err := CheckDelegation([]config.PluginRef{ref}, map[string]*manifest.Manifest{ref.Name: m}); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func localFSProblem(ref config.PluginRef, m *manifest.Manifest) error {
	if ref.URL != "" && m.Runtime.LocalFS && !ref.SharedFS {
		return errors.New("manifest requires localFs but the plugin is external; set sharedFs: true if it shares core's filesystem")
	}
	return nil
}

// ConfigProblems is what in kigumi.yml does not fit the plugins' manifests,
// beyond what the graph and CheckTrustRoot find. A running core works around
// each and warns; kigumi validate fails on them. Plugins without a manifest
// in manifests are not judged.
func ConfigProblems(cfg *config.Config, manifests map[string]*manifest.Manifest) []error {
	out := slices.Concat(pickerProblems(cfg.Pickers, manifests), navProblems(cfg.Plugins, manifests))
	for _, ref := range cfg.Plugins {
		if m := manifests[ref.Name]; m != nil {
			if err := localFSProblem(ref, m); err != nil {
				out = append(out, fmt.Errorf("plugin %s: %w", ref.Name, err))
			}
		}
	}
	for _, s := range cfg.Audit.Sinks {
		if m := manifests[s.Plugin]; m != nil && !slices.Contains(m.Provides, auditSinkCapability) {
			out = append(out, fmt.Errorf("audit.sinks: %s does not provide %s", s.Plugin, auditSinkCapability))
		}
	}
	return out
}

// wire gives u its place in the graph, nil for none, and swaps the graph.
// It returns why u has none when another plugin is in its way. The loops of
// the others run again when the plugins in the graph, or those refused,
// changed: a conflict may be gone, or be new.
func (c *Core) wire(reg *registry.Registry, u *unit, m *manifest.Manifest, node *graph.Node) error {
	c.wireMu.Lock()
	defer c.wireMu.Unlock()
	u.node, u.m = node, m
	refused, changed := c.rebuild(reg)
	if changed {
		for _, o := range c.units {
			if o != u {
				o.again()
			}
		}
	}
	return refused[u.name]
}

// rebuild swaps in the graph of every unit with a place; c.wireMu is held.
// changed says whether other plugins are in it than before.
func (c *Core) rebuild(reg *registry.Registry) (refused map[string]error, changed bool) {
	var nodes []graph.Node
	for _, o := range c.units {
		if o.node != nil {
			nodes = append(nodes, *o.node)
		}
	}
	g, refused := graph.Build(nodes)
	before, after := reg.Order(), slices.Clone(g.Order)
	reg.SetGraph(g)
	slices.Sort(before)
	slices.Sort(after)
	return refused, !slices.Equal(before, after)
}

// register adds u's entry unless the graph dropped u meanwhile.
func (c *Core) register(reg *registry.Registry, u *unit, e *registry.Entry) bool {
	c.wireMu.Lock()
	defer c.wireMu.Unlock()
	if !slices.Contains(reg.Order(), e.Name) {
		return false
	}
	reg.Add(e)
	return true
}

// setEnvConfig gives a managed plugin its config for its next start.
func (c *Core) setEnvConfig(name string, resolved map[string]any) {
	c.mu.Lock()
	p := c.procs[name]
	c.mu.Unlock()
	if p == nil {
		return
	}
	if raw, err := json.Marshal(resolved); err == nil {
		p.SetEnv("KIGUMI_CONFIG", string(raw))
	}
}

// manifestCopyDrift warns when plugins[].manifest, a copy for kigumi
// validate and schema, is not what the plugin serves. The plugin runs as it is.
func (c *Core) manifestCopyDrift(ref config.PluginRef, m *manifest.Manifest) {
	if ref.Manifest == "" {
		return
	}
	if cp, err := manifest.LoadFile(ref.Manifest); err != nil {
		c.logger.Warn("plugins[].manifest unreadable: kigumi validate cannot check this plugin", "plugin", ref.Name, "error", err)
	} else if d := manifestDrift(m, cp); len(d) > 0 {
		c.logger.Warn("plugins[].manifest is out of date: update it from the plugin's --manifest", "plugin", ref.Name, "differences", strings.Join(d, "; "))
	}
}

// expect declares every plugin of kigumi.yml to reg, with what its manifest
// file says of it, so that a plugin that never starts is still known by its
// path and capabilities.
func (c *Core) expect(reg *registry.Registry) {
	c.wireMu.Lock()
	defer c.wireMu.Unlock()
	var xs []registry.Expected
	for _, u := range c.units {
		x := registry.Expected{Name: u.name, Mount: u.ref.Mount, TrustRoot: u.ref.TrustRoot}
		if u.node != nil {
			x.Mount, x.Provides = u.node.Mount, u.node.Provides
		}
		xs = append(xs, x)
	}
	reg.SetExpected(xs, requiredCapabilities(c.conf()))
	c.rebuild(reg)
}

// requiredCapabilities are those cfg says must be there, so they count as
// unavailable, never as not installed.
func requiredCapabilities(cfg *config.Config) []string {
	if p := cfg.Permissions; p.Required || p.PluginAccess != nil && *p.PluginAccess {
		return []string{"permission.v1"}
	}
	return nil
}

// configCondition is core's own condition about kigumi.yml as a whole: what
// it needs that no plugin gives. It is told once every plugin is known.
func (c *Core) configCondition(reg *registry.Registry) plugin.Condition {
	cond := plugin.Condition{Type: "PluginsComplete", Status: "True", Reason: "Complete"}
	if !reg.AllKnown() {
		cond.Status, cond.Reason, cond.Message = "Unknown", "PluginsStarting", "some plugins have not started yet"
		return cond
	}
	var missing []string
	if len(reg.Providers("auth.v1")) == 0 {
		missing = append(missing, config.NoAuthProvider)
	}
	if c.conf().Auth.Users == "catalog" && len(reg.Providers("catalog.v1")) == 0 {
		missing = append(missing, "auth.users is catalog but no plugin provides catalog.v1")
	}
	if msg := c.conf().Permissions.ProviderProblem(len(reg.Providers("permission.v1")) > 0); msg != "" {
		missing = append(missing, msg)
	}
	for _, s := range c.conf().Audit.Sinks {
		if !reg.Provides(s.Plugin, auditSinkCapability) && !reg.MayProvide(s.Plugin, auditSinkCapability) {
			missing = append(missing, fmt.Sprintf("audit.sinks: %s does not provide %s, so it gets no audit events", s.Plugin, auditSinkCapability))
		}
	}
	if len(missing) > 0 {
		cond.Status, cond.Reason, cond.Severity = "False", "ProviderMissing", plugin.SeverityError
		cond.Message = strings.Join(missing, "; ")
	}
	return cond
}

// warnConfig logs what in kigumi.yml has no effect with the plugins as they
// are: names of pickers, badges, nav entries and sinks that are not there.
func (c *Core) warnConfig(reg *registry.Registry) {
	c.wireMu.Lock()
	manifests := map[string]*manifest.Manifest{}
	for _, u := range c.units {
		if u.m != nil {
			manifests[u.name] = u.m
		}
	}
	c.wireMu.Unlock()
	for _, err := range slices.Concat(pickerProblems(c.conf().Pickers, manifests), navProblems(c.conf().Plugins, manifests)) {
		c.logger.Warn("kigumi.yml: " + err.Error())
	}
	named := map[string]bool{}
	for _, s := range c.conf().Audit.Sinks {
		named[s.Plugin] = true
	}
	for _, p := range reg.Providers(auditSinkCapability) {
		if !named[p] {
			c.logger.Warn("plugin provides audit-sink.v1 but audit.sinks does not name it: core sends it no audit events", "plugin", p)
		}
	}
	if c.conf().Permissions.Delegation == config.DelegationDeclared {
		for _, msg := range UndeclaredDelegation(c.conf().Plugins, manifests) {
			c.logger.Warn(msg)
		}
	}
	if cond := c.configCondition(reg); cond.Status == "False" {
		c.logger.Error("kigumi.yml: " + cond.Message)
	}
}
