package server

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

type meUser struct {
	Sub     string   `json:"sub"`
	Name    string   `json:"name,omitempty"`
	Email   string   `json:"email,omitempty"`
	Picture string   `json:"picture,omitempty"`
	Groups  []string `json:"groups"` // never null
	Guest   bool     `json:"guest"`
	// ServiceAccount is set for a service account, which is no person.
	ServiceAccount bool `json:"serviceAccount,omitempty"`
	// Scopes and Permissions narrow what the caller may do, as for a
	// scoped API token; absent for no limit.
	Scopes      []string `json:"scopes,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
	// AuthTime is when the user last proved who they are, for a session
	// core keeps; RecentSignIn says it is recent enough for actions that
	// ask for a recent sign-in.
	AuthTime     *time.Time `json:"authTime,omitempty"`
	RecentSignIn bool       `json:"recentSignIn"`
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
	// Menu are the links plugins add to the user menu that the user may
	// see.
	Menu []meMenuItem `json:"menu"` // never null
}

type meMenuItem struct {
	Plugin  string `json:"plugin"`
	Label   string `json:"label"`
	Href    string `json:"href"`
	Section string `json:"section"`
	Icon    string `json:"icon,omitempty"`
	order   int
}

// handleMe reports who is logged in and how to log in or out, for UI shells.
// It never redirects and never answers 401: an anonymous caller gets user
// null.
func (s *server) handleMe(w http.ResponseWriter, r *http.Request) {
	id, err := s.authenticate(r)
	if err != nil {
		s.authFailed(w, err)
		return
	}
	resp := meResponse{Logins: s.logins(), Menu: []meMenuItem{}}
	resp.Login = s.loginTarget(resp.Logins)
	if id != nil {
		resp.User = newMeUser(*id)
		resp.Logout = s.logoutPath(id.IdP)
		resp.Profile = s.profilePath(*id)
		resp.Sessions = s.sessionsPage(*id)
		resp.Menu = s.menuItems(r.Context(), *id)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, resp)
}

// menuItems lists the user menu links (manifest ui.menu) id may see: those
// of ready plugins id may access, holding each link's permission. Guests see
// help links only. Permissions it cannot check leave links out: the menu is
// a convenience, and each page checks again.
func (s *server) menuItems(ctx context.Context, id identity.Identity) []meMenuItem {
	type candidate struct {
		item       meMenuItem
		permission string
	}
	var found []candidate
	for _, st := range s.reg.States() {
		switch st.Status {
		case registry.StatusReady, registry.StatusDegraded:
		default:
			continue
		}
		e, ok := s.reg.Get(st.Name)
		if !ok || e.Manifest == nil || e.Manifest.UI == nil {
			continue
		}
		for _, m := range e.Manifest.UI.Menu {
			section := m.Section
			if section == "" {
				section = manifest.MenuAccount
			}
			if id.Guest && section != manifest.MenuHelp {
				continue
			}
			found = append(found, candidate{meMenuItem{
				Plugin: e.Name, Label: m.Label, Href: mountJoin(e, m.Path), Section: section, Icon: m.Icon, order: m.Order,
			}, m.Permission})
		}
	}
	if len(found) == 0 {
		return []meMenuItem{}
	}

	var access map[string]bool
	if s.perms != nil {
		var plugins []string
		for _, c := range found {
			if !s.isAuthProvider(c.item.Plugin) && !slices.Contains(plugins, c.item.Plugin) {
				plugins = append(plugins, c.item.Plugin)
			}
		}
		if len(plugins) > 0 {
			var err error
			if access, err = s.perms.Allowed(ctx, id, plugins); err != nil {
				slog.WarnContext(ctx, "user menu: plugin access could not be checked", "err", err)
				access = map[string]bool{}
			}
		}
	}
	granted := map[string]bool{}
	out := []meMenuItem{}
	for _, c := range found {
		if s.perms != nil && !s.isAuthProvider(c.item.Plugin) && !access[c.item.Plugin] {
			continue
		}
		if c.permission != "" {
			if s.perms == nil {
				continue // nobody holds a permission without a provider
			}
			allow, done := granted[c.permission]
			if !done {
				var err error
				if allow, err = s.perms.Granted(ctx, id, c.permission); err != nil {
					slog.WarnContext(ctx, "user menu: permission could not be checked", "permission", c.permission, "err", err)
					allow = false
				}
				granted[c.permission] = allow
			}
			if !allow {
				continue
			}
		}
		out = append(out, c.item)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Section != b.Section {
			return slices.Index(manifest.MenuSections, a.Section) < slices.Index(manifest.MenuSections, b.Section)
		}
		if a.order != b.order {
			return a.order < b.order
		}
		return a.Label < b.Label
	})
	return out
}

// logins lists the registered auth providers that have a login page
// (ui.entry), in kigumi.yml order.
func (s *server) logins() []meLogin {
	out := []meLogin{}
	for _, n := range s.reg.Providers(authCapability) {
		e, ok := s.reg.Get(n)
		if !ok || e.Manifest == nil || !e.Manifest.SignIn() {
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
	switch {
	case id.Guest:
		return nil
	case id.ServiceAccount():
		ref, err := entityref.Parse(id.Subject, identity.ServiceAccountKind)
		if err != nil {
			return nil
		}
		return s.catalogPage(ref) // its entity is always in the catalog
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
	if s.sessions == nil || !ok || id.Guest || id.ServiceAccount() {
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
	u := &meUser{Sub: id.Subject, Name: id.Name, Email: id.Email, Picture: id.Picture, Groups: groups, Guest: id.Guest, Scopes: id.Scopes, Permissions: id.Permissions,
		RecentSignIn: id.RecentSignIn, ServiceAccount: id.ServiceAccount()}
	if !id.AuthTime.IsZero() {
		t := id.AuthTime.UTC()
		u.AuthTime = &t
	}
	return u
}
