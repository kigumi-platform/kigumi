package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// groupCatalog serves the Group entities that map ids for an auth plugin,
// one a page, and 404 for every user, counting list calls; down fails them.
// partial leaves out ops/sre and makes the first page incomplete, as a
// catalog does that has read every source only by the second.
type groupCatalog struct {
	lists   atomic.Int32
	down    atomic.Bool
	partial atomic.Bool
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
	key := q.Get("annotation")
	if q.Get("kind") != "group" || !strings.HasPrefix(key, "kigumi/idp-group.") {
		w.WriteHeader(400)
		return
	}
	items := []map[string]any{
		{"kind": "Group", "metadata": map[string]any{"name": "platform", "namespace": "default", "annotations": map[string]string{key: "g-1, g-2"}}},
		{"kind": "Group", "metadata": map[string]any{"name": "sre", "namespace": "ops", "annotations": map[string]string{key: "g-2"}}},
	}
	partial := c.partial.Load()
	if partial {
		items = items[:1]
		items = append(items, map[string]any{"kind": "Group", "metadata": map[string]any{"name": "web", "namespace": "default", "annotations": map[string]string{key: "g-3"}}})
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	page := items[min(offset, len(items)):min(offset+1, len(items))]
	json.NewEncoder(w).Encode(map[string]any{"items": page, "total": len(items), "complete": !(partial && offset == 0)})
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
	// The map, read in two pages, is kept for a minute.
	authenticate(a)
	if n := cat.lists.Load(); n != 2 {
		t.Errorf("catalog asked %d times", n)
	}
	// After that, a catalog that cannot answer leaves the last map.
	now = now.Add(2 * time.Minute)
	cat.down.Store(true)
	if id, err := authenticate(a); err != nil || len(id.Groups) != 3 {
		t.Errorf("stale map: %+v %v", id, err)
	}
	// and is not asked on every request, but in a minute.
	before := cat.lists.Load()
	authenticate(a)
	if n := cat.lists.Load(); n != before {
		t.Errorf("down catalog asked again at once: %d", n-before)
	}
	// With no map at all, the ids cannot be mapped yet: unavailable, asked
	// again after a few seconds.
	gm = NewGroupMap(reg, nil)
	gm.now = func() time.Time { return now }
	a = PluginAuth{Registry: reg, GroupMap: gm}
	if id, err := authenticate(a); id != nil || !errors.Is(err, ErrAuthUnavailable) {
		t.Errorf("no map: %+v %v", id, err)
	}
	cat.down.Store(false)
	before = cat.lists.Load()
	if id, err := authenticate(a); id != nil || !errors.Is(err, ErrAuthUnavailable) || cat.lists.Load() != before {
		t.Errorf("no map, within retry: %+v %v asked %d", id, err, cat.lists.Load()-before)
	}
	now = now.Add(groupMapRetry)
	if id, err := authenticate(a); err != nil || len(id.Groups) != 3 {
		t.Errorf("no map, catalog back: %+v %v", id, err)
	}
	// So with a catalog that is not up.
	reg.SetHealth("cat", false, errors.New("starting"))
	if id, err := authenticate(PluginAuth{Registry: reg, GroupMap: NewGroupMap(reg, nil)}); id != nil || !errors.Is(err, ErrAuthUnavailable) {
		t.Errorf("catalog not up: %+v %v", id, err)
	}
	// Without a catalog, or a GroupMap, the ids are dropped.
	noCat, _ := catalogSetup(t, reply(`{"identity":{"sub":"carol","groups":["dev"],"idpGroups":["g-2"]}}`, 200), nil)
	if id, err := authenticate(PluginAuth{Registry: noCat, GroupMap: NewGroupMap(noCat, nil)}); err != nil || strings.Join(id.Groups, ",") != "group:default/dev" {
		t.Errorf("no catalog: %+v %v", id, err)
	}
	if id, err := authenticate(PluginAuth{Registry: reg}); err != nil || strings.Join(id.Groups, ",") != "group:default/dev" {
		t.Errorf("no GroupMap: %+v %v", id, err)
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

// Until the catalog has answered completely once, a user handed over with
// group ids is not signed in: an id it does not map yet may be mapped by a
// source it has not read. An incomplete answer is asked again after a few
// seconds, and never replaces a complete map.
func TestIdPGroupsIncomplete(t *testing.T) {
	cat := &groupCatalog{}
	cat.partial.Store(true)
	reg, _ := catalogSetup(t, reply(`{"identity":{"sub":"carol","groups":["dev"],"idpGroups":["g-2"]}}`, 200), cat.serve)
	gm := NewGroupMap(reg, nil)
	now := time.Unix(1_700_000_000, 0)
	gm.now = func() time.Time { return now }
	a := PluginAuth{Registry: reg, GroupMap: gm}
	unavailable := func(step string) {
		t.Helper()
		if id, err := authenticate(a); id != nil || !errors.Is(err, ErrAuthUnavailable) {
			t.Errorf("%s: %+v %v", step, id, err)
		}
	}
	// The first page is incomplete, the second not: the answer is not.
	unavailable("incomplete")
	if n := cat.lists.Load(); n != 2 {
		t.Fatalf("catalog asked %d times", n)
	}
	// Not asked again on every request, but after a few seconds.
	now = now.Add(time.Second)
	unavailable("within retry")
	if n := cat.lists.Load(); n != 2 {
		t.Errorf("asked again within retry: %d", n)
	}
	// A catalog that then cannot answer leaves it unknown, not empty.
	now = now.Add(groupMapRetry)
	cat.down.Store(true)
	unavailable("down after incomplete")
	if n := cat.lists.Load(); n != 3 {
		t.Errorf("not asked again after retry: %d", n)
	}
	now = now.Add(groupMapRetry)
	cat.down.Store(false)
	cat.partial.Store(false)
	id, err := authenticate(a)
	if err != nil || strings.Join(id.Groups, ",") != "group:default/dev,group:default/platform,group:ops/sre" {
		t.Fatalf("complete: %+v %v", id, err)
	}
	// Once due, an incomplete answer keeps the complete map, and is asked
	// again after a few seconds, not a minute.
	now = now.Add(groupMapTTL)
	cat.partial.Store(true)
	before := cat.lists.Load()
	if id, err := authenticate(a); err != nil || strings.Join(id.Groups, ",") != "group:default/dev,group:default/platform,group:ops/sre" {
		t.Errorf("incomplete after complete: %+v %v", id, err)
	}
	if n := cat.lists.Load(); n != before+2 {
		t.Errorf("incomplete after complete: asked %d times", n-before)
	}
	now = now.Add(groupMapRetry)
	authenticate(a)
	if n := cat.lists.Load(); n != before+4 {
		t.Errorf("not asked again after retry: %d", n-before)
	}
	// A user handed over without group ids needs no map.
	reg, _ = catalogSetup(t, reply(`{"identity":{"sub":"dave","groups":["dev"]}}`, 200), cat.serve)
	if id, err := authenticate(PluginAuth{Registry: reg, GroupMap: NewGroupMap(reg, nil)}); err != nil || strings.Join(id.Groups, ",") != "group:default/dev" {
		t.Errorf("no ids: %+v %v", id, err)
	}
}

// A sign-in handed over to core with group ids the catalog cannot map yet
// is refused as unavailable, so no session keeps it without its groups.
func TestTicketIdPGroupsIncomplete(t *testing.T) {
	cat := &groupCatalog{}
	cat.partial.Store(true)
	catReg, _ := catalogSetup(t, reply(`{"identity":null}`, 200), cat.serve)
	gm := NewGroupMap(catReg, nil)
	now := time.Unix(1_700_000_000, 0)
	gm.now = func() time.Time { return now }
	e := sessionSetup(t)
	e.h = New(Options{Registry: e.reg, Signer: e.signer, Auth: PluginAuth{Registry: e.reg, Sessions: e.store}, Sessions: e.store, GroupMap: gm})
	signIn := func() (*httptest.ResponseRecorder, *http.Cookie) {
		rec := do(e.h, "GET", "/_kigumi/login?provider=sso&next=/app/x", nil)
		loc, _ := url.Parse(rec.Header().Get("Location"))
		login := cookieOf(rec, loginCookie)
		return e.ticket("tok-sso", `{"login":"`+loc.Query().Get("login")+`","identity":{"sub":"carol","idpGroups":["g-2"]}}`), login
	}
	rec, _ := signIn()
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "catalog_unavailable") {
		t.Fatalf("incomplete: %d %s", rec.Code, rec.Body)
	}
	now = now.Add(groupMapRetry)
	cat.partial.Store(false)
	rec, login := signIn()
	var out struct{ Redirect string }
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("complete: %d %s", rec.Code, rec.Body)
	}
	do(e.h, "GET", out.Redirect, map[string]string{"Cookie": loginCookie + "=" + login.Value})
	if s, _ := e.store.List("user:default/carol"); len(s) != 1 || strings.Join(s[0].Identity.Groups, ",") != "group:default/platform,group:ops/sre" {
		t.Errorf("sessions %+v", s)
	}
}
