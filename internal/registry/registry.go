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
	restarted   bool // the process was restarted and has not passed a poll since
	resyncing   bool // a Resync is in flight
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
	g *graph.Graph

	mu      sync.RWMutex
	entries map[string]*Entry
	health  map[string]*health
}

// New returns an empty registry for the given dependency graph.
func New(g *graph.Graph) *Registry {
	return &Registry{
		g:       g,
		entries: map[string]*Entry{},
		health:  map[string]*health{},
	}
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

// HasProvider reports whether the graph names a provider of capability,
// whether or not it has been added yet.
func (r *Registry) HasProvider(capability string) bool {
	_, ok := r.g.Providers[capability]
	return ok
}

// Providers returns the plugins the graph names as providers of capability,
// in configuration file order, whether or not they have been added yet.
func (r *Registry) Providers(capability string) []string {
	return append([]string(nil), r.g.AllProviders[capability]...)
}

// Provides reports whether the graph names plugin name as a provider of
// capability, whether or not it has been added yet.
func (r *Registry) Provides(name, capability string) bool {
	return slices.Contains(r.g.AllProviders[capability], name)
}

// Pending returns the longest mount that the graph names for a plugin not yet
// added and that equals path or is a path-segment prefix of it, or "".
func (r *Registry) Pending(path string) string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	best := ""
	for mount, name := range r.g.Mounts {
		if (path == mount || strings.HasPrefix(path, mount+"/")) && r.entries[name] == nil && len(mount) > len(best) {
			best = mount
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
	for _, e := range r.entries {
		if e.Token == "" {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(token), []byte(e.Token)) == 1 {
			found = e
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
	e, h := r.entries[name], r.health[name]
	if e == nil || h == nil {
		return ""
	}
	switch {
	case h.stopped:
		return StatusStopped
	case !h.seen:
		return StatusStarting
	case !h.healthy:
		return StatusUnhealthy
	}
	for _, c := range e.Requires {
		if graph.ManyProviders(c) {
			// Every provider of a many-provider capability is a dependency.
			ps := r.g.AllProviders[c]
			if len(ps) == 0 {
				return StatusDegraded
			}
			for _, p := range ps {
				if r.statusLocked(p) != StatusReady {
					return StatusDegraded
				}
			}
			continue
		}
		p, ok := r.g.Providers[c]
		if !ok || r.statusLocked(p) != StatusReady {
			return StatusDegraded
		}
	}
	return StatusReady
}

// States returns the state of every added plugin in graph order.
func (r *Registry) States() []PluginState {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]PluginState, 0, len(r.entries))
	for _, name := range r.g.Order {
		e := r.entries[name]
		if e == nil {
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
// all of them, so work for one plugin never overlaps. After a failed poll of a
// plugin that was healthy at least once, and after the first passing poll of a
// plugin marked with MarkRestarted, h.Resync is called from that plugin's
// poll goroutine; see Hooks.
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
	}
}

// Hooks are what Monitor calls as it polls, each optional.
type Hooks struct {
	// Resync pushes a plugin its config again: after a poll one healthy
	// before answers not ready, and after the first passing poll of one
	// marked with MarkRestarted. It runs in its own goroutine, one at a
	// time per plugin.
	Resync func(name string)
	// Kill ends a plugin's process, which stopped answering
	// (LivenessMisses); its supervisor starts it again.
	Kill func(name string)
	// Changed hears each status a plugin moves to, after a tick.
	Changed func(name string, from, to Status)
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
	for _, name := range r.g.Order {
		h := r.health[name]
		if r.entries[name] == nil || h == nil {
			continue
		}
		if st := r.statusLocked(name); st != h.status {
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
			if h.Resync == nil {
				return
			}
			// A plugin that does not answer cannot take its config; the
			// liveness check deals with it.
			if p.Answered && !p.Ready && r.wasHealthy(e.Name) || p.Ready && r.takeRestarted(e.Name) {
				r.resync(e.Name, h.Resync)
			}
		}()
	}
	wg.Wait()
}

// resync runs resync for name in the background, one at a time per
// plugin, so a slow push never holds back the polls, its own or others'.
func (r *Registry) resync(name string, resync func(string)) {
	r.mu.Lock()
	h := r.health[name]
	if h == nil || h.resyncing {
		r.mu.Unlock()
		return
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

func (r *Registry) takeRestarted(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	h := r.health[name]
	if h == nil || !h.restarted {
		return false
	}
	h.restarted = false
	return true
}

func (r *Registry) wasHealthy(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	h := r.health[name]
	return h != nil && h.everHealthy && !h.stopped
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
}

// Details returns every added plugin's detail in graph order.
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
			d.Conditions = append(d.Conditions, h.conditions...)
			d.Restarts, d.LivenessRestarts = h.restarts, h.livenessKills
			d.LastRestart, d.LastRestartReason = h.lastRestart, h.lastRestartReason
		}
		out = append(out, d)
	}
	return out
}
