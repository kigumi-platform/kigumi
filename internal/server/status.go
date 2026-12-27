package server

import (
	"net/http"

	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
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
	// Managed is whether core runs its process, so it can restart it.
	Managed bool `json:"managed"`
	// ActsAs is who its calls made for no user are made as; empty for the
	// trust root.
	ActsAs    string `json:"actsAs,omitempty"`
	TrustRoot bool   `json:"trustRoot,omitempty"`
	// Withheld is, by capability, the contract permissions the plugin does
	// not take for people when it calls the capability for them (manifest
	// and kigumi.yml delegation); nil when it takes them all.
	Withheld map[string][]string `json:"withheld,omitempty"`
}

// handleStatus serves GET /_kigumi/status: every plugin's status, since
// when, the conditions it reports, its restarts and its circuit breaker,
// over all replicas of core, for plugins and users with core.status.read. GET /_kigumi/plugins stays
// the short, public answer.
func (s *server) handleStatus(w http.ResponseWriter, r *http.Request) {
	restart := false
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
		if s.perms() == nil {
			writeError(w, http.StatusForbidden, "forbidden", "only users with "+statusRead+" may see the status")
			return
		}
		ok, err := s.granted(r.Context(), *id, statusRead)
		if err != nil {
			s.permissionFailed(w, err)
			return
		}
		if !ok {
			writeError(w, http.StatusForbidden, "forbidden", "only users with "+statusRead+" may see the status")
			return
		}
		if s.restart != nil {
			// Only the offer depends on it: the restart checks again.
			restart, _ = s.granted(r.Context(), *id, pluginsRestart)
		}
	}
	items, conds, replicas := s.everyStatus()
	w.Header().Set("Cache-Control", "no-store")
	core := map[string]any{"conditions": conds}
	if replicas != nil {
		core["replicas"] = replicas
	}
	// The version is for admins even with server.hideVersion, which keeps
	// it from users.
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "restart": restart, "version": s.version, "core": core})
}

// pluginStatuses are the plugins as this replica sees them.
func (s *server) pluginStatuses() []pluginStatus {
	details := s.reg.Details()
	items := make([]pluginStatus, 0, len(details))
	for _, d := range details {
		ps := pluginStatus{PluginDetail: d, Breaker: s.breakers.view(d.Name), Managed: s.managed != nil && s.managed(d.Name), TrustRoot: s.trustRoot(d.Name)}
		if !ps.TrustRoot {
			ps.ActsAs = identity.Plugin(d.Name).Subject
			if a, ok := s.auth.(PluginAuth); ok && a.settings().BoundAccounts[d.Name] != "" {
				ps.ActsAs = a.settings().BoundAccounts[d.Name]
			}
		}
		ps.Withheld = s.pluginWithheld(d.Name)
		items = append(items, ps)
	}
	return items
}

// coreConditions are core's own conditions, as a plugin reports its own:
// that kigumi.yml's plugins give it what it needs, and its audit log's, when
// it keeps one.
func (s *server) coreConditions() []plugin.Condition {
	out := []plugin.Condition{}
	if s.conditions != nil {
		out = append(out, s.conditions()...)
	}
	if s.audit == nil || s.audit.Log == nil {
		return out
	}
	for _, c := range s.audit.Log.Conditions() {
		t := c.LastTransitionTime.UTC()
		out = append(out, plugin.Condition{Type: c.Type, Status: c.Status, Reason: c.Reason, Message: c.Message,
			Severity: c.Severity, LastTransitionTime: &t})
	}
	return out
}
