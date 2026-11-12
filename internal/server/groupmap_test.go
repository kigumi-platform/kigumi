package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// groupCatalog serves the Group entities that map ids for the auth plugin
// idp, and 404 for every user, counting list calls; down fails them.
type groupCatalog struct {
	lists atomic.Int32
	down  atomic.Bool
}

func (c *groupCatalog) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/_kigumi/cap/catalog.v1/entities" {
		w.WriteHeader(404)
		w.Write([]byte(entityNotFound))
		return
	}
	c.lists.Add(1)
	if c.down.Load() {
		w.WriteHeader(500)
		return
	}
	q := r.URL.Query()
	if q.Get("kind") != "group" || q.Get("annotation") != "kigumi.dev/idp-group.idp" {
		w.WriteHeader(400)
		return
	}
	items := []map[string]any{
		{"kind": "Group", "metadata": map[string]any{"name": "platform", "namespace": "default", "annotations": map[string]string{"kigumi.dev/idp-group.idp": "g-1, g-2"}}},
		{"kind": "Group", "metadata": map[string]any{"name": "sre", "namespace": "ops", "annotations": map[string]string{"kigumi.dev/idp-group.idp": "g-2"}}},
	}
	json.NewEncoder(w).Encode(map[string]any{"items": items, "total": len(items)})
}

// The provider's group ids become the groups the catalog maps them to; ids
// no Group maps are dropped.
func TestIdPGroups(t *testing.T) {
	cat := &groupCatalog{}
	reg, _ := catalogSetup(t, reply(`{"identity":{"sub":"carol","groups":["dev"],"idpGroups":["g-2","unmapped"]}}`, 200), cat.serve)
	gm := NewGroupMap(reg, nil)
	now := time.Unix(1_700_000_000, 0)
	gm.now = func() time.Time { return now }
	a := PluginAuth{Registry: reg, GroupMap: gm}
	id, err := authenticate(a)
	if err != nil || strings.Join(id.Groups, ",") != "group:default/dev,group:default/platform,group:ops/sre" {
		t.Fatalf("%+v %v", id, err)
	}
	// The map is kept for a minute.
	authenticate(a)
	if n := cat.lists.Load(); n != 1 {
		t.Errorf("catalog asked %d times", n)
	}
	// After that, a catalog that cannot answer leaves the last map.
	now = now.Add(2 * time.Minute)
	cat.down.Store(true)
	if id, err := authenticate(a); err != nil || len(id.Groups) != 3 {
		t.Errorf("stale map: %+v %v", id, err)
	}
	// With no map at all, the ids map to nothing.
	gm = NewGroupMap(reg, nil)
	if id, err := authenticate(PluginAuth{Registry: reg, GroupMap: gm}); err != nil || strings.Join(id.Groups, ",") != "group:default/dev" {
		t.Errorf("no map: %+v %v", id, err)
	}
	// Without a GroupMap (no catalog), the ids are dropped.
	if id, err := authenticate(PluginAuth{Registry: reg}); err != nil || strings.Join(id.Groups, ",") != "group:default/dev" {
		t.Errorf("no catalog: %+v %v", id, err)
	}
}

func TestIdPGroupsChecked(t *testing.T) {
	for _, body := range []string{
		`{"sub":"carol","idpGroups":[""]}`,
		`{"sub":"carol","idpGroups":["a,b"]}`,
		`{"sub":"carol","idpGroups":["` + strings.Repeat("x", 257) + `"]}`,
		`{"sub":"carol","idpGroups":[` + strings.Repeat(`"x",`, 500) + `"x"]}`,
	} {
		reg, _ := catalogSetup(t, reply(`{"identity":`+body+`}`, 200), (&groupCatalog{}).serve)
		if id, err := authenticate(PluginAuth{Registry: reg, GroupMap: NewGroupMap(reg, nil)}); id != nil || err == nil {
			t.Errorf("%.60s: %+v %v", body, id, err)
		}
	}
}

// With users: catalog and unknownUsers: claims, a user without a User entity
// signs in as the provider described them, with mapped groups.
func TestUnknownUsersFromClaims(t *testing.T) {
	cat := &groupCatalog{}
	reg, _ := catalogSetup(t, reply(`{"identity":{"sub":"carol","name":"Carol","idpGroups":["g-1"]}}`, 200), cat.serve)
	a, _ := catalogAuth(reg)
	a.GroupMap = NewGroupMap(reg, nil)
	if id, err := authenticate(a); id != nil || err != nil {
		t.Fatalf("deny: %+v %v", id, err)
	}
	a.UnknownUsersFromClaims = true
	id, err := authenticate(a)
	if err != nil || id == nil || id.Subject != "user:default/carol" || id.Name != "Carol" || strings.Join(id.Groups, ",") != "group:default/platform" {
		t.Fatalf("claims: %+v %v", id, err)
	}
}
