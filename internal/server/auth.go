package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/textproto"
	"regexp"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/session"
)

const (
	authCapability = "auth.v1"
	authPath       = "/_kigumi/cap/auth.v1/authenticate"
	sessionPath    = "/_kigumi/cap/auth.v1/session"
	userPath       = "/_kigumi/cap/auth.v1/user"
	authTimeout    = 2 * time.Second
)

// ErrAuthUnavailable wraps every failure to authenticate a request, so callers
// fail closed.
var ErrAuthUnavailable = errors.New("authentication unavailable")

// credentialRE is a credential name core keeps from a provider's answer;
// another is ignored.
var credentialRE = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// Authenticator identifies the caller of a proxied request. A nil identity
// with a nil error means nobody is logged in. The identity's IdP names the
// auth provider that recognised the caller, when there is one.
type Authenticator interface {
	Authenticate(r *http.Request) (*identity.Identity, error)
}

// AnonymousAuth treats every request as anonymous.
type AnonymousAuth struct{}

// Authenticate implements Authenticator.
func (AnonymousAuth) Authenticate(*http.Request) (*identity.Identity, error) { return nil, nil }

// PluginAuth asks the plugins providing auth.v1 who the caller is, routing
// each request to the providers that can recognise it:
//
//  1. providers whose declared session cookies the request carries;
//  2. when none of them answered and the request has an Authorization
//     header, every other provider;
//  3. when still none answered, the providers marked anonymous;
//
// each group in kigumi.yml order, stopping at the first answer that is not
// null. Any failure of a provider that is asked fails the request closed, and
// so does a provider the graph names that is not registered yet (core is
// still starting). Without providers every request is anonymous.
type PluginAuth struct {
	Registry *registry.Registry
	// Catalog, when set, replaces the groups and profile the provider returned
	// with those of the user's catalog User entity.
	Catalog *CatalogResolver
	// Accounts, when set, looks up the ServiceAccount entities of the
	// service accounts a provider hands over; without it, none is let in.
	Accounts *CatalogResolver
	// Sessions, when set, holds the sign-ins of providers with
	// auth.sessions: core. A request with a session in force is that
	// session's user, whoever else it carries, and no provider is asked.
	Sessions session.Store
	// OwnerMaxIdle and OwnerRefresh bound delegated credentials (see
	// config.Credentials); they need Sessions, where core keeps what it
	// knows of each user. A zero OwnerMaxIdle is never.
	OwnerMaxIdle time.Duration
	OwnerRefresh time.Duration
	// Settings is what kigumi.yml says of the plugins now, such as the
	// identity prefixes (see identityLane); nil is nothing.
	Settings func() *PluginSettings
	// GroupMap, when set, maps the group ids providers hand over
	// (idpGroups) to groups; nil drops them.
	GroupMap *GroupMap
	// Observers, when set, hear of each session check that confirms a
	// sign-in.
	Observers *SigninObservers
	// UnknownUsersFromClaims, with Catalog, lets in a user without a User
	// entity, with the identity the provider handed over.
	UnknownUsersFromClaims bool
	// RecentSignIn is how long after a user proved who they are a session's
	// identity says recentSignIn.
	RecentSignIn time.Duration
	// Log is where lookups that fail are noted; nil is slog.Default.
	Log     *slog.Logger
	timeout time.Duration    // zero means authTimeout
	now     func() time.Time // nil means time.Now
}

func (a PluginAuth) timeoutOrDefault() time.Duration {
	if a.timeout > 0 {
		return a.timeout
	}
	return authTimeout
}

// Authenticate implements Authenticator. A user's signed-in request is
// noted as what core knows of them; a delegated credential gets its owner
// as core knows them now (see owner).
func (a PluginAuth) Authenticate(r *http.Request) (*identity.Identity, error) {
	id, err := a.find(r)
	if err != nil || id == nil || id.Guest || a.Sessions == nil {
		return id, err
	}
	if id.Delegated {
		return a.owner(r, id)
	}
	if id.ServiceAccount() {
		return id, nil // its entity says who it is now, not a sign-in
	}
	if err := a.Sessions.SeenUser(id.IdP, session.Identity{Subject: id.Subject, Groups: id.Groups, Name: id.Name, Email: id.Email}, a.clock()); err != nil {
		a.log().Warn("cannot save what core knows of a user", "user", id.Subject, "error", err)
	}
	return id, nil
}

func (a PluginAuth) settings() *PluginSettings { return settingsOf(a.Settings) }

