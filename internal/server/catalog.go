package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

const (
	catalogCapability = "catalog.v1"
	catalogEntities   = "/_kigumi/cap/catalog.v1/entities/"
	catalogUserPath   = catalogEntities + "user/"
	catalogCacheTTL   = 30 * time.Second
	coreCaller        = "kigumi" // X-Kigumi-Caller on calls core makes on its own behalf
)

// CatalogResolver looks up the User entity of a signed-in user through the
// catalog.v1 provider and caches the answers.
//
// Keys are user refs that authenticated, so the cache is bounded by the user
// count; expired entries are swept at most once per ttl.
type CatalogResolver struct {
	reg *registry.Registry
	now func() time.Time
	ttl time.Duration

	mu        sync.Mutex
	cache     map[string]catalogEntry
	accounts  map[string]accountEntry
	nextSweep time.Time
}

// catalogEntry is a cached lookup result; id is nil when the user has no entity.
type catalogEntry struct {
	id      *identity.Identity
	expires time.Time
}

// NewCatalogResolver returns a resolver that reads from reg's catalog.v1 provider.
func NewCatalogResolver(reg *registry.Registry) *CatalogResolver {
	return &CatalogResolver{reg: reg, now: time.Now, ttl: catalogCacheTTL, cache: map[string]catalogEntry{}, accounts: map[string]accountEntry{}}
}

// Resolve returns the identity of user taken from its User entity, or nil when
// the catalog has no such entity. Failures are returned and never cached. The
// returned identity is the caller's to modify.
func (c *CatalogResolver) Resolve(ctx context.Context, user entityref.Ref) (*identity.Identity, error) {
	key := user.String()
	now := c.now()
	c.mu.Lock()
	hit, ok := c.cache[key]
	c.mu.Unlock()
	if ok && now.Before(hit.expires) {
		return cloneIdentity(hit.id), nil
	}

	id, err := c.fetch(ctx, user)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.sweepLocked(now)
	c.cache[key] = catalogEntry{id: id, expires: now.Add(c.ttl)}
	c.mu.Unlock()
	return cloneIdentity(id), nil
}

// sweepLocked drops expired entries, at most once per ttl; the caller
// holds mu.
func (c *CatalogResolver) sweepLocked(now time.Time) {
	if now.Before(c.nextSweep) {
		return
	}
	for k, e := range c.cache {
		if !now.Before(e.expires) {
			delete(c.cache, k)
		}
	}
	for k, e := range c.accounts {
		if !now.Before(e.expires) {
			delete(c.accounts, k)
		}
	}
	c.nextSweep = now.Add(c.ttl)
}

// provider is the catalog.v1 provider, when it can be asked.
func (c *CatalogResolver) provider() (*registry.Entry, error) {
	p, ok := c.reg.Provider(catalogCapability)
	if !ok {
		return nil, errors.New("no provider for " + catalogCapability)
	}
	switch c.reg.Status(p.Name) {
	case registry.StatusReady, registry.StatusDegraded:
	default:
		return nil, fmt.Errorf("catalog provider %s is not available", p.Name)
	}
	return p, nil
}

// maxPicture is the longest picture kept: /_kigumi/me sends it on every page.
const maxPicture = 32 << 10

// A User entity a catalog source made only because the user signed in, such
// as catalog-source-signins does, is no User entity to core: it says only
// what the auth plugin said, so it must not let a user in where
// auth.unknownUsers: deny would not, nor keep one in once their own entity
// is gone.
const (
	managedByAnnotation = "kigumi/managed-by"
	managedBySignin     = "signin"
)

var pictureRE = regexp.MustCompile(`^data:image/(png|jpeg|gif|webp|svg\+xml)[;,]`)

func (c *CatalogResolver) fetch(ctx context.Context, user entityref.Ref) (*identity.Identity, error) {
	p, err := c.provider()
	if err != nil {
		return nil, err
	}
	var entity struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
		Spec struct {
			Profile struct {
				DisplayName string `json:"displayName"`
				Email       string `json:"email"`
				Picture     string `json:"picture"`
			} `json:"profile"`
		} `json:"spec"`
		Relations []struct {
			Type      string `json:"type"`
			TargetRef string `json:"targetRef"`
		} `json:"relations"`
	}
	path := catalogUserPath + user.Namespace + "/" + user.Name
	if err := p.Client.GetJSONAs(ctx, coreCaller, path, &entity); err != nil {
		var se *plugin.StatusError
		if errors.As(err, &se) && se.Code == http.StatusNotFound {
			return nil, nil
		}
		return nil, fmt.Errorf("look up %s: %w", user, err)
	}
	if entity.Metadata.Annotations[managedByAnnotation] == managedBySignin {
		return nil, nil
	}
	var groups []string
	for _, rel := range entity.Relations {
		if rel.Type != "memberOf" {
			continue
		}
		g, err := entityref.Parse(rel.TargetRef, "group")
		if err != nil || g.Kind != "group" {
			return nil, fmt.Errorf("look up %s: memberOf target %q is not a group ref", user, rel.TargetRef)
		}
		groups = append(groups, g.String())
	}
	return &identity.Identity{
		Subject: user.String(),
		Groups:  sortedUnique(groups),
		Name:    entity.Spec.Profile.DisplayName,
		Email:   entity.Spec.Profile.Email,
		Picture: inlinePicture(entity.Spec.Profile.Picture),
	}, nil
}

// inlinePicture returns picture when it is an inline image of at most
// maxPicture, else "". Pages load no images from other sites.
func inlinePicture(picture string) string {
	if len(picture) > maxPicture || !pictureRE.MatchString(picture) {
		return ""
	}
	return picture
}

func cloneIdentity(id *identity.Identity) *identity.Identity {
	if id == nil {
		return nil
	}
	c := *id
	c.Groups = slices.Clone(id.Groups)
	return &c
}

func sortedUnique(s []string) []string {
	slices.Sort(s)
	return slices.Compact(s)
}
