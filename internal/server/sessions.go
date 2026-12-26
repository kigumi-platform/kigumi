package server

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/session"
)

const (
	sessionsPath = "/_kigumi/sessions"
	// sessionsManage lets a user see and end other users' sessions.
	sessionsManage = manifest.CoreSessionsManage
)

// sessionView is a session as the sessions API shows it: never its token.
type sessionView struct {
	ID            string    `json:"id"`
	Provider      string    `json:"provider"`
	ProviderLabel string    `json:"providerLabel"`
	Created       time.Time `json:"created"`
	LastSeen      time.Time `json:"lastSeen"`
	Expires       time.Time `json:"expires"`
	IP            string    `json:"ip,omitempty"`
	UserAgent     string    `json:"userAgent,omitempty"`
	Current       bool      `json:"current"`
}

func (s *server) viewOf(x session.Session, current string) sessionView {
	label := x.Provider
	if e, ok := s.reg.Get(x.Provider); ok && e.Manifest != nil && e.Manifest.Auth != nil && e.Manifest.Auth.Label != "" {
		label = e.Manifest.Auth.Label
	}
	return sessionView{
		ID: x.ID, Provider: x.Provider, ProviderLabel: label, Created: x.Created, LastSeen: x.LastSeen, Expires: x.Expires,
		IP: x.IP, UserAgent: x.UserAgent, Current: x.ID == current,
	}
}

// sessionsCaller authenticates a call to the sessions API: a signed-in user,
// never a guest. It returns false after writing a response when the call must
// not proceed.
func (s *server) sessionsCaller(w http.ResponseWriter, r *http.Request) (*identity.Identity, bool) {
	if s.sessions == nil {
		notFound(w)
		return nil, false
	}
	id, err := s.authenticate(r)
	if err != nil {
		s.authFailed(w, err)
		return nil, false
	}
	if id == nil || id.Guest {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to see your sessions")
		return nil, false
	}
	if !inScope(w, r.Method, id, scopeCore) {
		return nil, false
	}
	return id, true
}

// sessionsFailed answers a request that could not read or change sign-ins:
// 503 while the database is away, which a page opened in a browser says in
// words. r may be nil, for the error body.
func (s *server) sessionsFailed(w http.ResponseWriter, r *http.Request, what string, err error) {
	if !errors.Is(err, session.ErrUnavailable) {
		s.log.Error("cannot "+what, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal error")
		return
	}
	s.log.Warn("cannot "+what, "error", err)
	if r != nil && strings.Contains(r.Header.Get("Accept"), "text/html") {
		s.signinDown(w, r)
		return
	}
	writeError(w, http.StatusServiceUnavailable, "sessions_unavailable", "sign-ins cannot be read or changed right now; try again shortly")
}

// signinDown says in a page that nobody can sign in or out now.
func (s *server) signinDown(w http.ResponseWriter, r *http.Request) {
	s.notice(w, r, http.StatusServiceUnavailable, "Sign-in", "Sign-in is not available right now. Try again in a moment. If it keeps happening, contact your admins.", r.Method == http.MethodGet)
}

// canManage reports whether id holds core.sessions.manage. Without a
// permission provider nobody does. err is set when it could not be decided.
func (s *server) canManage(r *http.Request, id *identity.Identity) (bool, error) {
	if s.perms() == nil {
		return false, nil
	}
	return s.granted(r.Context(), *id, sessionsManage)
}

// sessionsUser is the user a sessions call is about: ?user=, as a full ref,
// or the caller. It returns false after writing a response when that is not
// a user ref, or another user and the caller may not manage sessions.
func (s *server) sessionsUser(w http.ResponseWriter, r *http.Request, id *identity.Identity) (string, bool) {
	q := r.URL.Query().Get("user")
	if q == "" {
		return id.Subject, true
	}
	ref, err := entityref.Parse(q, "user")
	if err != nil || ref.Kind != "user" {
		writeError(w, http.StatusBadRequest, "bad_request", "user must be a user ref, such as user:default/alice")
		return "", false
	}
	if ref.String() == id.Subject {
		return id.Subject, true
	}
	ok, err := s.canManage(r, id)
	if err != nil {
		s.permissionFailed(w, err)
		return "", false
	}
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "only users with "+sessionsManage+" may see other users' sessions")
		return "", false
	}
	return ref.String(), true
}