// find is the caller as the providers say.
func (a PluginAuth) find(r *http.Request) (*identity.Identity, error) {
	if id, ok, err := a.fromSession(r); ok {
		return id, err
	}
	names := a.Registry.Providers(authCapability)
	providers := make([]*registry.Entry, 0, len(names))
	// missing: an auth plugin is not running yet, so nobody can say a
	// credential the others refuse is a bad one.
	missing := a.Registry.Undecided(authCapability)
	for _, n := range names {
		e, ok := a.Registry.Get(n)
		if !ok {
			missing = true
			continue
		}
		providers = append(providers, e)
	}
	present := map[string]bool{}
	filterCookies(r.Header.Values("Cookie"), func(name string) bool { present[name] = true; return false })

	claimed, takes := authorizationFor(r, providers)
	asked := map[string]bool{}
	// down is the first provider that could not say. Another may still know
	// the caller by a credential of its own; else the answer is down, never
	// "nobody".
	var down error
	// ask asks e unless it was asked already; done reports a recognised caller.
	ask := func(e *registry.Entry) (id *identity.Identity, done bool, err error) {
		if asked[e.Name] {
			return nil, false, nil
		}
		asked[e.Name] = true
		return a.ask(r, e, takes(e))
	}
	steps := []func(e *registry.Entry) bool{
		func(e *registry.Entry) bool {
			return slices.ContainsFunc(authCookies(e), func(c string) bool { return present[c] })
		},
		takes,
		func(e *registry.Entry) bool {
			return e.Manifest != nil && e.Manifest.Auth != nil && e.Manifest.Auth.Anonymous
		},
	}
	// A request that brought credentials is never let in as a guest: if
	// nobody accepts them, such as an expired API token, it is refused, so
	// its client learns they are bad.
	credentials := len(r.Header.Values("Authorization")) > 0
	for _, eligible := range steps {
		for _, e := range providers {
			if !eligible(e) {
				continue
			}
			id, done, err := ask(e)
			if err != nil && done {
				return nil, err // it knows them, but not who they are here
			}
			if err != nil {
				down = cmp.Or(down, err)
				continue
			}
			if done && !((credentials || down != nil) && id != nil && id.Guest) {
				return id, nil
			}
		}
	}
	if down != nil {
		return nil, down
	}
	// Nor is one with a cookie signed out: it may be the missing plugin's.
	if missing && (credentials && !claimed || len(present) > 0) {
		return nil, fmt.Errorf("%w: an auth plugin has not started yet", ErrAuthUnavailable)
	}
	return nil, nil
}

// authorizationFor tells which of providers are asked about r's Authorization
// header: those that claim it, a bearer token by how it starts or a password
// (Basic), else those that did not say what they take. claimed is whether
// one claims it.
func authorizationFor(r *http.Request, providers []*registry.Entry) (claimed bool, takes func(*registry.Entry) bool) {
	values := r.Header.Values("Authorization")
	if len(values) == 0 {
		return false, func(*registry.Entry) bool { return false }
	}
	claims := func(e *registry.Entry) bool {
		ps := bearerPrefixes(e)
		return slices.ContainsFunc(values, func(v string) bool {
			scheme, token, ok := strings.Cut(v, " ")
			token = strings.TrimSpace(token)
			if ok && strings.EqualFold(scheme, "Basic") {
				return e.Manifest != nil && e.Manifest.Auth != nil && e.Manifest.Auth.Basic
			}
			return ok && ps != nil && strings.EqualFold(scheme, "Bearer") && slices.ContainsFunc(*ps, func(p string) bool { return strings.HasPrefix(token, p) })
		})
	}
	if slices.ContainsFunc(providers, claims) {
		return true, claims
	}
	return false, func(e *registry.Entry) bool { return bearerPrefixes(e) == nil }
}

func bearerPrefixes(e *registry.Entry) *[]string {
	if e.Manifest == nil || e.Manifest.Auth == nil {
		return nil
	}
	return e.Manifest.Auth.BearerPrefixes
}

// authCookies returns the session cookie names e declares in its manifest.
func authCookies(e *registry.Entry) []string {
	if e == nil || e.Manifest == nil || e.Manifest.Auth == nil {
		return nil
	}
	return e.Manifest.Auth.Cookies
}

