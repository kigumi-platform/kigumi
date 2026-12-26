package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// A service account is a non-human identity, serviceaccount:<ns>/<name>,
// that a ServiceAccount entity in the catalog declares: the entity says
// which team owns it and which groups it is in. One auth plugin, the one
// whose manifest says auth.serviceAccounts, hands accounts over, such as
// for their API tokens; core takes everything else about the account from
// the entity, so removing the entity, or its owner, ends the account.

// account is a service account as its entity declares it.
type account struct {
	Sub    string   `json:"sub"`
	Name   string   `json:"name,omitempty"`
	Owner  string   `json:"owner"`
	Groups []string `json:"groups"` // never null
	// AssumableBy are the plugins its entity lets assume it
	// (spec.assumableBy), with plugins[].assumeServiceAccounts.
	AssumableBy []string `json:"-"`
}

// accountEntry is a cached account lookup; a is nil when there is no such
// account.
type accountEntry struct {
	a       *account
	expires time.Time
}

// Account answers the service account ref, or nil when the catalog has no
// ServiceAccount entity for it, or its owner is no Group the catalog has.
// Failures are returned and never cached.
func (c *CatalogResolver) Account(ctx context.Context, ref entityref.Ref) (*account, error) {
	key := ref.String()
	now := c.now()
	c.mu.Lock()
	hit, ok := c.accounts[key]
	c.mu.Unlock()
	if ok && now.Before(hit.expires) {
		return cloneAccount(hit.a), nil
	}
	a, err := c.fetchAccount(ctx, ref)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.sweepLocked(now)
	c.accounts[key] = accountEntry{a: a, expires: now.Add(c.ttl)}
	c.mu.Unlock()
	return cloneAccount(a), nil
}

func (c *CatalogResolver) fetchAccount(ctx context.Context, ref entityref.Ref) (*account, error) {
	p, err := c.provider()
	if err != nil {
		return nil, err
	}
	var entity struct {
		Metadata struct {
			Title string `json:"title"`
		} `json:"metadata"`
		Spec struct {
			AssumableBy []string `json:"assumableBy"`
		} `json:"spec"`
		Relations []struct {
			Type      string `json:"type"`
			TargetRef string `json:"targetRef"`
		} `json:"relations"`
	}
	if found, err := getEntity(ctx, p, ref, &entity); !found || err != nil {
		return nil, err
	}
	a := &account{Sub: ref.String(), Name: entity.Metadata.Title, Groups: []string{}, AssumableBy: entity.Spec.AssumableBy}
	for _, rel := range entity.Relations {
		if rel.Type != "memberOf" && rel.Type != "ownedBy" {
			continue
		}
		g, err := entityref.Parse(rel.TargetRef, "group")
		if err != nil || g.Kind != "group" {
			return nil, fmt.Errorf("look up %s: %s target %q is not a group ref", ref, rel.Type, rel.TargetRef)
		}
		if rel.Type == "ownedBy" {
			a.Owner = g.String()
		} else {
			a.Groups = append(a.Groups, g.String())
		}
	}
	if a.Owner == "" {
		return nil, nil // an account nobody owns is none
	}
	owner, _ := entityref.Parse(a.Owner, "group")
	if found, err := getEntity(ctx, p, owner, &struct{}{}); !found || err != nil {
		return nil, err // nor is one whose owner is gone
	}
	a.Groups = sortedUnique(a.Groups)
	return a, nil
}

// getEntity reads the entity ref from catalog provider p into v, answering
// whether there is one.
func getEntity(ctx context.Context, p *registry.Entry, ref entityref.Ref, v any) (bool, error) {
	path := catalogEntities + ref.Kind + "/" + ref.Namespace + "/" + ref.Name
	if err := p.Client.GetJSONAs(ctx, coreCaller, path, v); err != nil {
		var se *plugin.StatusError
		if errors.As(err, &se) && se.Code == http.StatusNotFound {
			return false, nil
		}
		return false, fmt.Errorf("look up %s: %w", ref, err)
	}
	return true, nil
}

func cloneAccount(a *account) *account {
	if a == nil {
		return nil
	}
	c := *a
	c.Groups = slices.Clone(a.Groups)
	c.AssumableBy = slices.Clone(a.AssumableBy)
	return &c
}

// identity is the account's identity, as a request with one of its
// credentials, handed over by provider idp, has.
func (a *account) identity(idp string) *identity.Identity {
	return &identity.Identity{Subject: a.Sub, Groups: slices.Clone(a.Groups), Name: a.Name, IdP: idp}
}

// accountSource says why provider e may not hand over service accounts,
// or nil when it may: its manifest says auth.serviceAccounts, it has no
// identity prefix, and no other provider says so too.
func (a PluginAuth) accountSource(e *registry.Entry) error {
	switch {
	case !e.Manifest.ServiceAccounts():
		return errors.New("its manifest does not say auth.serviceAccounts")
	case a.settings().IdentityPrefixes[e.Name] != "":
		return errors.New("an auth plugin with an identity prefix cannot hand over service accounts")
	}
	for _, name := range a.Registry.Providers(authCapability) {
		if o, ok := a.Registry.Get(name); ok && name != e.Name && o.Manifest.ServiceAccounts() {
			return fmt.Errorf("plugins %s and %s both say auth.serviceAccounts; only one may", e.Name, name)
		}
	}
	return nil
}

