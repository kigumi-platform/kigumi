package server

import (
	"net/http"
	"strings"

	"github.com/kigumi/kigumi/internal/identity"
)

type meUser struct {
	Sub    string   `json:"sub"`
	Name   string   `json:"name,omitempty"`
	Email  string   `json:"email,omitempty"`
	Groups []string `json:"groups"` // never null
	Guest  bool     `json:"guest"`
}

type meResponse struct {
	User   *meUser `json:"user"`
	Login  *string `json:"login"`
	Logout *string `json:"logout"`
}

// handleMe reports who is logged in, for UI shells. It never redirects and
// never answers 401: an anonymous caller gets user null.
func (s *server) handleMe(w http.ResponseWriter, r *http.Request) {
	id, err := s.auth.Authenticate(r)
	if err != nil {
		s.authFailed(w, err)
		return
	}
	var resp meResponse
	switch {
	case id != nil:
		resp.User = newMeUser(*id, false)
	case s.guest:
		g := identity.Guest()
		resp.User = newMeUser(g, true)
	}
	if p, ok := s.reg.Provider(authCapability); ok && p.Manifest != nil && p.Manifest.UI != nil {
		login := loginPath(p)
		resp.Login = &login
		if l := p.Manifest.UI.Logout; l != "" {
			logout := strings.TrimRight(p.Mount, "/") + "/" + strings.TrimLeft(l, "/")
			resp.Logout = &logout
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

func newMeUser(id identity.Identity, guest bool) *meUser {
	groups := id.Groups
	if groups == nil {
		groups = []string{}
	}
	return &meUser{Sub: id.Subject, Name: id.Name, Email: id.Email, Groups: groups, Guest: guest}
}
