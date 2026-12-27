// Package registry is core's concurrency-safe runtime view of configured
// plugins: lookups by name, mount, capability and token, plus per-plugin
// status computed from health results and dependency state.
package registry

import (
	"context"
	"crypto/subtle"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
)

// Status is a plugin's runtime status.
type Status string

const (
	StatusStarting  Status = "starting"
	StatusReady     Status = "ready"
	StatusDegraded  Status = "degraded"
	StatusUnhealthy Status = "unhealthy"
	StatusStopped   Status = "stopped"
)

// Entry is one configured plugin.
type Entry struct {
	Name     string
	Mount    string
	Manifest *manifest.Manifest
	Client   *plugin.Client
	Requires []string       // effective
	Optional []string       // from the manifest; never affects status or order
	Config   map[string]any // resolved
	// RawConfig is the plugin's config from kigumi.yml before defaults, kept
	// to resolve it again against a restarted plugin's manifest.
	RawConfig map[string]any
	Token     string
	// Isolation is how other plugins' pages embed this plugin's UI
	// extensions: "kit", "frame" or "native" (kigumi.yml).
	Isolation string
	// Nav is kigumi.yml's change to the plugin's nav entry, nil for none.
	Nav *config.Nav
	// Title is kigumi.yml's name of the plugin for people, "" for none.
	Title string
}

// NavEntry is the plugin's entry in the navigation: the manifest's, with
// kigumi.yml's changes; nil for none.
func (e *Entry) NavEntry() *manifest.Nav {
	if e.Manifest == nil || e.Manifest.UI == nil {
		return nil
	}
	var n manifest.Nav
	if own := e.Manifest.UI.Nav; own != nil {
		n = *own
		if n.Badge != "" {
			n.Badge = e.Name + "/" + n.Badge // a ref, as the operator's
		}
	} else if e.Nav == nil {
		return nil
	}
	if o := e.Nav; o != nil {
		if o.Hidden {
			return nil
		}
		if o.Label != "" {
			n.Label = o.Label
		}
		if o.Icon != "" {
			n.Icon = o.Icon
		}
		if o.Order != nil {
			n.Order = *o.Order
		}
		switch o.Badge {
		case "":
		case config.NoBadge:
			n.Badge = ""
		default:
			n.Badge = o.Badge
		}
	}
	if n.Label == "" {
		return nil
	}
	return &n
}

// PluginState is the externally visible state of one plugin.
type PluginState struct {
	Name      string   `json:"name"`
	Mount     string   `json:"mount"`
	Version   string   `json:"version"`
	Status    Status   `json:"status"`
	Provides  []string `json:"provides"`
	Requires  []string `json:"requires"`
	Optional  []string `json:"optional"`
	LastError string   `json:"-"` // internal detail (socket paths, URLs): never served
}

type health struct {
	seen        bool // a health result has been recorded
	healthy     bool
	everHealthy bool
	stopped     bool
	configured  bool     // core pushed its config once
	problem     *Problem // why core cannot run it now, nil for none
	restarted   bool     // the process was restarted and has not passed a poll since
	resyncing   bool     // a Resync is in flight
	lastError   string

	// What the latest poll answered: the plugin's status text and
	// conditions.
	text       string
	conditions []plugin.Condition
	// misses counts polls in a row the plugin did not answer at all, once
	// it was ready since it last started (up); killed says core ended it
	// for that and it has not started again.
	misses int
	up     bool
	killed bool
	// requested says a restart was asked for (MarkRequested) and the
	// process has not started again.
	requested bool
	// restarts counts its process's restarts, livenessKills those core
	// caused; lastRestart is when and why the latest was.
	restarts, livenessKills int
	lastRestart             time.Time
	lastRestartReason       string
	// restartsBy counts its restarts by reason, as lastRestartReason says.
	restartsBy map[string]int
	// status is the status the monitor last saw, since when.
	status Status
	since  time.Time
}

