package server

import (
	"net/http"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

const (
	statusPath = "/_kigumi/status"
	// statusRead lets a user see every plugin's status in detail.
	statusRead = manifest.CoreStatusRead
)

// pluginStatus is a plugin's detail with its circuit breaker.
type pluginStatus struct {
	registry.PluginDetail
	Breaker BreakerView `json:"breaker"`
}

// handleStatus serves GET /_kigumi/status: every plugin's status, since
// when, the conditions it reports, its restarts and its circuit breaker,
// for plugins and users with core.status.read. GET /_kigumi/plugins stays
// the short, public answer.
func (s *server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.callerFromToken(r); !ok {
		id, err := s.authenticate(r)
		if err != nil {
			s.authFailed(w, err)
			return
		}
		if id == nil || id.Guest {
			writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to see the status")
			return
		}
		if !inScope(w, r.Method, id, scopeCore) {
			return
		}
		if s.perms == nil {
			writeError(w, http.StatusForbidden, "forbidden", "only users with "+statusRead+" may see the status")
			return
		}
		ok, err := s.perms.Granted(r.Context(), *id, statusRead)
		if err != nil {
			s.permissionFailed(w, err)
			return
		}
		if !ok {
			writeError(w, http.StatusForbidden, "forbidden", "only users with "+statusRead+" may see the status")
			return
		}
	}
	details := s.reg.Details()
	items := make([]pluginStatus, 0, len(details))
	for _, d := range details {
		items = append(items, pluginStatus{PluginDetail: d, Breaker: s.breakers.view(d.Name)})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
