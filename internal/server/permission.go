package server

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

const (
	permissionCapability = "permission.v1"
	permissionPath       = "/_kigumi/cap/permission.v1/authorize"
	pluginAccessName     = "plugin.access"
	permissionTimeout    = 2 * time.Second
	permissionCacheTTL   = 10 * time.Second
	permissionCacheMax   = 10000
)

// PermissionChecker asks the permission.v1 provider whether an identity may
// access plugins (permission plugin.access) and caches the answers. It fails
// closed: whatever keeps the provider from answering is an error, never an
// allow.
type PermissionChecker struct {
	reg    *registry.Registry
	signer *identity.Signer
	now    func() time.Time
	ttl    time.Duration
	max    int
	limit  time.Duration // per authorize call
	// record, when set, is told of each decision the provider made, for
	// the audit trail.
	record func(ctx context.Context, id identity.Identity, checks []check, allow []bool, reasons []string, provider string)

	mu    sync.Mutex
	cache map[permKey]*list.Element // value: *permEntry
	order *list.List                // oldest insertion at the front
}

var errPermissionsChanged = errors.New("whether permissions are on just changed; try again")

type permKey struct {
	sub, name, email, groups string // groups: sorted, length-prefixed so no two lists collide
	idp                      string
	guest                    bool
	plugin                   string
}

type permEntry struct {
	key     permKey
	allow   bool
	expires time.Time
}

// NewPermissionChecker returns a checker that reads from reg's permission.v1
// provider and signs identities for it with signer.
func NewPermissionChecker(reg *registry.Registry, signer *identity.Signer) *PermissionChecker {
	return &PermissionChecker{
		reg: reg, signer: signer, now: time.Now, ttl: permissionCacheTTL, max: permissionCacheMax, limit: permissionTimeout,
		cache: map[permKey]*list.Element{}, order: list.New(),
	}
}

// Allowed reports for each of plugins whether id may access it, with one
// authorize call (one plugin.access check per name not answered by the cache).
// Any failure returns an error and no decisions.
func (c *PermissionChecker) Allowed(ctx context.Context, id identity.Identity, plugins []string) (map[string]bool, error) {
	return c.allowed(ctx, id, plugins, func(name string) check {
		return check{Permission: pluginAccessName, Resource: &resource{"plugin", name}}
	})
}

// allowed answers checkFor(key) for each of keys, caching by key.
func (c *PermissionChecker) allowed(ctx context.Context, id identity.Identity, plugins []string, checkFor func(string) check) (map[string]bool, error) {
	if c == nil {
		// Permissions went off between two looks (see server.perms).
		return nil, errPermissionsChanged
	}
	out := make(map[string]bool, len(plugins))
	groups := slices.Clone(id.Groups)
	slices.Sort(groups)
	var gk strings.Builder
	for _, g := range groups {
		fmt.Fprintf(&gk, "%d:%s", len(g), g)
	}
	base := permKey{sub: id.Subject, name: id.Name, email: id.Email, groups: gk.String(), idp: id.IdP, guest: id.Guest}
	now := c.now()

	var missing []string
	c.mu.Lock()
	for _, name := range plugins {
		if _, done := out[name]; done || slices.Contains(missing, name) {
			continue
		}
		k := base
		k.plugin = name
		if el, ok := c.cache[k]; ok {
			e := el.Value.(*permEntry)
			if now.Before(e.expires) {
				out[name] = e.allow
				continue
			}
			c.remove(el)
		}
		missing = append(missing, name)
	}
	c.mu.Unlock()
	if len(missing) == 0 {
		return out, nil
	}

	checks := make([]check, len(missing))
	for i, name := range missing {
		checks[i] = checkFor(name)
	}
	results, err := c.authorize(ctx, id, checks)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	for i, name := range missing {
		out[name] = results[i]
		k := base
		k.plugin = name
		if el, ok := c.cache[k]; ok {
			c.remove(el)
		}
		for len(c.cache) >= c.max && c.order.Len() > 0 {
			c.remove(c.order.Front())
		}
		c.cache[k] = c.order.PushBack(&permEntry{key: k, allow: results[i], expires: now.Add(c.ttl)})
	}
	c.mu.Unlock()
	return out, nil
}

// remove drops el from the cache; the caller holds mu.
func (c *PermissionChecker) remove(el *list.Element) {
	delete(c.cache, el.Value.(*permEntry).key)
	c.order.Remove(el)
}

// Granted reports whether id holds the global permission name (a check
// without a resource), cached as plugin access is. reg says what the
// permissions of a scoped credential imply; without any it is not read.
func (c *PermissionChecker) Granted(ctx context.Context, id identity.Identity, name string, reg permissionSet) (bool, error) {
	if !permitted(id, name, reg) {
		return false, nil
	}
	// A key no plugin name can take: plugin names never contain a space.
	got, err := c.allowed(ctx, id, []string{"permission " + name}, func(string) check { return check{Permission: name} })
	if err != nil {
		return false, err
	}
	return got["permission "+name], nil
}

type resource struct {
	Type string `json:"type"`
	Ref  string `json:"ref"`
}

type check struct {
	Permission string    `json:"permission"`
	Resource   *resource `json:"resource,omitempty"`
}

func (c *PermissionChecker) authorize(ctx context.Context, id identity.Identity, checks []check) ([]bool, error) {
	p, ok := c.reg.Provider(permissionCapability)
	if !ok {
		return nil, errors.New("no provider for " + permissionCapability)
	}
	switch c.reg.Status(p.Name) {
	case registry.StatusReady, registry.StatusDegraded:
	default:
		return nil, fmt.Errorf("permission provider %s is not available", p.Name)
	}
	token, err := c.signer.Sign(id, p.Name, time.Now())
	if err != nil {
		return nil, fmt.Errorf("sign identity: %w", err)
	}
	var resp struct {
		Results []struct {
			Allow  *bool  `json:"allow"`
			Reason string `json:"reason"`
		} `json:"results"`
	}
	ctx, cancel := context.WithTimeout(ctx, c.limit)
	defer cancel()
	if err := p.Client.PostJSONAs(ctx, coreCaller, token, permissionPath, map[string]any{"checks": checks}, &resp); err != nil {
		return nil, fmt.Errorf("authorize: %w", err)
	}
	if len(resp.Results) != len(checks) {
		return nil, fmt.Errorf("authorize: %d results for %d checks", len(resp.Results), len(checks))
	}
	allow := make([]bool, len(checks))
	for i, r := range resp.Results {
		if r.Allow == nil {
			return nil, fmt.Errorf("authorize: result %d has no allow", i)
		}
		allow[i] = *r.Allow
	}
	if c.record != nil {
		reasons := make([]string, len(resp.Results))
		for i, r := range resp.Results {
			reasons[i] = r.Reason
		}
		c.record(ctx, id, checks, allow, reasons, p.Name)
	}
	return allow, nil
}