// currentSessionID is the id of the session r signs in with, if any.
func (s *server) currentSessionID(r *http.Request) string {
	if x, ok, err := s.sessions.Lookup(sessionToken(r)); err == nil && ok {
		return x.ID
	}
	return ""
}

// handleSessionsList serves GET /_kigumi/sessions: the caller's sessions, or
// with ?user= another user's, for those with core.sessions.manage. manage
// tells a UI whether to offer that.
func (s *server) handleSessionsList(w http.ResponseWriter, r *http.Request) {
	id, ok := s.sessionsCaller(w, r)
	if !ok {
		return
	}
	user, ok := s.sessionsUser(w, r, id)
	if !ok {
		return
	}
	manage, err := s.canManage(r, id)
	if err != nil {
		s.log.Warn("permission check unavailable", "error", err)
		manage = false // only the offer depends on it
	}
	current := s.currentSessionID(r)
	list, err := s.sessions.List(user)
	if err != nil {
		s.sessionsFailed(w, nil, "list sessions", err)
		return
	}
	items := []sessionView{}
	name := ""
	for i, x := range list {
		if i == 0 {
			name = x.Identity.Name // from the most recently used session
		}
		items = append(items, s.viewOf(x, current))
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"user": user, "name": name, "profile": s.userPage(user), "manage": manage, "items": items})
}

// handleSessionEnd serves DELETE /_kigumi/sessions/{id}: ends one of the
// caller's sessions, or anyone's with core.sessions.manage. Ending the
// session the request signs in with signs the browser out.
func (s *server) handleSessionEnd(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeError(w, http.StatusForbidden, "cross_origin", "end sessions from this site")
		return
	}
	id, ok := s.sessionsCaller(w, r)
	if !ok {
		return
	}
	x, found, err := s.sessions.Get(r.PathValue("id"))
	if err != nil {
		s.sessionsFailed(w, nil, "read a session", err)
		return
	}
	if found && x.Identity.Subject != id.Subject {
		manage, err := s.canManage(r, id)
		if err != nil {
			s.permissionFailed(w, err)
			return
		}
		found = manage
	}
	if !found {
		// Another user's session looks like none, to those who may not see it.
		writeError(w, http.StatusNotFound, "not_found", "no such session")
		return
	}
	current := x.ID == s.currentSessionID(r)
	ended, err := s.sessions.DeleteID(x.ID)
	if err != nil {
		s.sessionsFailed(w, nil, "end a session", err)
		return
	}
	if ended != nil {
		s.log.Info("session ended", "sub", ended.Identity.Subject, "provider", ended.Provider, "session", ended.ID, "by", id.Subject)
		s.tellLogout(r, ended)
	}
	if current {
		http.SetCookie(w, expireCookie(r, sessionCookieName(r), "/"))
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// handleSessionsEndAll serves DELETE /_kigumi/sessions?user=: ends all of a
// user's sessions (the caller's own, or anyone's with core.sessions.manage),
// such as when someone leaves.
func (s *server) handleSessionsEndAll(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeError(w, http.StatusForbidden, "cross_origin", "end sessions from this site")
		return
	}
	id, ok := s.sessionsCaller(w, r)
	if !ok {
		return
	}
	if r.URL.Query().Get("user") == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "user is required")
		return
	}
	user, ok := s.sessionsUser(w, r, id)
	if !ok {
		return
	}
	current := s.currentSessionID(r)
	ended, err := s.sessions.DeleteUser(user)
	if err != nil {
		s.sessionsFailed(w, nil, "end sessions", err)
		return
	}
	// The providers hear of each at once, so many sessions take no longer
	// than one.
	var wg sync.WaitGroup
	for _, x := range ended {
		s.log.Info("session ended", "sub", x.Identity.Subject, "provider", x.Provider, "session", x.ID, "by", id.Subject)
		wg.Add(1)
		go func() { defer wg.Done(); s.tellLogout(r, x) }()
		if x.ID == current {
			http.SetCookie(w, expireCookie(r, sessionCookieName(r), "/"))
		}
	}
	wg.Wait()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]int{"ended": len(ended)})
}
