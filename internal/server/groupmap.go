package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// An auth plugin may hand over the groups its identity provider puts the
// user in as the provider names them (idpGroups), such as Entra's object
// ids. They become kigumi groups only where the catalog says so: a Group
// entity with the annotation kigumi/idp-group.<plugin>: <id>[,<id>...]
// is the group of each id it lists, for that auth plugin only. Ids no Group
// maps are dropped, so the operator decides which of the provider's groups
// mean anything in kigumi, and one auth plugin's ids never map to groups
// meant for another's.
//
// Until the catalog has read every source (catalog.v1 complete), an id it
// does not map may yet be mapped by a source it has not read, such as a git
// source still cloning. The groups a sign-in gets stay with its session, so
// core does not sign in a user whose ids it cannot map yet: it answers
// unavailable, as for a User entity it cannot look up, until the catalog has
// answered completely once. So does a catalog it cannot ask before then. After that an incomplete answer never replaces
// the last complete map.

// IdPGroupAnnotation is the annotation prefix of the Group entities that
// map an auth plugin's group ids; the plugin's name follows.
const IdPGroupAnnotation = "kigumi/idp-group."

const (
	groupMapTTL   = time.Minute
	groupMapRetry = 5 * time.Second // after an incomplete answer

	maxIdPGroups = 500  // ids a plugin may hand over
	maxIdPGroup  = 256  // characters in an id
	maxMapped    = 5000 // Group entities that map one plugin's ids
)

// GroupMap maps auth plugins' group ids to kigumi groups through the
// catalog, keeping each plugin's map for a minute. When the catalog cannot
// be read, or answers incompletely, it keeps the last complete map, asking
// again after a few seconds when the answer was incomplete; with none, the
// ids cannot be mapped yet. Without a catalog they map to nothing.
type GroupMap struct {
	reg *registry.Registry
	log *slog.Logger
	now func() time.Time

	mu    sync.Mutex
	maps  map[string]idpGroupMap // by auth plugin
	fetch map[string]bool        // plugins whose map is being fetched
}

type idpGroupMap struct {
	groups  map[string][]string // id -> group refs
	next    time.Time           // when to ask the catalog again
	partial bool                // no complete answer yet: an id may map in a source not read
}

// NewGroupMap reads Group entities through reg's catalog.v1 provider. log
// is where failures are noted; nil is slog.Default.
func NewGroupMap(reg *registry.Registry, log *slog.Logger) *GroupMap {
	if log == nil {
		log = slog.Default()
	}
	return &GroupMap{reg: reg, log: log, now: time.Now, maps: map[string]idpGroupMap{}, fetch: map[string]bool{}}
}

// checkIdPGroups checks the group ids a provider hands over.
func checkIdPGroups(ids []string) error {
	if len(ids) > maxIdPGroups {
		return fmt.Errorf("at most %d idpGroups", maxIdPGroups)
	}
	for _, id := range ids {
		if id == "" || len(id) > maxIdPGroup || strings.ContainsAny(id, ",\x00") {
			return fmt.Errorf("idpGroups entry %q is empty, too long or has a comma", id)
		}
	}
	return nil
}

// withIdPGroups adds to groups, sorted and without repeats, the groups m
// maps plugin's ids to. A nil m maps nothing. It fails, wrapping
// ErrAuthUnavailable, while m cannot map the ids yet.
func withIdPGroups(ctx context.Context, m *GroupMap, plugin string, groups, ids []string) ([]string, error) {
	if m == nil || len(ids) == 0 {
		return groups, nil
	}
	mapped, err := m.Groups(ctx, plugin, ids)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAuthUnavailable, err)
	}
	if len(mapped) == 0 {
		return groups, nil
	}
	return sortedUnique(append(slices.Clone(groups), mapped...)), nil
}

// Groups answers the groups plugin's ids map to. It fails while the
// catalog has not answered completely once, as an id it does not map yet
// may be mapped by a source it has not read, or one it could not ask.
func (m *GroupMap) Groups(ctx context.Context, plugin string, ids []string) ([]string, error) {
	gm := m.current(ctx, plugin)
	if gm.partial {
		return nil, fmt.Errorf("which groups %s's group ids map to is not known yet: the catalog has not answered with every source", plugin)
	}
	var out []string
	for _, id := range ids {
		out = append(out, gm.groups[id]...)
	}
	return out, nil
}

