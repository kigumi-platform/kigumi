package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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
// with a nil error means the caller is anonymous.
type Authenticator interface {
	Authenticate(r *http.Request) (*identity.Identity, error)
}

// AnonymousAuth treats every request as anonymous.
type AnonymousAuth struct{}

// Authenticate implements Authenticator.
func (AnonymousAuth) Authenticate(*http.Request) (*identity.Identity, error) { return nil, nil }

// PluginAuth asks the plugin providing auth.v1 who the caller is. Without a
// provider in the graph every request is anonymous; a provider that is not
// registered yet (core is still starting) fails closed.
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
	p, ok := a.Registry.Provider(authCapability)
	if !ok {
		if a.Registry.HasProvider(authCapability) {
			return nil, fmt.Errorf("%w: auth provider is not registered yet", ErrAuthUnavailable)
		}
		return nil, nil
	}
	switch a.Registry.Status(p.Name) {
	case registry.StatusReady, registry.StatusDegraded:
	default:
		return nil, fmt.Errorf("%w: provider %s is not available", ErrAuthUnavailable, p.Name)
	}
	headers := map[string][]string{}
	for _, k := range []string{"Cookie", "Authorization"} {
		if v := r.Header.Values(k); len(v) > 0 {
			headers[k] = v
		}
	}
	in := map[string]any{"method": r.Method, "path": r.URL.Path, "host": r.Host, "headers": headers}
	ctx, cancel := context.WithTimeout(r.Context(), a.timeoutOrDefault())
	defer cancel()
	var raw map[string]json.RawMessage
	if err := p.Client.PostJSON(ctx, authPath, in, &raw); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAuthUnavailable, err)
	}
	rawID, present := raw["identity"]
	if !present {
		return nil, fmt.Errorf("%w: response has no identity key", ErrAuthUnavailable)
	}
	if string(rawID) == "null" {
		return nil, nil
	}
	var id identity.Identity
	if err := json.Unmarshal(rawID, &id); err != nil {
		return nil, fmt.Errorf("%w: bad identity: %w", ErrAuthUnavailable, err)
	}
	if id.Subject == "" {
		return nil, fmt.Errorf("%w: identity has no sub", ErrAuthUnavailable)
	}
	sub, err := entityref.Parse(id.Subject, "user")
	if err != nil || sub.Kind != "user" {
		return nil, fmt.Errorf("%w: sub %q is not a user ref", ErrAuthUnavailable, id.Subject)
	}
	id.Subject = sub.String()
	if a.Catalog != nil {
		return a.resolveFromCatalog(r.Context(), sub)
	}
	groups := make([]string, 0, len(id.Groups))
	for _, g := range id.Groups {
		ref, err := entityref.Parse(g, "group")
		if err != nil || ref.Kind != "group" {
			return nil, fmt.Errorf("%w: group %q is not a group ref", ErrAuthUnavailable, g)
		}
		groups = append(groups, ref.String())
	}
	id.Groups = sortedUnique(groups)
	if len(id.Groups) == 0 {
		id.Groups = nil
	}
	return &id, nil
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