// filterCookies returns the Cookie header lines keeping only the cookies whose
// name keep accepts; lines left empty are dropped.
func filterCookies(lines []string, keep func(name string) bool) []string {
	var out []string
	for _, line := range lines {
		var kept []string
		for _, part := range strings.Split(line, ";") {
			if part = textproto.TrimString(part); part == "" {
				continue
			}
			name, _, _ := strings.Cut(part, "=")
			if keep(textproto.TrimString(name)) {
				kept = append(kept, part)
			}
		}
		if len(kept) > 0 {
			out = append(out, strings.Join(kept, "; "))
		}
	}
	return out
}

// requestClient is where a request came from, as core sees it, for providers
// that note where a credential is used: the peer's address (no proxy header
// is trusted) and the User-Agent, cut to maxUserAgent bytes.
func requestClient(r *http.Request) map[string]string {
	c := map[string]string{"ip": clientIP(r)}
	if ua := r.UserAgent(); ua != "" {
		c["userAgent"] = truncateUA(ua)
	}
	return c
}

// providerIdentity is what core takes from a provider's identity; anything
// else it sends (guest, idp) is ignored.
type providerIdentity struct {
	Subject     string   `json:"sub"`
	Groups      []string `json:"groups"`
	IdPGroups   []string `json:"idpGroups"`
	Name        string   `json:"name"`
	Email       string   `json:"email"`
	IdPSubject  string   `json:"idpSubject"`
	Timezone    string   `json:"timezone"`
	Credential  string   `json:"credential"`
	Delegated   bool     `json:"delegated"`
	Scopes      []string `json:"scopes"`
	Permissions []string `json:"permissions"`
}

// ask calls e's authenticate endpoint with e's own cookies and the request's
// Authorization header. done is false only for {"identity": null}; with
// users: catalog a recognised user without a User entity is done with a nil
// identity (not logged in, and no other provider is asked).
func (a PluginAuth) ask(r *http.Request, e *registry.Entry, authorization bool) (id *identity.Identity, done bool, err error) {
	switch a.Registry.Status(e.Name) {
	case registry.StatusReady, registry.StatusDegraded:
	default:
		return nil, false, fmt.Errorf("%w: provider %s is not available", ErrAuthUnavailable, e.Name)
	}
	own := authCookies(e)
	headers := map[string][]string{}
	if v := filterCookies(r.Header.Values("Cookie"), func(n string) bool { return slices.Contains(own, n) }); len(v) > 0 {
		headers["Cookie"] = v
	}
	if v := r.Header.Values("Authorization"); authorization && len(v) > 0 {
		headers["Authorization"] = v
	}
	in := map[string]any{"method": r.Method, "path": r.URL.Path, "host": r.Host, "headers": headers, "client": requestClient(r)}
	ctx, cancel := context.WithTimeout(r.Context(), a.timeoutOrDefault())
	defer cancel()
	var raw map[string]json.RawMessage
	if err := e.Client.PostJSON(ctx, authPath, in, &raw); err != nil {
		return nil, false, fmt.Errorf("%w: provider %s: %w", ErrAuthUnavailable, e.Name, err)
	}
	fail := func(format string, args ...any) (*identity.Identity, bool, error) {
		return nil, false, fmt.Errorf("%w: provider %s: %s", ErrAuthUnavailable, e.Name, fmt.Sprintf(format, args...))
	}
	rawID, hasID := raw["identity"]
	nullID := !hasID || string(rawID) == "null"
	if rawGuest, ok := raw["guest"]; ok {
		var guest bool
		if string(rawGuest) != "true" && string(rawGuest) != "false" || json.Unmarshal(rawGuest, &guest) != nil {
			return fail("guest is not a boolean")
		}
		if guest {
			if !nullID {
				return fail("response has both guest and an identity")
			}
			g := identity.Guest()
			g.IdP = e.Name
			return &g, true, nil
		}
	}
	if !hasID {
		return fail("response has no identity key")
	}
	if nullID {
		return nil, false, nil
	}
	var pid providerIdentity
	if err := json.Unmarshal(rawID, &pid); err != nil {
		return fail("bad identity: %v", err)
	}
	sub, groups, err := checkIdentity(pid, a.settings().IdentityPrefixes.lane(e.Name))
	if err != nil {
		return fail("%v", err)
	}
	if sub.Kind == identity.ServiceAccountKind {
		id, err = a.serviceAccount(r.Context(), e, sub)
	} else {
		if !pid.Delegated {
			if groups, err = withIdPGroups(r.Context(), a.GroupMap, e.Name, groups, pid.IdPGroups); err != nil {
				return nil, false, err
			}
		}
		id, err = a.identityOf(r.Context(), sub, groups, pid.Name, pid.Email, e.Name)
	}
	if err == nil {
		if err = checkScope(pid); err != nil {
			return fail("%v", err)
		}
	}
	if id != nil {
		id.Scopes, id.Permissions, id.Delegated = pid.Scopes, pid.Permissions, pid.Delegated
		if credentialRE.MatchString(pid.Credential) {
			id.Credential = pid.Credential
		}
	}
	return id, true, err
}