// Registry holds the configured plugins and their health.
type Registry struct {
	mu sync.RWMutex
	// g is the graph of the plugins that fit together now; SetGraph swaps
	// it whole, so a reader never sees half a change.
	g *graph.Graph
	// expected are kigumi.yml's plugins, in its order, whether or not
	// their manifest was read; required are capabilities that never count
	// as not installed.
	expected []*expected
	required map[string]bool
	// serving are the ready providers by capability, as capabilityChanges
	// last told.
	serving map[string][]string
	// draining are plugins on their way out: they get no new calls, and may
	// make those their open requests need until Forget.
	draining map[string]*Entry
	// starting are the tokens of plugins that run, by name (see SetStarting).
	starting map[string]string
	// settled says every expected plugin had its first try (see Settle).
	settled bool
	entries map[string]*Entry
	health  map[string]*health
}

// expected is what core knows of a configured plugin before, or without, an
// entry: provides and mount are its manifest's once known, until then a
// guess from its manifest file, if there is one.
type expected struct {
	name      string
	mount     string
	trustRoot bool
	provides  []string
	known     bool
}

// Problem is why core cannot run a plugin now, as its Started condition.
// Message is for admins: no paths, addresses or config values.
type Problem struct {
	Reason, Message string
	since           time.Time
}

// New returns an empty registry for the given dependency graph.
func New(g *graph.Graph) *Registry {
	return &Registry{
		g:       g,
		entries: map[string]*Entry{},
		health:  map[string]*health{},

		required: map[string]bool{},
		draining: map[string]*Entry{},
		starting: map[string]string{},
	}
}

// Expect declares a plugin of kigumi.yml before its manifest is read, in
// kigumi.yml's order. mount and provides are a guess, empty for none.
func (r *Registry) Expect(name, mount string, trustRoot bool, provides []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.expected = append(r.expected, &expected{name: name, mount: mount, trustRoot: trustRoot, provides: provides})
	if r.health[name] == nil {
		r.health[name] = &health{}
	}
}

// SetKnown records what an expected plugin's manifest says.
func (r *Registry) SetKnown(name, mount string, provides []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if x := r.expectedLocked(name); x != nil {
		x.known, x.mount, x.provides = true, mount, provides
	}
}

// SetStarting records the token a plugin has before core adds it: it runs,
// and may call core, while core still reads its manifest.
func (r *Registry) SetStarting(name, token string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.starting[name] = token
}

// Starting reports whether token is that of a plugin core knows but has not
// added yet (see SetStarting), comparing in constant time.
func (r *Registry) Starting(token string) bool {
	if token == "" {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	found := false
	for _, t := range r.starting {
		if t != "" && subtle.ConstantTimeCompare([]byte(token), []byte(t)) == 1 {
			found = true
		}
	}
	return found
}

// Known reports whether name is no plugin of kigumi.yml, or one whose
// manifest was read: what it provides is certain.
func (r *Registry) Known(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	x := r.expectedLocked(name)
	return x == nil || x.known
}

// AllKnown reports whether every expected plugin's manifest was read.
func (r *Registry) AllKnown() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return !slices.ContainsFunc(r.expected, func(x *expected) bool { return !x.known })
}

func (r *Registry) expectedLocked(name string) *expected {
	for _, x := range r.expected {
		if x.name == name {
			return x
		}
	}
	return nil
}

// Drain takes name out of what core calls and serves; its own calls still
// work until Forget.
func (r *Registry) Drain(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.entries[name]; e != nil {
		r.draining[name] = e
		delete(r.entries, name)
	}
}

// Forget ends what is left of a plugin: its token, and, unless it is still
// expected, all that is known of it.
func (r *Registry) Forget(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.draining, name)
	delete(r.starting, name)
	delete(r.health, name)
	if r.expectedLocked(name) != nil {
		r.health[name] = &health{}
	}
}

// Caller is the entry of a plugin that may call core: a running one, or one
// on its way out.
func (r *Registry) Caller(name string) (*Entry, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e := r.entries[name]
	if e == nil {
		e = r.draining[name]
	}
	return e, e != nil
}

