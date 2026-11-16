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
	lastError   string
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
// plugin marked with MarkRestarted, resync (if non-nil) is called from that
// plugin's poll goroutine.
func (r *Registry) Monitor(ctx context.Context, interval time.Duration, resync func(name string)) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		r.pollAll(ctx, interval, resync)
	}
}

func (r *Registry) pollAll(ctx context.Context, timeout time.Duration, resync func(string)) {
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
			err := e.Client.Health(pctx)
			cancel()
			if ctx.Err() != nil {
				return
			}
			r.SetHealth(e.Name, err == nil, err)
			if resync == nil {
				return
			}
			if err != nil && r.wasHealthy(e.Name) || err == nil && r.takeRestarted(e.Name) {
				resync(e.Name)
			}
		}()
	}
	wg.Wait()
}

// MarkRestarted records that name's process was restarted, so that the
// monitor resyncs it once it answers: a restarted binary may have changed, and
// one that comes up healthy at once would otherwise never be resynced.
func (r *Registry) MarkRestarted(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h := r.health[name]; h != nil {
		h.restarted = true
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