// checkIdentity checks a provider's identity, handed over in lane l: sub a
// user ref, groups group refs. It returns them in full form, mapped to
// core's names, groups sorted, nil when none. sub may instead be a service
// account's, which comes alone: its entity says the rest, and whether the
// provider may hand it over is its caller's to check.
func checkIdentity(pid providerIdentity, l identityLane) (sub entityref.Ref, groups []string, err error) {
	if pid.Subject == "" {
		return sub, nil, errors.New("identity has no sub")
	}
	if err := checkIdPGroups(pid.IdPGroups); err != nil {
		return sub, nil, err
	}
	if err := checkIdPSubject(pid.IdPSubject); err != nil {
		return sub, nil, err
	}
	if pid.Delegated && l.prefix != "" {
		return sub, nil, errors.New("an auth plugin with an identity prefix cannot hand over delegated credentials")
	}
	sub, err = entityref.Parse(pid.Subject, "user")
	if err == nil && sub.Kind == identity.ServiceAccountKind {
		switch {
		case pid.Delegated:
			return sub, nil, errors.New("a service account is not delegated: it acts as itself")
		case len(pid.Groups) > 0 || len(pid.IdPGroups) > 0 || pid.IdPSubject != "" || pid.Name != "" || pid.Email != "" || pid.Timezone != "":
			return sub, nil, errors.New("a service account comes alone: its ServiceAccount entity says its groups and name")
		case sub.Namespace != "default":
			return sub, nil, fmt.Errorf("service account %q is not in the default namespace", sub.String())
		}
		return sub, nil, nil
	}
	if err != nil || sub.Kind != "user" {
		return sub, nil, fmt.Errorf("sub %q is not a user ref", pid.Subject)
	}
	if sub, err = l.toCore(sub, pid.Delegated); err != nil {
		return sub, nil, err
	}
	for _, g := range pid.Groups {
		ref, err := entityref.Parse(g, "group")
		if err != nil || ref.Kind != "group" {
			return sub, nil, fmt.Errorf("group %q is not a group ref", g)
		}
		if ref, err = l.toCore(ref, false); err != nil {
			return sub, nil, err
		}
		groups = append(groups, ref.String())
	}
	if groups = sortedUnique(groups); len(groups) == 0 {
		groups = nil
	}
	return sub, groups, nil
}

// identityOf is the identity of sub, signed in through provider idp: from
// the catalog with users: catalog (nil when it has no such user), else as
// the provider described it.
func (a PluginAuth) identityOf(ctx context.Context, sub entityref.Ref, groups []string, name, email, idp string) (*identity.Identity, error) {
	if a.Catalog != nil {
		id, err := a.resolveFromCatalog(ctx, sub)
		if id != nil {
			id.IdP = idp
		}
		if id != nil || err != nil || !a.UnknownUsersFromClaims {
			return id, err
		}
	}
	return &identity.Identity{Subject: sub.String(), Groups: groups, Name: name, Email: email, IdP: idp}, nil
}