// Expected is one of kigumi.yml's plugins, for SetExpected; see Expect.
type Expected struct {
	Name, Mount string
	TrustRoot   bool
	Provides    []string
	// Keep keeps what is known of the plugin: it goes on as it is.
	Keep bool
}

// SetExpected replaces the plugins of kigumi.yml, and the capabilities it
// requires (see Require), at once.
func (r *Registry) SetExpected(plugins []Expected, required []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var next []*expected
	for _, p := range plugins {
		x := &expected{name: p.Name, mount: p.Mount, trustRoot: p.TrustRoot, provides: p.Provides}
		if old := r.expectedLocked(p.Name); p.Keep && old != nil && old.known {
			x.known, x.provides = true, old.provides
		}
		next = append(next, x)
		if r.health[p.Name] == nil {
			r.health[p.Name] = &health{}
		}
	}
	r.expected = next
	r.required = map[string]bool{}
	for _, c := range required {
		r.required[c] = true
	}
}

// Require makes capability count as installed though no plugin provides it,
// so calls to it are refused as unavailable: kigumi.yml says it must be there.
func (r *Registry) Require(capability string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.required[capability] = true
}

// Settle records that every expected plugin had its first try. Until then
// one core knows nothing of may be of the trust root though kigumi.yml does
// not confirm it, so that forgetting trustRoot does not leave permissions
// off while core starts.
func (r *Registry) Settle() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settled = true
}

// SetGraph swaps the graph and drops the entries of plugins not in it.
func (r *Registry) SetGraph(g *graph.Graph) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.g = g
	for name := range r.entries {
		if !slices.Contains(g.Order, name) {
			delete(r.entries, name)
		}
	}
}

// Order is the graph's order now.
func (r *Registry) Order() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.g.Order)
}

// SetProblem records why core cannot run name now; it reports whether that
// is news. ClearProblem forgets it.
func (r *Registry) SetProblem(name string, p Problem) (news bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.health[name]
	if h == nil {
		return false
	}
	if h.problem != nil && h.problem.Reason == p.Reason && h.problem.Message == p.Message {
		return false
	}
	p.since = time.Now()
	h.problem = &p
	return true
}

// ClearProblem forgets name's problem.
func (r *Registry) ClearProblem(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h := r.health[name]; h != nil {
		h.problem = nil
	}
}

// SetConfigured records that core pushed name its config once: from now on
// the monitor pushes it again whenever the plugin answers not ready.
func (r *Registry) SetConfigured(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h := r.health[name]; h != nil {
		h.configured = true
	}
}

// undecidedLocked reports whether capability may have a provider that is
// not in the graph: a plugin known or guessed to provide it, or one of the
// trust root core has no manifest of yet. Callers must take that as
// unavailable, never as not installed: plugins read "nobody provides
// permission.v1" as permissions being off.
func (r *Registry) undecidedLocked(capability string) bool {
	for _, x := range r.expected {
		if slices.Contains(r.g.Order, x.name) {
			continue
		}
		if r.mayProvideLocked(x, capability) {
			return true
		}
	}
	return false
}

// mayProvideLocked reports whether x may provide capability, as its manifest
// says, or its manifest file until then. Of a trust-root plugin with neither,
// or any plugin until Settle, it may be any the trust root has.
func (r *Registry) mayProvideLocked(x *expected, capability string) bool {
	return slices.Contains(x.provides, capability) ||
		!x.known && len(x.provides) == 0 && (x.trustRoot || !r.settled) && slices.Contains(plugin.TrustRootCapabilities, capability)
}

// MayProvide reports whether plugin name provides capability, or may once
// core gets it running.
func (r *Registry) MayProvide(name, capability string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if slices.Contains(r.g.AllProviders[capability], name) {
		return true
	}
	x := r.expectedLocked(name)
	return x != nil && r.mayProvideLocked(x, capability)
}