// serviceAccount is the identity of the service account sub, which
// provider e handed over, or nil when there is no such account.
func (a PluginAuth) serviceAccount(ctx context.Context, e *registry.Entry, sub entityref.Ref) (*identity.Identity, error) {
	if err := a.accountSource(e); err != nil {
		return nil, fmt.Errorf("%w: provider %s handed over service account %s: %w", ErrAuthUnavailable, e.Name, sub, err)
	}
	if a.Accounts == nil {
		return nil, fmt.Errorf("%w: service accounts need a catalog", ErrAuthUnavailable)
	}
	ctx, cancel := context.WithTimeout(ctx, a.timeoutOrDefault())
	defer cancel()
	acct, err := a.Accounts.Account(ctx, sub)
	switch {
	case err != nil:
		return nil, fmt.Errorf("%w: %w", ErrAuthUnavailable, err)
	case acct == nil:
		return nil, nil
	}
	return acct.identity(e.Name), nil
}

const (
	serviceIdentitiesPath  = "/_kigumi/service-identities"
	maxServiceIdentityBody = 4 << 10
	// maxForLength bounds a request's for, an entity ref.
	maxForLength = 300
)

// handleServiceIdentity serves POST /_kigumi/service-identities: it
// answers the account the body names, as its ServiceAccount entity
// declares it, and its identity signed for the calling plugin. Three
// plugins may ask: the auth plugin that hands over service accounts, for
// any account, so it can ask permission.v1 and other plugins about one as
// about any caller, such as to offer only the permissions the account
// holds when making it a token; a plugin kigumi.yml binds an account to
// (plugins[].serviceAccount), for that account, to call capabilities as
// it when no user is asking; and a plugin kigumi.yml lets assume accounts
// (plugins[].assumeServiceAccounts), for an account whose entity names it
// in spec.assumableBy, saying what for, such as the workflows plugin
// starting a Workflow trigger's run as the account the trigger names. The
// last takes both keys: the operator's and the account owner's.
func (s *server) handleServiceIdentity(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.callerFromToken(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "plugin token required")
		return
	}
	a, ok := s.auth.(PluginAuth)
	if !ok {
		writeError(w, http.StatusForbidden, "forbidden", "kigumi has no auth plugins")
		return
	}
	sourceErr := a.accountSource(caller)
	bound := a.settings().BoundAccounts[caller.Name]
	assume := a.settings().AssumeAccounts[caller.Name]
	if sourceErr != nil && bound == "" && !assume {
		writeError(w, http.StatusForbidden, "forbidden", "only the auth plugin that hands over service accounts, a plugin kigumi.yml binds an account to (plugins[].serviceAccount), or one it lets assume accounts (plugins[].assumeServiceAccounts) may ask")
		return
	}
	var in struct {
		Sub string `json:"sub"`
		For string `json:"for"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxServiceIdentityBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "malformed body: "+err.Error())
		return
	}
	if in.Sub == "" && sourceErr != nil && bound != "" {
		in.Sub = bound // a bound plugin need not know its account's name
	}
	ref, err := entityref.Parse(in.Sub, identity.ServiceAccountKind)
	if err != nil || ref.Kind != identity.ServiceAccountKind || ref.Namespace != "default" {
		writeError(w, http.StatusBadRequest, "bad_request", "sub must be a service account in the default namespace, such as serviceaccount:default/deploy-bot")
		return
	}
	if in.For != "" {
		if f, err := entityref.Parse(in.For, ""); err != nil || f.Kind == "" || len(in.For) > maxForLength {
			writeError(w, http.StatusBadRequest, "bad_request", "for must be the ref of the entity the identity is for, such as workflow:default/build")
			return
		}
	}
	// Assumed: neither the auth plugin's nor the plugin's own account.
	assumed := sourceErr != nil && ref.String() != bound
	switch {
	case assumed && !assume:
		writeError(w, http.StatusForbidden, "forbidden", "this plugin may act only as the service account kigumi.yml binds to it, "+bound)
		return
	case assumed && in.For == "":
		writeError(w, http.StatusBadRequest, "bad_request", "for is required to assume an account: the ref of the entity the identity is for, such as workflow:default/build")
		return
	}
	if a.Accounts == nil {
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "service accounts need a catalog")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), a.timeoutOrDefault())
	defer cancel()
	acct, err := a.Accounts.Account(ctx, ref)
	switch {
	case err != nil:
		s.log.Warn("cannot look up a service account", "account", ref.String(), "error", err)
		writeError(w, http.StatusServiceUnavailable, "catalog_unavailable", "cannot look up the account now; try again shortly")
		return
	case acct == nil:
		writeError(w, http.StatusNotFound, "not_found", "no such service account: the catalog has no ServiceAccount entity for it, or its owner is gone")
		return
	case assumed && !slices.Contains(acct.AssumableBy, caller.Name):
		writeError(w, http.StatusForbidden, "forbidden", "the account's ServiceAccount entity does not let "+caller.Name+" assume it (spec.assumableBy)")
		return
	}
	now := time.Now()
	tok, err := s.signer.Sign(*acct.identity(caller.Name), caller.Name, now)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal", "cannot sign the identity")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"identity": tok, "expiresAt": now.Add(identity.TokenTTL).UTC().Truncate(time.Second), "account": acct})
}
