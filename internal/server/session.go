package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/session"
	kspec "kigumi.sadman.xyz/kigumi/spec"
)

// Core's own cookies. The session cookie takes the __Host- prefix over
// https, so that no other site on the domain can set it; neither cookie ever
// reaches a plugin.
const (
	sessionCookie       = "kigumi_sid"
	secureSessionCookie = "__Host-kigumi_sid"
	loginCookie         = "kigumi_login"

	loginPath         = "/_kigumi/login"
	loginCompletePath = "/_kigumi/login/complete"
	reauthPath        = "/_kigumi/reauth"
	logoutPath        = "/_kigumi/logout"
	sessionsEndPath   = "/_kigumi/sessions/end"
	// providerLogoutPath is the auth.v1 operation core calls to tell a
	// provider with auth.logout of a sign-out.
	providerLogoutPath = "/_kigumi/cap/auth.v1/logout"

	maxTicketBody = 64 << 10
	maxExternalID = 256
	maxUserAgent  = 256
)

// coreCookies are the cookies core sets for itself.
var coreCookies = []string{sessionCookie, secureSessionCookie, loginCookie}

// secureRequest reports whether the browser reached core over https.
func secureRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// sessionCookieName is the session cookie of a request made the way r is.
func sessionCookieName(r *http.Request) string {
	if secureRequest(r) {
		return secureSessionCookie
	}
	return sessionCookie
}

// sessionToken is the session token r carries: over https only the
// __Host- cookie counts, so a cookie another site set is never taken.
func sessionToken(r *http.Request) string {
	c, err := r.Cookie(sessionCookieName(r))
	if err != nil {
		return ""
	}
	return c.Value
}

// expireCookie is a Set-Cookie that removes the cookie name at path.
func expireCookie(r *http.Request, name, path string) *http.Cookie {
	return &http.Cookie{Name: name, Path: path, MaxAge: -1, HttpOnly: true, Secure: secureRequest(r) || strings.HasPrefix(name, "__Host-"), SameSite: http.SameSiteLaxMode}
}

// localPath is next when it is a path on this site, else "/".
func localPath(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") ||
		strings.ContainsFunc(next, unicode.IsControl) {
		return "/"
	}
	return next
}

// coreSessionProvider is the auth provider name when it hands its sign-ins
// to core.
func (s *server) coreSessionProvider(name string) (*registry.Entry, bool) {
	e, ok := s.reg.Get(name)
	if !ok || !s.isAuthProvider(name) || !e.Manifest.CoreSessions() {
		return nil, false
	}
	return e, true
}

// handleLogin starts a sign-in through an auth provider whose sessions core
// keeps: it gives the browser a login cookie and sends it to the provider's
// sign-in page with the login id, which the provider hands back with the
// user it signed in.
func (s *server) handleLogin(w http.ResponseWriter, r *http.Request) {
	e, ok := s.coreSessionProvider(r.URL.Query().Get("provider"))
	if !ok || s.sessions == nil {
		notFound(w)
		return
	}
	if !s.servable(w, r, e) {
		return
	}
	reauth := r.URL.Query().Get("reauth") == "1" && e.Manifest.Reauth()
	id, secret, err := s.pending.Start(e.Name, localPath(r.URL.Query().Get("next")), reauth)
	if err != nil && !errors.Is(err, session.ErrTooManyLogins) {
		s.sessionsFailed(w, r, "start a sign-in", err)
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "too_many_logins", "too many sign-ins in progress; try again shortly")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: loginCookie, Value: secret, Path: loginPath, MaxAge: int(session.LoginTTL / time.Second),
		HttpOnly: true, Secure: secureRequest(r), SameSite: http.SameSiteLaxMode,
	})
	target := mountJoin(e, e.Manifest.UI.Entry)
	sep := "?"
	if strings.Contains(target, "?") {
		sep = "&"
	}
	w.Header().Set("Cache-Control", "no-store")
	target += sep + "login=" + url.QueryEscape(id)
	if reauth {
		target += "&reauth=1"
		if hint := s.loginHint(r, e); hint != "" {
			target += "&loginHint=" + url.QueryEscape(hint)
		}
	}
	// target is the auth plugin's page, under its mount.
	// nosemgrep: go.lang.security.injection.open-redirect.open-redirect
	http.Redirect(w, r, target, http.StatusFound)
}

