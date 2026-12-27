package server

import (
	"errors"
	"net/http"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

// Reload is what a reload of kigumi.yml did, on this replica of core and on the
// others.
type Reload struct {
	Changes
	EveryReplica
}

// Changes are what a reload of kigumi.yml changed, by plugin name and
// setting: never a value, which may be a secret.
type Changes struct {
	Added     []string `json:"added"`
	Removed   []string `json:"removed"`
	Restarted []string `json:"restarted"`
	Updated   []string `json:"updated"`
	// NeedsRestart are the settings that changed and wait for a restart of
	// core, such as server.listen.
	NeedsRestart []string `json:"needsRestart"`
	Warnings     []string `json:"warnings"`
}

// RejectedConfig is a kigumi.yml core did not take: nothing changed, on no
// replica.
type RejectedConfig struct {
	Problems []string
	EveryReplica
}

func (e *RejectedConfig) Error() string { return "kigumi.yml has problems: nothing was changed" }

// handleReload serves POST /_kigumi/config/reload: core reads kigumi.yml
// again, checks it and applies it. For users with core.config.reload, never
// a plugin: kigumi.yml says what plugins may do. It answers 200 once this
// replica took its file; how the others did is in the answer.
func (s *server) handleReload(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeError(w, http.StatusForbidden, "cross_origin", "reload the config from this site")
		return
	}
	id, err := s.authenticate(r)
	if err != nil {
		s.authFailed(w, err)
		return
	}
	if id == nil || id.Guest {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to reload the config")
		return
	}
	if !inScope(w, r.Method, id, scopeCore) {
		return
	}
	ok := false
	if s.perms() != nil {
		if ok, err = s.granted(r.Context(), *id, manifest.CoreConfigReload); err != nil {
			s.permissionFailed(w, err)
			return
		}
	}
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "only users with "+manifest.CoreConfigReload+" may reload the config")
		return
	}
	if s.reload == nil {
		writeError(w, http.StatusConflict, "not_reloadable", "this kigumi has no config file to reload")
		return
	}
	s.log.InfoContext(r.Context(), "config reload requested", "audit", true, "by", id.Subject)
	res, err := s.reload(r.Context(), id.Subject)
	var bad *RejectedConfig
	var busy *BusyError
	switch {
	case errors.As(err, &bad):
		noteEveryReplica(r, bad.EveryReplica, nil)
		writeJSON(w, http.StatusUnprocessableEntity, struct {
			Error    map[string]string `json:"error"`
			Problems []string          `json:"problems"`
			EveryReplica
		}{map[string]string{"code": "invalid_config", "message": bad.Error()}, bad.Problems, bad.EveryReplica})
	case errors.As(err, &busy):
		writeError(w, http.StatusConflict, "busy", busy.Message)
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "unavailable", err.Error())
	default:
		noteEveryReplica(r, res.EveryReplica, nil)
		writeJSON(w, http.StatusOK, res)
	}
}
