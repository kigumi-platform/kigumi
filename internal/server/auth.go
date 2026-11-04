package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/textproto"
	"slices"
	"strings"
	"time"

	"github.com/kigumi/kigumi/internal/entityref"
	"github.com/kigumi/kigumi/internal/identity"
	"github.com/kigumi/kigumi/internal/registry"
)

const (
	authCapability = "auth.v1"
	authPath       = "/_kigumi/cap/auth.v1/authenticate"
	authTimeout    = 2 * time.Second
)

// ErrAuthUnavailable wraps every failure to authenticate a request, so callers
// fail closed.
var ErrAuthUnavailable = errors.New("authentication unavailable")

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
	timeout time.Duration // zero means authTimeout
}

func (a PluginAuth) timeoutOrDefault() time.Duration {
	if a.timeout > 0 {
		return a.timeout
	}
	return authTimeout
}

// Authenticate implements Authenticator.
func (a PluginAuth) Authenticate(r *http.Request) (*identity.Identity, error) {
	names := a.Registry.Providers(authCapability)
	providers := make([]*registry.Entry, 0, len(names))
	for _, n := range names {
		e, ok := a.Registry.Get(n)
		if !ok {
			return nil, fmt.Errorf("%w: auth provider %s is not registered yet", ErrAuthUnavailable, n)
		}
		providers = append(providers, e)
	}
	present := map[string]bool{}
	filterCookies(r.Header.Values("Cookie"), func(name string) bool { present[name] = true; return false })

	asked := map[string]bool{}
	// ask asks e unless it was asked already; done reports a recognised caller.
	ask := func(e *registry.Entry) (id *identity.Identity, done bool, err error) {
		if asked[e.Name] {
			return nil, false, nil
		}
		asked[e.Name] = true
		return a.ask(r, e)
	}
	steps := []func(e *registry.Entry) bool{
		func(e *registry.Entry) bool {
			return slices.ContainsFunc(authCookies(e), func(c string) bool { return present[c] })
		},
		func(*registry.Entry) bool { return len(r.Header.Values("Authorization")) > 0 },
		func(e *registry.Entry) bool {
			return e.Manifest != nil && e.Manifest.Auth != nil && e.Manifest.Auth.Anonymous
		},
	}
	for _, eligible := range steps {
		for _, e := range providers {
			if !eligible(e) {
				continue
			}
			id, done, err := ask(e)
			if err != nil || done {
				return id, err
			}
		}
	}
	return nil, nil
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

// providerIdentity is what core takes from a provider's identity; anything
// else it sends (guest, idp) is ignored.
type providerIdentity struct {
	Subject string   `json:"sub"`
	Groups  []string `json:"groups"`
	Name    string   `json:"name"`
	Email   string   `json:"email"`
}

// ask calls e's authenticate endpoint with e's own cookies and the request's
// Authorization header. done is false only for {"identity": null}; with
// users: catalog a recognised user without a User entity is done with a nil
// identity (not logged in, and no other provider is asked).
func (a PluginAuth) ask(r *http.Request, e *registry.Entry) (id *identity.Identity, done bool, err error) {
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
	if v := r.Header.Values("Authorization"); len(v) > 0 {
		headers["Authorization"] = v
	}
	in := map[string]any{"method": r.Method, "path": r.URL.Path, "host": r.Host, "headers": headers}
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
	if pid.Subject == "" {
		return fail("identity has no sub")
	}
	sub, err := entityref.Parse(pid.Subject, "user")
	if err != nil || sub.Kind != "user" {
		return fail("sub %q is not a user ref", pid.Subject)
	}
	if a.Catalog != nil {
		id, err := a.resolveFromCatalog(r.Context(), sub)
		if id != nil {
			id.IdP = e.Name
		}
		return id, true, err
	}
	groups := make([]string, 0, len(pid.Groups))
	for _, g := range pid.Groups {
		ref, err := entityref.Parse(g, "group")
		if err != nil || ref.Kind != "group" {
			return fail("group %q is not a group ref", g)
		}
		groups = append(groups, ref.String())
	}
	out := &identity.Identity{Subject: sub.String(), Groups: sortedUnique(groups), Name: pid.Name, Email: pid.Email, IdP: e.Name}
	if len(out.Groups) == 0 {
		out.Groups = nil
	}
	return out, true, nil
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