// loginHint is the name the provider knows the browser's session user by,
// such as alice, when the session is the provider's own: a sign-in to prove
// again who they are can fill it in. Empty otherwise.
func (s *server) loginHint(r *http.Request, e *registry.Entry) string {
	x, ok, err := s.sessions.Lookup(sessionToken(r))
	if err != nil || !ok || x.Provider != e.Name {
		return ""
	}
	theirs, err := s.settings().IdentityPrefixes.lane(e.Name).toPlugin(x.Identity.Subject)
	if err != nil {
		return ""
	}
	ref, err := entityref.Parse(theirs, "user")
	if err != nil {
		return ""
	}
	return ref.Name
}

// ticketRequest is what a provider sends once it has signed a user in.
type ticketRequest struct {
	Login      string           `json:"login"`
	Identity   providerIdentity `json:"identity"`
	ExternalID string           `json:"externalId"`
	NotAfter   *time.Time       `json:"notAfter"`
	AuthTime   *time.Time       `json:"authTime"`
}

// handleTicket serves POST /_kigumi/login/tickets, called by an auth provider
// with auth.sessions: core when it has signed a user in: it answers with the
// URL to send the browser to, where core starts the session.
func (s *server) handleTicket(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.callerFromToken(r)
	if !ok {
		s.refusePluginToken(w, r)
		return
	}
	if _, ok := s.coreSessionProvider(caller.Name); !ok || s.sessions == nil {
		writeError(w, http.StatusForbidden, "forbidden", "only auth plugins with auth.sessions: core may hand over sign-ins")
		return
	}
	var in ticketRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTicketBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "malformed body: "+err.Error())
		return
	}
	id, err := sessionIdentity(r.Context(), in.Identity, s.settings().IdentityPrefixes.lane(caller.Name), s.groupMap, caller.Name)
	switch {
	case errors.Is(err, ErrAuthUnavailable):
		s.signin(caller.Name, signinError)
		s.log.Warn("sign-in handed over but not taken", "plugin", caller.Name, "error", err)
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "cannot map the identity provider's groups now; try again shortly")
		return
	case err != nil:
		s.signin(caller.Name, signinRefused)
		writeError(w, http.StatusBadRequest, "bad_identity", err.Error())
		return
	case len(in.ExternalID) > maxExternalID:
		writeError(w, http.StatusBadRequest, "bad_request", "externalId is too long")
		return
	case in.NotAfter != nil && !in.NotAfter.After(time.Now()):
		writeError(w, http.StatusBadRequest, "bad_request", "notAfter is in the past")
		return
	case in.AuthTime != nil && in.AuthTime.After(time.Now().Add(authTimeSkew)):
		writeError(w, http.StatusBadRequest, "bad_request", "authTime is in the future")
		return
	}
	var notAfter, authTime time.Time
	if in.NotAfter != nil {
		notAfter = *in.NotAfter
	}
	if in.AuthTime != nil {
		authTime = *in.AuthTime
	}
	ticket, err := s.pending.Ticket(in.Login, caller.Name, id, in.ExternalID, notAfter, authTime)
	if err != nil && !errors.Is(err, session.ErrNoLogin) {
		s.signin(caller.Name, signinError)
		s.sessionsFailed(w, nil, "take a sign-in", err)
		return
	}
	if err != nil {
		writeError(w, http.StatusNotFound, "login_not_found", "no sign-in through this plugin with that login id is in progress; it may have expired")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"redirect": loginCompletePath + "?ticket=" + url.QueryEscape(ticket)})
}