// Add registers an entry, replacing any entry of the same name.
func (r *Registry) Add(e *Entry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries[e.Name] = e
	if r.health[e.Name] == nil {
		r.health[e.Name] = &health{}
	}
}

// Get returns the entry with the given name.
func (r *Registry) Get(name string) (*Entry, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.entries[name]
	return e, ok
}

// ByMount returns the entry with the longest mount that equals path or is a
// path-segment prefix of it.
func (r *Registry) ByMount(path string) (*Entry, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var best *Entry
	for _, e := range r.entries {
		if path != e.Mount && !strings.HasPrefix(path, e.Mount+"/") {
			continue
		}
		if best == nil || len(e.Mount) > len(best.Mount) {
			best = e
		}
	}
	return best, best != nil
}

// Provider returns the added entry providing capability.
func (r *Registry) Provider(capability string) (*Entry, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	name, ok := r.g.Providers[capability]
	if !ok {
		return nil, false
	}
	e, ok := r.entries[name]
	return e, ok
}

// HasProvider reports whether capability, one with a single provider, is installed, whether or not its
// provider is up: the graph names one, kigumi.yml requires it, or a plugin
// that is not in the graph yet may be it (see undecidedLocked).
func (r *Registry) HasProvider(capability string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.g.Providers[capability]
	return ok || r.required[capability] || r.undecidedLocked(capability)
}

// Undecided reports whether a plugin core could not start yet may provide
// capability, beside those Providers names.
func (r *Registry) Undecided(capability string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.undecidedLocked(capability)
}

// Providers returns the plugins the graph names as providers of capability,
// in configuration file order, whether or not they have been added yet.
func (r *Registry) Providers(capability string) []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]string(nil), r.g.AllProviders[capability]...)
}

// Provides reports whether the graph names plugin name as a provider of
// capability, whether or not it has been added yet.
func (r *Registry) Provides(name, capability string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Contains(r.g.AllProviders[capability], name)
}

// Pending returns the longest mount of a configured plugin that is not running
// yet, as its manifest or manifest file says, that equals path or is a path-segment prefix of it, or "".
func (r *Registry) Pending(path string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	best := ""
	for mount, name := range r.g.Mounts {
		if (path == mount || strings.HasPrefix(path, mount+"/")) && r.entries[name] == nil && len(mount) > len(best) {
			best = mount
		}
	}
	for _, x := range r.expected {
		if x.mount != "" && (path == x.mount || strings.HasPrefix(path, x.mount+"/")) && r.entries[x.name] == nil && len(x.mount) > len(best) {
			best = x.mount
		}
	}
	return best
}

