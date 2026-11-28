package server

import (
	"errors"
	"net/http"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

// pluginsRestart lets a user restart a plugin core runs.
const pluginsRestart = manifest.CorePluginsRestart

// ErrNotManaged is Options.Restart's error for a plugin core does not run
// (plugins[].url): it is restarted where it is deployed.
var ErrNotManaged = errors.New("not managed by core")

// handleRestart serves POST /_kigumi/plugins/{name}/restart: core ends a
// managed plugin's process gracefully and starts it again at once, from
// its executable as it is now, and pushes its config again once it
// answers. For users with core.plugins.restart, never a plugin: a plugin
// restarting another is a fault spreading. Each restart is logged as an
// audit line with who asked.
func (s *server) handleRestart(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeError(w, http.StatusForbidden, "cross_origin", "restart plugins from this site")
		return
	}
	id, err := s.authenticate(r)
	if err != nil {
		s.authFailed(w, err)
		return
	}
	if id == nil || id.Guest {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to restart plugins")
		return
	}
	if !inScope(w, r.Method, id, scopeCore) {
		return
	}
	ok := false
	if s.perms != nil {
		if ok, err = s.perms.Granted(r.Context(), *id, pluginsRestart); err != nil {
			s.permissionFailed(w, err)
			return
		}
	}
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "only users with "+pluginsRestart+" may restart plugins")
		return
	}
	name := r.PathValue("name")
	if _, found := s.reg.Get(name); !found {
		writeError(w, http.StatusNotFound, "not_found", "no plugin "+name)
		return
	}
	if s.restart == nil {
		writeError(w, http.StatusConflict, "not_managed", "core restarts no plugins here")
		return
	}
	switch err := s.restart(name); {
	case errors.Is(err, ErrNotManaged):
		writeError(w, http.StatusConflict, "not_managed", "plugin "+name+" runs outside core (plugins[].url): restart it where it is deployed")
		return
	case err != nil:
		writeError(w, http.StatusConflict, "not_running", "plugin "+name+" has no process to restart: "+err.Error())
		return
	}
	s.log.InfoContext(r.Context(), "plugin restart requested", "audit", true, "plugin", name, "by", id.Subject)
	writeJSON(w, http.StatusAccepted, map[string]any{"plugin": name, "restarting": true})
}
