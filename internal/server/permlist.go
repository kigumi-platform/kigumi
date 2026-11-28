package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sort"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

// declaredPermission is a permission a plugin checks, as its manifest
// declares it, with the plugin's name.
type declaredPermission struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Resource    string `json:"resource,omitempty"`
	Plugin      string `json:"plugin"`
}

// handlePermissions serves GET /_kigumi/permissions to plugins: every
// permission the plugins declare, and core's own (plugin.access, and
// core.sessions.manage when core keeps sessions), so a
// permission.v1 provider can list what there is to grant. It is a list
// only: decisions never depend on it.
func (s *server) handlePermissions(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.callerFromToken(r); !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "plugin token required")
		return
	}
	items := []declaredPermission{{
		Name: pluginAccessName, Description: "Open the plugin: its pages and API", Resource: "plugin", Plugin: "kigumi",
	}}
	if s.sessions != nil {
		items = append(items, declaredPermission{Name: sessionsManage, Description: "See and end other users' sessions", Plugin: "kigumi"})
	}
	items = append(items, declaredPermission{Name: eventsWatch, Description: "See every event on the event hub, with its data, and who watches", Plugin: "kigumi"})
	items = append(items, declaredPermission{Name: statusRead, Description: "See every plugin's status in detail: conditions, errors, restarts and circuit breakers", Plugin: "kigumi"})
	if s.restart != nil {
		items = append(items, declaredPermission{Name: pluginsRestart, Description: "Restart a plugin core runs", Plugin: "kigumi"})
	}
	for _, st := range s.reg.States() {
		e, ok := s.reg.Get(st.Name)
		if !ok || e.Manifest == nil {
			continue
		}
		for _, p := range e.Manifest.Permissions {
			items = append(items, declaredPermission{Name: p.Name, Description: p.Description, Resource: p.Resource, Plugin: e.Name})
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Name != items[j].Name {
			return items[i].Name < items[j].Name
		}
		return items[i].Plugin < items[j].Plugin
	})
	writeList(w, r, items, "cannot list permissions")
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
		writeError(w, http.StatusUnauthorized, "unauthenticated", "plugin token required")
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