// ByToken returns the entry whose token equals token, comparing in constant
// time. An empty token never matches.
func (r *Registry) ByToken(token string) (*Entry, bool) {
	if token == "" {
		return nil, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	var found *Entry
	for _, es := range []map[string]*Entry{r.entries, r.draining} {
		for _, e := range es {
			if e.Token == "" {
				continue
			}
			if subtle.ConstantTimeCompare([]byte(token), []byte(e.Token)) == 1 {
				found = e
			}
		}
	}
	return found, found != nil
}

// SetHealth records a health result. It has no effect on stopped entries.
func (r *Registry) SetHealth(name string, healthy bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.health[name]
	if h == nil || h.stopped {
		return
	}
	h.seen = true
	h.healthy = healthy
	if healthy {
		h.everHealthy = true
		h.lastError = ""
		return
	}
	h.lastError = ""
	if err != nil {
		h.lastError = err.Error()
	}
}

// LivenessMisses is how many polls in a row a plugin ready since it last
// started may not answer at all, as when it hangs, before the monitor has
// core end it so its supervisor starts it again. StartupMisses is the same
// for one not ready yet, which may be slow to start, as Kubernetes'
// startup probe. A plugin that answers, even not ready, is alive.
const (
	LivenessMisses = 3
	StartupMisses  = 30
)

// SetProbe records a health poll's answer as SetHealth does, with the
// plugin's status text and conditions, and answers whether the plugin
// has stopped answering for LivenessMisses polls, so core should end it.
func (r *Registry) SetProbe(name string, p plugin.Probe) (kill bool) {
	r.SetHealth(name, p.Ready, p.Err)
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.health[name]
	if h == nil || h.stopped {
		return false
	}
	if p.Answered {
		h.text, h.conditions, h.misses = p.Status, p.Conditions, 0
		if p.Ready {
			h.up = true
		}
		return false
	}
	h.text, h.conditions = "", nil
	if h.killed {
		return false
	}
	limit := StartupMisses
	if h.up {
		limit = LivenessMisses
	}
	if h.misses++; h.misses < limit {
		return false
	}
	h.misses, h.up, h.killed = 0, false, true
	h.livenessKills++
	return true
}

// SetStopped marks the entry stopped; later health results are ignored.
func (r *Registry) SetStopped(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h := r.health[name]; h != nil {
		h.stopped = true
	}
}

// Status returns the plugin's status, or "" if it is unknown.
func (r *Registry) Status(name string) Status {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.statusLocked(name)
}

func (r *Registry) statusLocked(name string) Status {
	st := r.ownStatusLocked(name)
	if st == StatusReady && len(r.missingLocked(name)) > 0 {
		return StatusDegraded
	}
	return st
}

// ownStatusLocked is name's status by itself, whatever it depends on.
func (r *Registry) ownStatusLocked(name string) Status {
	h := r.health[name]
	if h == nil || r.entries[name] == nil && r.expectedLocked(name) == nil {
		return ""
	}
	switch {
	case h.stopped:
		return StatusStopped
	case h.problem != nil:
		return StatusUnhealthy
	case r.entries[name] == nil || !h.seen:
		return StatusStarting
	case !h.healthy:
		return StatusUnhealthy
	}
	return StatusReady
}

// missing is a capability a plugin requires that nobody serves now.
type missing struct {
	capability string
	providers  []string // configured but down; none when not installed
}

// missingLocked is what name requires and does not have. Only its direct
// providers count, by their own status: a plugin whose catalog is up is not
// degraded because the catalog misses something, so the one that is down
// stands out, and plugins may require each other. One provider up is
// enough for a capability with many.
func (r *Registry) missingLocked(name string) []missing {
	e := r.entries[name]
	if e == nil {
		return nil
	}
	var out []missing
	for _, c := range e.Requires {
		ps := r.g.AllProviders[c]
		if p, ok := r.g.Providers[c]; ok {
			ps = []string{p}
		}
		if !slices.ContainsFunc(ps, func(p string) bool { return r.ownStatusLocked(p) == StatusReady }) {
			out = append(out, missing{c, ps})
		}
	}
	return out
}

// whenDown is what a manifest's whenDown means, for admins.
var whenDown = map[string]string{
	manifest.WhenDownRefuse: "What needs it fails until it is back",
	manifest.WhenDownStale:  "The plugin goes on with the data it last read",
	manifest.WhenDownHide:   "The plugin leaves out what comes from it",
}

// coreConditionsLocked are the conditions core adds to those a plugin
// reports: why it cannot run it (Started), and what it is waiting for
// (Dependencies).
func (r *Registry) coreConditionsLocked(name string) []plugin.Condition {
	var out []plugin.Condition
	h := r.health[name]
	if h.problem != nil {
		since := h.problem.since.UTC()
		out = append(out, plugin.Condition{Type: ConditionStarted, Status: "False", Reason: h.problem.Reason, Message: h.problem.Message, LastTransitionTime: &since})
	}
	if ms := r.missingLocked(name); len(ms) > 0 {
		// A provider that is down tells of itself, so only one that is not
		// there at all is a problem of this plugin's.
		reason, severity := "ProviderUnavailable", plugin.SeverityInfo
		var parts []string
		for _, m := range ms {
			if len(m.providers) == 0 {
				reason, severity = "ProviderNotInstalled", plugin.SeverityWarning
				parts = append(parts, "no plugin provides "+m.capability)
				continue
			}
			var down []string
			for _, p := range m.providers {
				why := string(r.ownStatusLocked(p))
				if ph := r.health[p]; ph != nil && ph.problem != nil {
					why += ", " + ph.problem.Reason
				}
				down = append(down, p+" is "+why)
			}
			part := m.capability + " is unavailable: " + strings.Join(down, ", ")
			if e := r.entries[name]; e != nil && e.Manifest != nil {
				if t := whenDown[e.Manifest.WhenDown[m.capability]]; t != "" {
					part += ". " + t
				}
			}
			parts = append(parts, part)
		}
		out = append(out, plugin.Condition{Type: ConditionDependencies, Status: "False", Reason: reason, Message: strings.Join(parts, "; "), Severity: severity})
	}
	return out
}

// The types of the conditions core adds to a plugin's own.
const (
	ConditionStarted      = "Started"
	ConditionDependencies = "Dependencies"
)

// namesLocked is every plugin in graph order, then those not in the graph,
// in kigumi.yml's.
func (r *Registry) namesLocked() []string {
	names := slices.Clone(r.g.Order)
	for _, x := range r.expected {
		if !slices.Contains(names, x.name) {
			names = append(names, x.name)
		}
	}
	return names
}

// States returns the state of every added or expected plugin, in graph order,
// those not in the graph last.
func (r *Registry) States() []PluginState {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]PluginState, 0, len(r.entries))
	for _, name := range r.namesLocked() {
		e := r.entries[name]
		if e == nil {
			if x := r.expectedLocked(name); x != nil {
				out = append(out, PluginState{Name: name, Mount: x.mount, Status: r.statusLocked(name),
					Provides: append([]string{}, x.provides...), Requires: []string{}, Optional: []string{}})
			}
			continue
		}
		st := PluginState{
			Name:      e.Name,
			Mount:     e.Mount,
			Status:    r.statusLocked(name),
			Provides:  []string{},
			Requires:  append([]string{}, e.Requires...),
			Optional:  append([]string{}, e.Optional...),
			LastError: r.health[name].lastError,
		}
		if e.Manifest != nil {
			st.Version = e.Manifest.Version
			st.Provides = append(st.Provides, e.Manifest.Provides...)
		}
		out = append(out, st)
	}
	return out
}

