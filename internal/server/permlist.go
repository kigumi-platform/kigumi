package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"sort"

	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/naming"
	apispec "kigumi.sadman.xyz/kigumi/spec"
)

// declaredPermission is a permission someone declares: core, a contract
// (x-kigumi-permissions), which every provider of its capability checks, or
// a plugin's manifest.
type declaredPermission struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Resource    string   `json:"resource,omitempty"`
	Implies     []string `json:"implies,omitempty"`
	// Plugin declares it, kigumi for core; "" for a contract's.
	Plugin string `json:"plugin,omitempty"`
	// Capability's contract declares it.
	Capability string `json:"capability,omitempty"`
}

// declaredPermissions is every permission there is to grant, sorted by
// name: core's own (plugin.access, and the others as far as core does what
// they allow), those of the contracts of the capabilities some plugin
// provides, and the plugins' own.
func (s *server) declaredPermissions() []declaredPermission {
	items := []declaredPermission{{
		Name: pluginAccessName, Description: "Open the plugin: its pages and API", Resource: "plugin", Plugin: naming.ReservedPluginName,
	}}
	core := func(name, description string) {
		items = append(items, declaredPermission{Name: name, Description: description, Plugin: naming.ReservedPluginName})
	}
	if s.sessions != nil {
		core(sessionsManage, "See and end other users' sessions")
	}
	core(eventsWatch, "See every event on the event hub, with its data, and who watches")
	core(statusRead, "See every plugin's status in detail: conditions, errors, restarts and circuit breakers")
	if s.restart != nil {
		core(pluginsRestart, "Restart a plugin core runs")
		core(manifest.CoreConfigReload, "Apply a changed kigumi.yml")
	}
	if s.holds != nil {
		core(holdRead, "See the legal holds on the audit trail, and why each was placed")
		items = append(items, declaredPermission{Name: holdManage, Description: "Place and release legal holds, which keep the audit events they cover whatever the retention says",
			Implies: []string{holdRead}, Plugin: naming.ReservedPluginName})
	}
	var provided []string
	for _, st := range s.reg.States() {
		e, ok := s.reg.Get(st.Name)
		if !ok || e.Manifest == nil {
			continue
		}
		provided = append(provided, e.Manifest.Provides...)
		for _, p := range e.Manifest.Permissions {
			items = append(items, declaredPermission{Name: p.Name, Description: p.Description, Resource: p.Resource, Implies: p.Implies, Plugin: e.Name})
		}
	}
	if len(provided) > 0 { // with none, ContractPermissions lists every contract's
		for _, p := range apispec.ContractPermissions(provided...) {
			items = append(items, declaredPermission{Name: p.Name, Description: p.Description, Resource: p.Resource, Implies: p.Implies, Capability: p.Capability})
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	return items
}

// permissionSet is the declared permissions by name, with what each
// implies.
type permissionSet map[string][]string

// revision names what the set holds.
func (p permissionSet) revision() string {
	b, _ := json.Marshal(p) // in the order of its names
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

// permissionSet is every permission anyone declares: core, any contract,
// whether or not a plugin provides its capability, and the registered
// plugins. A check of any other is a mistake, such as a typo, and is
// denied.
func (s *server) permissionSet() permissionSet {
	set := permissionSet{}
	for _, p := range apispec.ContractPermissions() {
		set[p.Name] = p.Implies
	}
	for _, p := range s.declaredPermissions() {
		set[p.Name] = p.Implies
	}
	return set
}

// granted reports whether id holds the global permission name, counting
// what a scoped credential's permissions imply. s.perms() must be set.
func (s *server) granted(ctx context.Context, id identity.Identity, name string) (bool, error) {
	var reg permissionSet
	if len(id.Permissions) > 0 {
		reg = s.permissionSet()
	}
	return s.perms().Granted(ctx, id, name, reg)
}

func (set permissionSet) declared(name string) bool {
	_, ok := set[name]
	return ok
}

// grants reports whether holding held grants want: it is want, or implies
// it, directly or through others.
func (set permissionSet) grants(held, want string) bool {
	seen := map[string]bool{}
	var walk func(string) bool
	walk = func(p string) bool {
		if p == want {
			return true
		}
		if seen[p] {
			return false
		}
		seen[p] = true
		return slices.ContainsFunc(set[p], walk)
	}
	return walk(held)
}

// handlePermissions serves GET /_kigumi/permissions to plugins: every
// permission there is to grant (declaredPermissions), so a permission.v1
// provider can list them and check its policies name only those.
func (s *server) handlePermissions(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.callerFromToken(r); !ok {
		s.refusePluginToken(w, r)
		return
	}
	writeList(w, r, s.declaredPermissions(), "cannot list permissions")
}

// declaredTopic is a notification topic a plugin sends on, as its manifest
// declares it, with the plugin's name.
type declaredTopic struct {
	Plugin string `json:"plugin"`
	manifest.NotificationTopic
}

// handleTopics serves GET /_kigumi/notification-topics to plugins: every
// notification topic the plugins declare, so a notify.v1 provider takes
// notifications only on a sender's own topics and lets users choose how
// they hear of each.
func (s *server) handleTopics(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.callerFromToken(r); !ok {
		s.refusePluginToken(w, r)
		return
	}
	items := []declaredTopic{}
	for _, st := range s.reg.States() {
		e, ok := s.reg.Get(st.Name)
		if !ok || e.Manifest == nil {
			continue
		}
		for _, t := range e.Manifest.Notifications {
			items = append(items, declaredTopic{Plugin: e.Name, NotificationTopic: t})
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Plugin != items[j].Plugin {
			return items[i].Plugin < items[j].Plugin
		}
		return items[i].ID < items[j].ID
	})
	writeList(w, r, items, "cannot list notification topics")
}

// writeList answers {"items": items} with an ETag, or 304 when the caller
// has it already.
func writeList(w http.ResponseWriter, r *http.Request, items any, failed string) {
	body, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", failed)
		return
	}
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	h := w.Header()
	h.Set("ETag", etag)
	h.Set("Cache-Control", "no-cache")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h.Set("Content-Type", "application/json")
	_, _ = w.Write(append(body, '\n'))
}
