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
// entity with the annotation kigumi.dev/idp-group.<plugin>: <id>[,<id>...]
// is the group of each id it lists, for that auth plugin only. Ids no Group
// maps are dropped, so the operator decides which of the provider's groups
// mean anything in kigumi, and one auth plugin's ids never map to groups
// meant for another's.

// IdPGroupAnnotation is the annotation prefix of the Group entities that
// map an auth plugin's group ids; the plugin's name follows.
const IdPGroupAnnotation = "kigumi.dev/idp-group."

const (
	groupMapTTL  = time.Minute
	maxIdPGroups = 500  // ids a plugin may hand over
	maxIdPGroup  = 256  // characters in an id
	maxMapped    = 5000 // Group entities that map one plugin's ids
)

// GroupMap maps auth plugins' group ids to kigumi groups through the
// catalog, keeping each plugin's map for a minute. When the catalog cannot
// be read it keeps the last map; with none, the ids map to nothing.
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
	fetched time.Time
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
// maps plugin's ids to. A nil m maps nothing.
func withIdPGroups(ctx context.Context, m *GroupMap, plugin string, groups, ids []string) []string {
	if m == nil || len(ids) == 0 {
		return groups
	}
	mapped := m.Groups(ctx, plugin, ids)
	if len(mapped) == 0 {
		return groups
	}
	return sortedUnique(append(slices.Clone(groups), mapped...))
}

// Groups answers the groups plugin's ids map to.
func (m *GroupMap) Groups(ctx context.Context, plugin string, ids []string) []string {
	gm := m.current(ctx, plugin)
	var out []string
	for _, id := range ids {
		out = append(out, gm.groups[id]...)
	}
	return out
}

// current answers plugin's map, fetching it when it is older than a minute
// unless another request is fetching it already.
func (m *GroupMap) current(ctx context.Context, plugin string) idpGroupMap {
	m.mu.Lock()
	gm, ok := m.maps[plugin]
	if ok && m.now().Sub(gm.fetched) < groupMapTTL || ok && m.fetch[plugin] {
		m.mu.Unlock()
		return gm
	}
	m.fetch[plugin] = true
	m.mu.Unlock()

	fresh, err := m.load(ctx, plugin)
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.fetch, plugin)
	if err != nil {
		m.log.Warn("cannot read which groups an auth plugin's group ids map to; keeping the last map", "plugin", plugin, "error", err)
		if !ok {
			return idpGroupMap{}
		}
		gm.fetched = m.now() // ask again in a minute, not on every request
		m.maps[plugin] = gm
		return gm
	}
	m.maps[plugin] = fresh
	return fresh
}

// load reads the Group entities that map plugin's ids.
func (m *GroupMap) load(ctx context.Context, plugin string) (idpGroupMap, error) {
	p, ok := m.reg.Provider(catalogCapability)
	if !ok {
		return idpGroupMap{}, errors.New("no plugin provides " + catalogCapability)
	}
	switch m.reg.Status(p.Name) {
	case registry.StatusReady, registry.StatusDegraded:
	default:
		return idpGroupMap{}, fmt.Errorf("catalog provider %s is not available", p.Name)
	}
	ctx, cancel := context.WithTimeout(ctx, authTimeout)
	defer cancel()
	key := IdPGroupAnnotation + plugin
	out := idpGroupMap{groups: map[string][]string{}, fetched: m.now()}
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
			Total int `json:"total"`
		}
		q := url.Values{"kind": {"group"}, "annotation": {key}, "limit": {"1000"}, "offset": {strconv.Itoa(offset)}}
		if err := p.Client.GetJSONAs(ctx, coreCaller, "/_kigumi/cap/catalog.v1/entities?"+q.Encode(), &page); err != nil {
			return idpGroupMap{}, err
		}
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
					out.groups[id] = append(out.groups[id], g.String())
				}
			}
		}
		offset += len(page.Items)
		if len(page.Items) == 0 || offset >= page.Total {
			return out, nil
		}
		if offset >= maxMapped {
			return idpGroupMap{}, fmt.Errorf("more than %d groups map %s's ids", maxMapped, plugin)
		}
	}
}