// Monitor polls every non-stopped plugin's health each interval until ctx is
// done. Polls run concurrently, each bounded by interval, and a tick waits for
// all of them, so work for one plugin never overlaps. See Hooks for what it
// calls.
func (r *Registry) Monitor(ctx context.Context, interval time.Duration, h Hooks) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		r.pollAll(ctx, interval, h)
		r.transitions(h.Changed)
		r.capabilityChanges(h.CapabilityChanged)
	}
}

// Hooks are what Monitor calls as it polls, each optional.
type Hooks struct {
	// Resync pushes a plugin its config again: once to one marked with
	// MarkRestarted, when it answers, and after each poll one that had its
	// config answers not ready. One that is not ready but says it has its
	// config (its Configured condition) is left to its work: a config
	// starts that work again, so a catalog or a clone that takes longer
	// than the polls are apart would never end. It runs in its own
	// goroutine, one at a time per plugin.
	Resync func(name string)
	// Replicas is called in place of Resync, after each poll, for a plugin
	// whose replicas core tells apart: new ones need their config. It must
	// not wait for them.
	Replicas func(name string)
	// Kill ends a plugin's process, which stopped answering
	// (LivenessMisses); its supervisor starts it again.
	Kill func(name string)
	// Changed hears each status a plugin moves to, after a tick.
	Changed func(name string, from, to Status)
	// CapabilityChanged tells that other plugins than before serve a
	// capability now, or none.
	CapabilityChanged func(capability string, providers []string)
}