// sessionIdentity checks the identity provider plugin hands over in lane
// l, as core checks one it answers authenticate with, and adds the groups
// m maps its group ids to.
func sessionIdentity(ctx context.Context, pid providerIdentity, l identityLane, m *GroupMap, plugin string) (session.Identity, error) {
	sub, groups, err := checkIdentity(pid, l)
	if err != nil {
		return session.Identity{}, err
	}
	if sub.Kind != "user" {
		return session.Identity{}, fmt.Errorf("sub %q is not a user: only people sign in", pid.Subject)
	}
	if groups, err = withIdPGroups(ctx, m, plugin, groups, pid.IdPGroups); err != nil {
		return session.Identity{}, err
	}
	zone := pid.Timezone
	if zone != "" && kspec.CheckTimezone(zone) != nil {
		zone = "" // a zone that is not one is dropped, never a reason to refuse the sign-in
	}
	return session.Identity{Subject: sub.String(), Groups: groups, Name: pid.Name, Email: pid.Email, IdPSubject: pid.IdPSubject, Timezone: zone}, nil
}

// handleLoginComplete serves the URL a provider sends the browser to: it
// redeems the ticket, which must come with the login cookie of the browser
// that started the sign-in, and starts the session.
func (s *server) handleLoginComplete(w http.ResponseWriter, r *http.Request) {
	if s.sessions == nil {
		notFound(w)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var secret string
	if c, err := r.Cookie(loginCookie); err == nil {
		secret = c.Value
	}
	x, err := s.pending.Redeem(r.URL.Query().Get("ticket"), secret)
	if err != nil && !errors.Is(err, session.ErrBadTicket) {
		// The browser keeps its cookie: opening the page again goes on.
		s.signin("", signinError)
		s.sessionsFailed(w, r, "finish a sign-in", err)
		return
	}
	http.SetCookie(w, expireCookie(r, loginCookie, loginPath))
	if err == nil {
		if _, ok := s.coreSessionProvider(x.Provider); !ok {
			err = errors.New("the auth plugin no longer hands sign-ins to core")
		}
	}
	if err != nil {
		provider := "" // an expired, spent or foreign ticket names none
		if x != nil {
			provider = x.Provider
		}
		s.signin(provider, signinRefused)
		s.log.Info("sign-in refused", "error", err)
		writeError(w, http.StatusBadRequest, "login_failed", "this sign-in has expired, was already used or was started in another browser; sign in again")
		return
	}
	token, sess, err := s.sessions.Create(x.Provider, x.Identity, x.ExternalID, x.NotAfter, x.AuthTime, clientIP(r), truncateUA(r.UserAgent()), sessionToken(r))
	if err != nil {
		s.signin(x.Provider, signinError)
		s.sessionsFailed(w, r, "start a session", err)
		return
	}
	// One sign-in per browser: the auth plugins' own sessions end.
	for _, c := range s.authProviderCookies(r, nil) {
		http.SetCookie(w, c)
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookieName(r), Value: token, Path: "/", Expires: sess.Expires,
		HttpOnly: true, Secure: secureRequest(r), SameSite: http.SameSiteLaxMode,
	})
	s.signin(sess.Provider, signinSuccess)
	actor := sessionActor(*sess)
	noteAuditActor(r, &actor, map[string]any{"reauth": x.Reauth})
	s.log.Info("signed in", "sub", sess.Identity.Subject, "provider", sess.Provider, "session", sess.ID, "ip", s.keptIP(sess.IP), "reauth", x.Reauth)
	s.observers.tell("signin", sess.Provider, sess.Identity)
	if x.Reauth && !s.recent(sess.AuthTime) {
		// Going on would ask for a recent sign-in again, and again.
		s.log.Warn("a sign-in to prove again who the user is was not recent: the identity provider did not ask them to sign in", "sub", sess.Identity.Subject, "provider", sess.Provider, "authTime", sess.AuthTime)
		writeError(w, http.StatusForbidden, "recent_sign_in_failed", "your sign-in provider did not ask you to sign in again, so this action cannot go ahead; sign out, then sign in again")
		return
	}
	// Next went through localPath when the sign-in began.
	// nosemgrep: go.lang.security.injection.open-redirect.open-redirect
	http.Redirect(w, r, x.Next, http.StatusSeeOther)
}