// current answers plugin's map, fetching it when due unless another
// request is fetching it already.
func (m *GroupMap) current(ctx context.Context, plugin string) idpGroupMap {
	m.mu.Lock()
	gm, ok := m.maps[plugin]
	if ok && m.now().Before(gm.next) || ok && m.fetch[plugin] {
		m.mu.Unlock()
		return gm
	}
	m.fetch[plugin] = true
	m.mu.Unlock()

	fresh, complete, err := m.load(ctx, plugin)
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.fetch, plugin)
	now := m.now()
	switch {
	case complete: // never with err
		gm = idpGroupMap{groups: fresh, next: now.Add(groupMapTTL)}
	case ok && !gm.partial && err != nil:
		m.log.Warn("cannot read which groups an auth plugin's group ids map to; keeping the last map", "plugin", plugin, "error", err)
		gm.next = now.Add(groupMapTTL) // not on every request
	case ok && !gm.partial:
		m.log.Warn("the catalog has not read every source again yet; keeping the last map of an auth plugin's group ids", "plugin", plugin)
		gm.next = now.Add(groupMapRetry)
	default:
		if err != nil {
			m.log.Warn("cannot read which groups an auth plugin's group ids map to; refusing sign-ins with them until it answers", "plugin", plugin, "error", err)
		}
		gm = idpGroupMap{next: now.Add(groupMapRetry), partial: true} // its groups would go unused
	}
	m.maps[plugin] = gm
	return gm
}

// load reads the Group entities that map plugin's ids, and whether the
// catalog had read every source for every page.
func (m *GroupMap) load(ctx context.Context, plugin string) (map[string][]string, bool, error) {
	p, ok := m.reg.Provider(catalogCapability)
	if !ok && m.reg.HasProvider(catalogCapability) {
		return nil, false, errors.New("the catalog has not started yet")
	}
	if !ok {
		return nil, true, nil // no catalog maps nothing
	}
	switch m.reg.Status(p.Name) {
	case registry.StatusReady, registry.StatusDegraded:
	default:
		return nil, false, fmt.Errorf("catalog provider %s is not available", p.Name)
	}
	ctx, cancel := context.WithTimeout(ctx, authTimeout)
	defer cancel()
	key := IdPGroupAnnotation + plugin
	out, complete := map[string][]string{}, true
	for offset := 0; ; {
		var page struct {
			Items []struct {
				Kind     string `json:"kind"`
				Metadata struct {
					Name        string            `json:"name"`
					Namespace   string            `json:"namespace"`
					Annotations map[string]string `json:"annotations"`
				} `json:"metadata"`
			} `json:"items"`
			Total    int  `json:"total"`
			Complete bool `json:"complete"`
		}
		q := url.Values{"kind": {"group"}, "annotation": {key}, "limit": {"1000"}, "offset": {strconv.Itoa(offset)}}
		if err := p.Client.GetJSONAs(ctx, coreCaller, "/_kigumi/cap/catalog.v1/entities?"+q.Encode(), &page); err != nil {
			return nil, false, err
		}
		complete = complete && page.Complete
		for _, it := range page.Items {
			ns := it.Metadata.Namespace
			if ns == "" {
				ns = "default"
			}
			g, err := entityref.Parse("group:"+ns+"/"+it.Metadata.Name, "group")
			if err != nil || !strings.EqualFold(it.Kind, "group") {
				continue
			}
			for id := range strings.SplitSeq(it.Metadata.Annotations[key], ",") {
				if id = strings.TrimSpace(id); id != "" {
					out[id] = append(out[id], g.String())
				}
			}
		}
		offset += len(page.Items)
		if len(page.Items) == 0 || offset >= page.Total {
			return out, complete, nil
		}
		if offset >= maxMapped {
			return nil, false, fmt.Errorf("more than %d groups map %s's ids", maxMapped, plugin)
		}
	}
}