// transitions records each plugin's status as of now and calls changed
// (if non-nil) for those that moved since the last tick.
func (r *Registry) transitions(changed func(name string, from, to Status)) {
	type move struct {
		name     string
		from, to Status
	}
	var moves []move
	r.mu.Lock()
	now := time.Now()
	for _, name := range r.namesLocked() {
		h := r.health[name]
		if h == nil {
			continue
		}
		if st := r.statusLocked(name); st != "" && st != h.status {
			moves = append(moves, move{name, h.status, st})
			h.status, h.since = st, now
		}
	}
	r.mu.Unlock()
	if changed == nil {
		return
	}
	for _, m := range moves {
		changed(m.name, m.from, m.to)
	}
}

// capabilityChanges tells of each capability whose ready providers are others
// than when it was last called, as a plugin came, left, broke or recovered.
func (r *Registry) capabilityChanges(changed func(capability string, providers []string)) {
	r.mu.Lock()
	now := map[string][]string{}
	for c, ps := range r.g.AllProviders {
		for _, p := range ps {
			if r.ownStatusLocked(p) == StatusReady {
				now[c] = append(now[c], p)
			}
		}
	}
	var moved []string
	for c := range now {
		if !slices.Equal(now[c], r.serving[c]) {
			moved = append(moved, c)
		}
	}
	for c := range r.serving {
		if now[c] == nil {
			moved = append(moved, c)
		}
	}
	r.serving = now
	r.mu.Unlock()
	if changed == nil {
		return
	}
	slices.Sort(moved)
	for _, c := range moved {
		changed(c, append([]string{}, now[c]...))
	}
}

func (r *Registry) pollAll(ctx context.Context, timeout time.Duration, h Hooks) {
	r.mu.RLock()
	var targets []*Entry
	for _, name := range r.g.Order {
		if e := r.entries[name]; e != nil && !r.health[name].stopped {
			targets = append(targets, e)
		}
	}
	r.mu.RUnlock()

	var wg sync.WaitGroup
	for _, e := range targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pctx, cancel := context.WithTimeout(ctx, timeout)
			p := e.Client.Probe(pctx)
			cancel()
			if ctx.Err() != nil {
				return
			}
			if r.SetProbe(e.Name, p) && h.Kill != nil {
				h.Kill(e.Name)
			}
			if e.Client.Replicated() {
				if h.Replicas != nil && r.wasHealthy(e.Name) {
					h.Replicas(e.Name)
				}
				return
			}
			if h.Resync == nil {
				return
			}
			// A plugin that does not answer cannot take its config; the
			// liveness check deals with it.
			if !p.Answered || !p.Ready && !r.wasHealthy(e.Name) {
				return
			}
			if r.wasRestarted(e.Name) || !p.Ready && !p.Configured() {
				if r.resync(e.Name, h.Resync) {
					r.clearRestarted(e.Name)
				}
			}
		}()
	}
	wg.Wait()
}

// resync runs resync for name in the background, one at a time per
// plugin, so a slow push never holds back the polls, its own or others'. It
// reports whether it did: not while one is under way.
func (r *Registry) resync(name string, resync func(string)) bool {
	r.mu.Lock()
	h := r.health[name]
	if h == nil || h.resyncing {
		r.mu.Unlock()
		return false
	}
	h.resyncing = true
	r.mu.Unlock()
	go func() {
		defer func() {
			r.mu.Lock()
			h.resyncing = false
			r.mu.Unlock()
		}()
		resync(name)
	}()
	return true
}

// RestartsByReason calls fn with each plugin's process restarts so far by
// reason: Exited (it ended by itself) or LivenessFailed (core ended it for
// not answering its health checks).
func (r *Registry) RestartsByReason(fn func(plugin, reason string, n int)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for name, h := range r.health {
		for reason, n := range h.restartsBy {
			fn(name, reason, n)
		}
	}
}

// Why a managed plugin's process was restarted.
const (
	RestartExited         = "Exited"         // it ended by itself
	RestartLivenessFailed = "LivenessFailed" // core ended it for not answering its health checks
	RestartRequested      = "Requested"      // someone asked core to restart it
)

// RestartReasons are every reason, in order.
var RestartReasons = []string{RestartExited, RestartLivenessFailed, RestartRequested}

