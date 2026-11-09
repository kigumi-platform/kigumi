package server

import (
	"net/http"
	"net/url"
	"strings"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

type meUser struct {
	Sub     string   `json:"sub"`
	Name    string   `json:"name,omitempty"`
	Email   string   `json:"email,omitempty"`
	Picture string   `json:"picture,omitempty"`
	Groups  []string `json:"groups"` // never null
	Guest   bool     `json:"guest"`
}

// meLogin is one way to log in: an auth provider with a login page.
type meLogin struct {
	Name      string `json:"name"`
	Label     string `json:"label"`
	Icon      string `json:"icon,omitempty"`
	Anonymous bool   `json:"anonymous,omitempty"`
	Href      string `json:"href"`
}

type meResponse struct {
	User   *meUser   `json:"user"`
	Logins []meLogin `json:"logins"` // never null
	Login  *string   `json:"login"`
	Logout *string   `json:"logout"`
	// Profile is the page of the user's User entity, with auth.users: catalog.
	Profile *string `json:"profile"`
	// Sessions is the ui.v1 shell's page of the user's sessions, when core
	// keeps sessions; left out otherwise.
	Sessions *string `json:"sessions,omitempty"`
}

// handleMe reports who is logged in and how to log in or out, for UI shells.
// It never redirects and never answers 401: an anonymous caller gets user
// null.
func (s *server) handleMe(w http.ResponseWriter, r *http.Request) {
	id, err := s.auth.Authenticate(r)
	if err != nil {
		s.authFailed(w, err)
		return
	}
	resp := meResponse{Logins: s.logins()}
	resp.Login = s.loginTarget(resp.Logins)
	if id != nil {
		resp.User = newMeUser(*id)
		resp.Logout = s.logoutPath(id.IdP)
		resp.Profile = s.profilePath(*id)
		resp.Sessions = s.sessionsPage(*id)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

// logins lists the registered auth providers that have a login page
// (ui.entry), in kigumi.yml order.
func (s *server) logins() []meLogin {
	out := []meLogin{}
	for _, n := range s.reg.Providers(authCapability) {
		e, ok := s.reg.Get(n)
		if !ok || e.Manifest == nil || e.Manifest.UI == nil || e.Manifest.UI.Entry == "" {
			continue
		}
		l := meLogin{Name: e.Name, Label: e.Name, Href: mountJoin(e, e.Manifest.UI.Entry)}
		if e.Manifest.CoreSessions() && s.sessions != nil {
			// Core starts the sign-in, so that the session it ends in is
			// bound to this browser.
			l.Href = loginPath + "?provider=" + url.QueryEscape(e.Name)
		}
		if a := e.Manifest.Auth; a != nil {
			l.Icon, l.Anonymous = a.Icon, a.Anonymous
			if a.Label != "" {
				l.Label = a.Label
			}
		}
		out = append(out, l)
	}
	return out
}

// loginTarget is where to send a user who is not logged in: the ui.v1
// provider's login chooser when there is a choice to make, otherwise the
// first (usually only) login page; nil when there is none.
func (s *server) loginTarget(logins []meLogin) *string {
	if len(logins) == 0 {
		return nil
	}
	if p, ok := s.reg.Provider(uiCapability); ok && len(logins) > 1 {
		c := chooserPath(p)
		return &c
	}
	return &logins[0].Href
}

// logoutPath is where to sign out of a session of the auth provider named
// idp: core's for a provider whose sessions core keeps, else the provider's
// logout path; nil when it has none.
func (s *server) logoutPath(idp string) *string {
	if idp == "" {
		return nil
	}
	e, ok := s.reg.Get(idp)
	if ok && s.isAuthProvider(idp) && e.Manifest.CoreSessions() && s.sessions != nil {
		l := logoutPath
		return &l
	}
	if !ok || !s.isAuthProvider(idp) || e.Manifest == nil || e.Manifest.UI == nil || e.Manifest.UI.Logout == "" {
		return nil
	}
	l := mountJoin(e, e.Manifest.UI.Logout)
	return &l
}

// profilePath is the catalog page of id's User entity, or nil when users do
// not come from the catalog, id is a guest or the catalog has no mount.
func (s *server) profilePath(id identity.Identity) *string {
	if id.Guest {
		return nil
	}
	return s.userPage(id.Subject)
}

// userPage is the catalog page of the User entity sub, or nil when users do
// not come from the catalog, sub is no user ref or the catalog has no mount.
func (s *server) userPage(sub string) *string {
	a, ok := s.auth.(PluginAuth)
	if !ok || a.Catalog == nil {
		return nil
	}
	ref, err := entityref.Parse(sub, "user")
	if err != nil {
		return nil
	}
	return s.catalogPage(ref)
}

// catalogPage is the catalog page of the entity ref, or nil when the catalog
// has no mount.
func (s *server) catalogPage(ref entityref.Ref) *string {
	p, found := s.reg.Provider(catalogCapability)
	if !found || p.Mount == "" {
		return nil
	}
	l := mountJoin(p, ref.Kind+"/"+ref.Namespace+"/"+ref.Name)
	return &l
}

// sessionsPage is the ui.v1 shell's page listing id's sessions
// (<shell mount>/sessions), or nil when core keeps no sessions, there is no
// shell or id is a guest.
func (s *server) sessionsPage(id identity.Identity) *string {
	p, ok := s.reg.Provider(uiCapability)
	if s.sessions == nil || !ok || id.Guest {
		return nil
	}
	l := strings.TrimRight(p.Mount, "/") + "/sessions"
	return &l
}

// mountJoin joins e's mount and a path below it.
func mountJoin(e *registry.Entry, path string) string {
	return strings.TrimRight(e.Mount, "/") + "/" + strings.TrimLeft(path, "/")
}

func newMeUser(id identity.Identity) *meUser {
	groups := id.Groups
	if groups == nil {
		groups = []string{}
	}
	return &meUser{Sub: id.Subject, Name: id.Name, Email: id.Email, Picture: id.Picture, Groups: groups, Guest: id.Guest}
}
