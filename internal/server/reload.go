package server

import (
	"errors"
	"net/http"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

// Reload is what a reload of kigumi.yml did, by plugin name and setting:
// never a value, which may be a secret.
type Reload struct {
	Added     []string `json:"added"`
	Removed   []string `json:"removed"`
	Restarted []string `json:"restarted"`
	Updated   []string `json:"updated"`
	// NeedsRestart are the settings that changed and wait for a restart of
	// core, such as server.listen.
	NeedsRestart []string `json:"needsRestart"`
	Warnings     []string `json:"warnings"`
}

// RejectedConfig is a kigumi.yml core did not take: nothing changed.
type RejectedConfig struct{ Problems []string }

func (e *RejectedConfig) Error() string { return "kigumi.yml has problems: nothing was changed" }

// handleReload serves POST /_kigumi/config/reload: core reads kigumi.yml
// again, checks it and applies it. For users with core.config.reload, never
// a plugin: kigumi.yml says what plugins may do.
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
	res, err := s.reload(r.Context())
	var bad *RejectedConfig
	switch {
	case errors.As(err, &bad):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{
			"error":    map[string]string{"code": "invalid_config", "message": bad.Error()},
			"problems": bad.Problems,
		})
	case err != nil:
		writeError(w, http.StatusServiceUnavailable, "unavailable", err.Error())
	default:
		writeJSON(w, http.StatusOK, res)
	}
}