// MarkRestarted records that name's process was restarted, so that the
// monitor resyncs it once it answers: a restarted binary may have changed, and
// one that comes up healthy at once would otherwise never be resynced.
func (r *Registry) MarkRestarted(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h := r.health[name]; h != nil {
		h.restarted = true
		h.restarts++
		h.lastRestart = time.Now()
		h.lastRestartReason = RestartExited
		switch {
		case h.requested:
			h.lastRestartReason = RestartRequested
		case h.killed:
			h.lastRestartReason = RestartLivenessFailed
		}
		if h.restartsBy == nil {
			h.restartsBy = map[string]int{}
		}
		h.restartsBy[h.lastRestartReason]++
		h.killed, h.requested, h.up, h.misses = false, false, false, 0
	}
}

// MarkExited records that name's process ended and its supervisor starts
// it again: it is starting from now, not from the next poll, which a
// quick restart would pass as if nothing happened. Its status text says
// why; changed (if non-nil) hears the move, as after a tick.
func (r *Registry) MarkExited(name string, changed func(name string, from, to Status)) {
	r.mu.Lock()
	h := r.health[name]
	if h == nil || h.stopped {
		r.mu.Unlock()
		return
	}
	h.seen, h.healthy, h.conditions, h.lastError = false, false, nil, ""
	switch {
	case h.requested:
		h.text = "restarting, as asked"
	case h.killed:
		h.text = "restarting: it stopped answering its health checks"
	default:
		h.text = "restarting: it exited"
	}
	r.mu.Unlock()
	r.transitions(changed)
}

// MarkRequested records that a restart of name was asked for, so that
// its next start counts as Requested rather than as a crash.
func (r *Registry) MarkRequested(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h := r.health[name]; h != nil {
		h.requested = true
	}
}

func (r *Registry) wasRestarted(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	h := r.health[name]
	return h != nil && h.restarted
}

func (r *Registry) clearRestarted(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h := r.health[name]; h != nil {
		h.restarted = false
	}
}

// wasHealthy reports whether the monitor pushes name its config when it
// answers not ready: before the first push, that is for whoever starts it.
func (r *Registry) wasHealthy(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	h := r.health[name]
	return h != nil && (h.everHealthy || h.configured) && !h.stopped
}

// PluginDetail is a plugin's state for admins: its status, since when,
// what it reports about itself and its restarts.
type PluginDetail struct {
	PluginState
	Since      time.Time          `json:"since,omitzero"`
	Message    string             `json:"message,omitempty"`
	Conditions []plugin.Condition `json:"conditions"`
	Restarts   int                `json:"restarts"`
	// LivenessRestarts counts the times it stopped answering and core
	// ended it.
	LivenessRestarts  int       `json:"livenessRestarts"`
	LastRestart       time.Time `json:"lastRestart,omitzero"`
	LastRestartReason string    `json:"lastRestartReason,omitempty"`
	// Replicas are those of a plugin that runs elsewhere, when core tells
	// them apart.
	Replicas []plugin.ReplicaView `json:"replicas,omitempty"`
}

// Details returns every plugin's detail, in States' order.
func (r *Registry) Details() []PluginDetail {
	states := r.States()
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]PluginDetail, 0, len(states))
	for _, st := range states {
		h := r.health[st.Name]
		d := PluginDetail{PluginState: st, Conditions: []plugin.Condition{}}
		if h != nil {
			if h.status == st.Status {
				d.Since = h.since
			}
			d.Message = h.text
			d.Conditions = append(append(d.Conditions, r.coreConditionsLocked(st.Name)...), h.conditions...)
			d.Restarts, d.LivenessRestarts = h.restarts, h.livenessKills
			d.LastRestart, d.LastRestartReason = h.lastRestart, h.lastRestartReason
		}
		if e := r.entries[st.Name]; e != nil && e.Client != nil {
			d.Replicas = e.Client.Views()
		}
		out = append(out, d)
	}
	return out
}
