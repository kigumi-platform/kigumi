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
// audit line with who asked. With several replicas of core it answers once
// each had its turn.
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
	if s.perms() != nil {
		if ok, err = s.granted(r.Context(), *id, pluginsRestart); err != nil {
			s.permissionFailed(w, err)
			return
		}
	}
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "only users with "+pluginsRestart+" may restart plugins")
		return
	}
	name := r.PathValue("name")
	if s.reg.Status(name) == "" {
		writeError(w, http.StatusNotFound, "not_found", "no plugin "+name)
		return
	}
	if s.restart == nil {
		writeError(w, http.StatusConflict, "not_managed", "core restarts no plugins here")
		return
	}
	every, err := s.restart(r.Context(), name, id.Subject)
	var busy *BusyError
	switch {
	case errors.As(err, &busy):
		writeError(w, http.StatusConflict, "busy", busy.Message)
		return
	case errors.Is(err, ErrNotManaged):
		writeError(w, http.StatusConflict, "not_managed", "plugin "+name+" runs outside core (plugins[].url): restart it where it is deployed")
		return
	case err != nil:
		writeError(w, http.StatusConflict, "not_running", "plugin "+name+" has no process to restart: "+err.Error())
		return
	}
	s.log.InfoContext(r.Context(), "plugin restart requested", "audit", true, "plugin", name, "by", id.Subject)
	noteEveryReplica(r, every)
	writeJSON(w, http.StatusAccepted, struct {
		Plugin     string `json:"plugin"`
		Restarting bool   `json:"restarting"`
		EveryReplica
	}{name, true, every})
}
