package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sort"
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
	body, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "cannot list permissions")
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