// authTimeSkew is how far in the future a provider's authTime may be, for
// clocks that differ.
const authTimeSkew = time.Minute

// recent reports whether a sign-in at authTime is recent, as
// auth.sessions.recentSignIn says.
func (s *server) recent(authTime time.Time) bool {
	return isRecent(authTime, s.recentSignIn, time.Now())
}

func isRecent(authTime time.Time, within time.Duration, now time.Time) bool {
	return !authTime.IsZero() && within > 0 && now.Sub(authTime) < within
}

// handleReauth serves GET /_kigumi/reauth, where a page sends the browser
// when an action asks for a recent sign-in (recent_sign_in_required): it
// starts a sign-in through the auth plugin of the browser's session, which
// asks the user to prove again who they are, and comes back to next.
func (s *server) handleReauth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var x *session.Session
	if s.sessions != nil {
		var err error
		if x, _, err = s.sessions.Lookup(sessionToken(r)); err != nil {
			s.sessionsFailed(w, r, "read a session", err)
			return
		}
	}
	if x == nil {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in first")
		return
	}
	e, ok := s.coreSessionProvider(x.Provider)
	if !ok || !e.Manifest.Reauth() {
		writeError(w, http.StatusConflict, "reauth_unsupported", "the auth plugin you signed in with cannot ask you to sign in again; sign out, then sign in again")
		return
	}
	q := url.Values{"provider": {e.Name}, "next": {localPath(r.URL.Query().Get("next"))}, "reauth": {"1"}}
	// A path of core's.
	// nosemgrep: go.lang.security.injection.open-redirect.open-redirect
	http.Redirect(w, r, loginPath+"?"+q.Encode(), http.StatusFound)
}

// handleLogout ends the browser's session, and the auth plugins' own, and
// sends it home. Only a form on this site may post it.
func (s *server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeError(w, http.StatusForbidden, "cross_origin", "sign out from this site")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	target := "/"
	if s.sessions != nil {
		if x, err := s.sessions.Delete(sessionToken(r)); err != nil {
			// Not signed out: saying so would leave the session in use.
			s.sessionsFailed(w, r, "end a session", err)
			return
		} else if x != nil {
			actor := sessionActor(*x)
			noteAuditActor(r, &actor, nil)
			s.log.Info("signed out", "sub", x.Identity.Subject, "provider", x.Provider, "session", x.ID)
			if to := s.tellLogout(r, x); to != "" {
				target = to
			}
		}
	}
	if a := access(r.Context()); a != nil && a.audit != nil && a.audit.actor == nil {
		a.audit.skip = true // no session ended: nobody signed out
	}
	for _, c := range s.authProviderCookies(r, nil) {
		http.SetCookie(w, c)
	}
	http.SetCookie(w, expireCookie(r, sessionCookieName(r), "/"))
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusSeeOther)
}

// tellLogout tells the provider of session x, when it asks to hear of
// sign-outs (auth.logout), that x ended, and returns where it says the
// browser goes next: "" for home. The user is signed out whatever it says.
func (s *server) tellLogout(r *http.Request, x *session.Session) string {
	e, ok := s.coreSessionProvider(x.Provider)
	if !ok || !e.Manifest.Auth.Logout {
		return ""
	}
	switch s.reg.Status(e.Name) {
	case registry.StatusReady, registry.StatusDegraded:
	default:
		s.log.Warn("sign-out not passed on: provider not available", "provider", e.Name, "session", x.ID)
		return ""
	}
	ctx, cancel := context.WithTimeout(r.Context(), authTimeout)
	defer cancel()
	var out struct {
		Redirect *string `json:"redirect"`
	}
	theirs, err := s.settings().IdentityPrefixes.lane(e.Name).toPlugin(x.Identity.Subject)
	if err != nil {
		s.log.Warn("sign-out not passed on", "provider", e.Name, "session", x.ID, "error", err)
		return ""
	}
	if err := e.Client.PostJSON(ctx, providerLogoutPath, map[string]string{"sub": theirs, "externalId": x.ExternalID}, &out); err != nil {
		s.log.Warn("sign-out not passed on", "provider", e.Name, "session", x.ID, "error", err)
		return ""
	}
	if out.Redirect == nil {
		return ""
	}
	to, ok := logoutTarget(*out.Redirect)
	if !ok {
		s.log.Warn("ignoring the provider's sign-out redirect: not an https URL or a local path", "provider", e.Name)
	}
	return to
}