// fromSession is the identity of the core session r carries. ok is false
// when it carries none in force, and the providers are asked as before. A
// session of a provider no longer in the graph, or no longer handing its
// sign-ins to core, ends.
func (a PluginAuth) fromSession(r *http.Request) (id *identity.Identity, ok bool, err error) {
	if a.Sessions == nil {
		return nil, false, nil
	}
	token := sessionToken(r)
	x, found, err := a.Sessions.Lookup(token)
	if err != nil {
		return nil, true, fmt.Errorf("%w: sessions: %w", ErrAuthUnavailable, err)
	}
	if !found {
		return nil, false, nil
	}
	e, registered := a.Registry.Get(x.Provider)
	if !registered && a.Registry.MayProvide(x.Provider, authCapability) {
		// Its plugin is starting or broken: the session is kept, and works
		// again with it.
		return nil, true, fmt.Errorf("%w: provider %s has not started yet", ErrAuthUnavailable, x.Provider)
	}
	if !registered || !a.Registry.Provides(x.Provider, authCapability) || !e.Manifest.CoreSessions() {
		_, _ = a.Sessions.Delete(token)
		return nil, false, nil
	}
	if every := e.Manifest.RevalidateEvery(); every > 0 {
		switch {
		case a.Sessions.StartCheck(token, every):
			who, answered, err := a.revalidate(r, e, x)
			if err := a.Sessions.EndCheck(token, answered, who); err != nil {
				return nil, true, fmt.Errorf("%w: %w", ErrAuthUnavailable, err)
			}
			switch {
			case answered && who == nil:
				return nil, false, nil // ended at the provider
			case answered:
				x.Identity = *who
				a.Observers.tell("revalidate", x.Provider, *who)
			case time.Since(x.Checked) >= 2*every:
				return nil, true, err
			}
		case time.Since(x.Checked) >= 2*every:
			// Another request is checking a session long overdue.
			return nil, true, fmt.Errorf("%w: session of %s is being revalidated", ErrAuthUnavailable, x.Provider)
		}
	}
	sub, err := entityref.Parse(x.Identity.Subject, "user")
	if err != nil {
		return nil, true, fmt.Errorf("%w: session of %q: %w", ErrAuthUnavailable, x.Identity.Subject, err)
	}
	id, err = a.identityOf(r.Context(), sub, x.Identity.Groups, x.Identity.Name, x.Identity.Email, x.Provider)
	if id != nil {
		id.AuthTime = x.AuthTime
		id.RecentSignIn = isRecent(x.AuthTime, a.RecentSignIn, a.clock())
		id.Session = x.ID
	}
	return id, true, err
}

// revalidate asks provider e whether session x still stands, and who it is
// now. answered is false when e could not say (err tells why); then who is
// nil. who is nil too when the session no longer stands. The provider may
// change groups and profile, never the user.
func (a PluginAuth) revalidate(r *http.Request, e *registry.Entry, x *session.Session) (who *session.Identity, answered bool, err error) {
	switch a.Registry.Status(e.Name) {
	case registry.StatusReady, registry.StatusDegraded:
	default:
		return nil, false, fmt.Errorf("%w: provider %s is not available", ErrAuthUnavailable, e.Name)
	}
	ctx, cancel := context.WithTimeout(r.Context(), a.timeoutOrDefault())
	defer cancel()
	lane := a.settings().IdentityPrefixes.lane(e.Name)
	theirs, err := lane.toPlugin(x.Identity.Subject)
	if err != nil {
		return nil, false, fmt.Errorf("%w: provider %s: session check: %w", ErrAuthUnavailable, e.Name, err)
	}
	var raw map[string]json.RawMessage
	in := map[string]string{"sub": theirs, "externalId": x.ExternalID}
	if err := e.Client.PostJSON(ctx, sessionPath, in, &raw); err != nil {
		return nil, false, fmt.Errorf("%w: provider %s: %w", ErrAuthUnavailable, e.Name, err)
	}
	rawID, ok := raw["identity"]
	if !ok {
		return nil, false, fmt.Errorf("%w: provider %s: session check answered no identity key", ErrAuthUnavailable, e.Name)
	}
	if string(rawID) == "null" {
		return nil, true, nil
	}
	var pid providerIdentity
	if err := json.Unmarshal(rawID, &pid); err != nil {
		return nil, false, fmt.Errorf("%w: provider %s: session check: %w", ErrAuthUnavailable, e.Name, err)
	}
	id, err := sessionIdentity(r.Context(), pid, lane, a.GroupMap, e.Name)
	if err == nil && id.Subject != x.Identity.Subject {
		err = fmt.Errorf("answered for %s", id.Subject)
	}
	if err != nil {
		return nil, false, fmt.Errorf("%w: provider %s: session check: %w", ErrAuthUnavailable, e.Name, err)
	}
	return &id, true, nil
}

// resolveFromCatalog takes the identity of sub from its catalog User entity. A
// nil identity with a nil error means the catalog has no such user.
func (a PluginAuth) resolveFromCatalog(parent context.Context, sub entityref.Ref) (*identity.Identity, error) {
	ctx, cancel := context.WithTimeout(parent, a.timeoutOrDefault())
	defer cancel()
	id, err := a.Catalog.Resolve(ctx, sub)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAuthUnavailable, err)
	}
	return id, nil
}