// logoutTarget is raw when the browser may be sent there after signing out:
// a path on this site, or an absolute https URL (http on a loopback host,
// for development) with no credentials in it.
func logoutTarget(raw string) (string, bool) {
	if strings.HasPrefix(raw, "/") {
		if localPath(raw) != raw {
			return "", false
		}
		return raw, true
	}
	if strings.ContainsFunc(raw, unicode.IsControl) {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return "", false
	}
	switch h := u.Hostname(); {
	case u.Scheme == "https":
	case u.Scheme == "http" && (h == "localhost" || net.ParseIP(h).IsLoopback()):
	default:
		return "", false
	}
	return raw, true
}

// handleSessionsEnd serves POST /_kigumi/sessions/end, called by an auth
// provider with auth.sessions: core when sign-ins it handed over ended at
// its identity provider: it ends the caller's sessions with that externalId.
func (s *server) handleSessionsEnd(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.callerFromToken(r)
	if !ok {
		s.refusePluginToken(w, r)
		return
	}
	if _, ok := s.coreSessionProvider(caller.Name); !ok || s.sessions == nil {
		writeError(w, http.StatusForbidden, "forbidden", "only auth plugins with auth.sessions: core may end sessions")
		return
	}
	var in struct {
		ExternalID string `json:"externalId"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxTicketBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "malformed body: "+err.Error())
		return
	}
	if in.ExternalID == "" || len(in.ExternalID) > maxExternalID {
		writeError(w, http.StatusBadRequest, "bad_request", "externalId must be 1 to 256 bytes")
		return
	}
	ended, err := s.sessions.EndExternal(caller.Name, in.ExternalID)
	if err != nil {
		s.sessionsFailed(w, nil, "end sessions", err)
		return
	}
	for _, x := range ended {
		s.log.Info("signed out by the provider", "sub", x.Identity.Subject, "provider", x.Provider, "session", x.ID)
	}
	writeJSON(w, http.StatusOK, map[string]int{"ended": len(ended)})
}

// sameOrigin reports whether r comes from a page of this site, as far as the
// browser says: fetch metadata, else Origin. A request saying neither is
// not from a browser that could be tricked into it.
func sameOrigin(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
	default:
		return false
	}
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && u.Host == r.Host
}

// truncateUA cuts a User-Agent to maxUserAgent bytes, on a rune boundary.
func truncateUA(ua string) string {
	if len(ua) <= maxUserAgent {
		return ua
	}
	ua = ua[:maxUserAgent]
	for len(ua) > 0 && !utf8.ValidString(ua) {
		ua = ua[:len(ua)-1]
	}
	return ua
}

// authProviderCookies are Set-Cookies that remove the session cookies of
// every auth provider but those keep reports, at "/" and at the provider's
// mount, where providers set them.
func (s *server) authProviderCookies(r *http.Request, keep func(provider *registry.Entry, cookie string) bool) []*http.Cookie {
	var out []*http.Cookie
	for _, n := range s.reg.Providers(authCapability) {
		p, ok := s.reg.Get(n)
		if !ok {
			continue
		}
		paths := []string{"/"}
		if m := strings.TrimRight(p.Mount, "/"); m != "" {
			paths = append(paths, m)
		}
		for _, name := range authCookies(p) {
			if keep != nil && keep(p, name) {
				continue
			}
			for _, path := range paths {
				out = append(out, expireCookie(r, name, path))
			}
		}
	}
	return out
}
