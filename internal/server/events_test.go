package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"maps"

	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	apispec "kigumi.sadman.xyz/kigumi/spec"
)

// headerAuth authenticates X-User as user:default/<name>, in the groups
// X-Groups names, with the scopes X-Scopes and the permissions
// X-Permissions name as an API token's, and nobody without it. While off is set nobody
// authenticates, as after signing out.
type headerAuth struct{ off *atomic.Bool }

func (a headerAuth) Authenticate(r *http.Request) (*identity.Identity, error) {
	u := r.Header.Get("X-User")
	if u == "" || (a.off != nil && a.off.Load()) {
		return nil, nil
	}
	id := &identity.Identity{Subject: "user:default/" + u}
	for _, g := range strings.Split(r.Header.Get("X-Groups"), ",") {
		if g != "" {
			id.Groups = append(id.Groups, "group:default/"+g)
		}
	}
	if s := r.Header.Get("X-Scopes"); s != "" {
		id.Scopes = strings.Split(s, ",")
	}
	if p := r.Header.Get("X-Permissions"); p != "" {
		id.Permissions = strings.Split(p, ",")
	}
	return id, nil
}

// eventsEnv is a hub with "pub", which publishes pub.thing.changed.v1
// (browser-visible, data {n}) and pub.job.done.v1 (plugins only, no
// data); "sub", which subscribes to pub.*; "quiet", which subscribes to
// nothing; and "perm", granting core.events.watch to admin.
type eventsEnv struct {
	h   http.Handler
	hub *hub
	off atomic.Bool
}

func eventsSetup(t *testing.T, opts EventsOptions, more ...func(*Options)) *eventsEnv {
	t.Helper()
	return eventsSetupWith(t, opts, extraPlugins{}, more...)
}

// extraPlugins are plugins a test adds to eventsSetup's.
type extraPlugins struct {
	nodes     []graph.Node
	manifests map[string]*manifest.Manifest
}

func eventsSetupWith(t *testing.T, opts EventsOptions, extra extraPlugins, more ...func(*Options)) *eventsEnv {
	t.Helper()
	env := &eventsEnv{}
	nodes := []graph.Node{
		{Name: "pub", Mount: "/pub"},
		{Name: "sub", Mount: "/sub"},
		{Name: "quiet", Mount: "/quiet"},
		{Name: "perm", Mount: "/perm", Provides: []string{"permission.v1"}},
	}
	nodes = append(nodes, extra.nodes...)
	g, err := graph.Resolve(nodes)
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	pub := &manifest.Manifest{Name: "pub", Events: &manifest.Events{Publishes: []manifest.EventType{
		{Type: "pub.thing.changed.v1", Description: "A thing changed", Visibility: "browser", Schema: map[string]any{
			"type": "object", "required": []any{"n"}, "additionalProperties": false, "properties": map[string]any{"n": map[string]any{"type": "integer"}},
		}},
		{Type: "pub.job.done.v1", Description: "A job ended"},
	}}}
	manifests := map[string]*manifest.Manifest{
		"pub":   pub,
		"sub":   {Name: "sub", Events: &manifest.Events{Subscribes: []string{"pub.*"}}},
		"quiet": {Name: "quiet"},
		"perm":  {Name: "perm"},
	}
	maps.Copy(manifests, extra.manifests)
	for name, m := range manifests {
		if err := validManifest(m); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	perm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := signer.VerifyFor(r.Header.Get("X-Kigumi-Identity"), "perm", time.Now())
		var in struct{ Checks []struct{ Permission string } }
		json.NewDecoder(r.Body).Decode(&in)
		var res []map[string]bool
		for _, c := range in.Checks {
			res = append(res, map[string]bool{"allow": err == nil && (id.Subject == "user:default/admin" && (c.Permission == eventsWatch || c.Permission == statusRead || c.Permission == pluginsRestart || c.Permission == manifest.CoreConfigReload || c.Permission == holdManage) ||
				id.Subject == "user:default/auditor" && c.Permission == holdRead)})
		}
		json.NewEncoder(w).Encode(map[string]any{"results": res})
	}))
	t.Cleanup(perm.Close)
	for _, n := range nodes {
		c, err := plugin.NewURLClient(n.Name, perm.URL, "tok-"+n.Name)
		if err != nil {
			t.Fatal(err)
		}
		reg.Add(&registry.Entry{Name: n.Name, Mount: n.Mount, Manifest: manifests[n.Name], Client: c, Token: "tok-" + n.Name})
		reg.SetHealth(n.Name, true, nil)
	}
	env.hub = newHub(opts, nil)
	o := Options{Registry: reg, Signer: signer, Auth: headerAuth{&env.off}, Permissions: NewPermissionChecker(reg, signer), Events: &EventHub{env.hub}}
	for _, f := range more {
		f(&o)
	}
	env.h = New(o)
	return env
}

// validManifest validates the events part of m, which defaults visibility
// and compiles schemas, as core does with every manifest it reads.
func validManifest(m *manifest.Manifest) error {
	m.APIVersion, m.Version = "kigumi/v1", "1.0.0"

	return m.Validate()
}

func as(user string, groups ...string) map[string]string {
	return map[string]string{"X-User": user, "X-Groups": strings.Join(groups, ",")}
}

func (e *eventsEnv) publish(t *testing.T, plugin, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", eventsPath, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok-"+plugin)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	checkSpec("POST", eventsPath, rec)
	return rec
}

// published publishes body as pub and answers the versions core gave.
func (e *eventsEnv) published(t *testing.T, body string) []string {
	t.Helper()
	rec := e.publish(t, "pub", body)
	if rec.Code != 202 {
		t.Fatalf("publish: %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Items []struct{ ID, ResourceVersion string }
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	var vs []string
	for _, it := range out.Items {
		vs = append(vs, it.ResourceVersion)
	}
	return vs
}

func thing(n int, to ...string) string {
	tos, _ := json.Marshal(to)
	return fmt.Sprintf(`{"type":"pub.thing.changed.v1","subject":"thing:%d","data":{"n":%d},"to":%s}`, n, n, tos)
}

func TestPublishEvents(t *testing.T) {
	e := eventsSetup(t, EventsOptions{})
	for _, c := range []struct {
		name, plugin, body string
		code               int
		errCode, msg       string
	}{
		{"no token", "", `{"events":[{"type":"pub.job.done.v1"}]}`, 401, "unauthenticated", ""},
		{"undeclared", "sub", `{"events":[{"type":"pub.job.done.v1"}]}`, 403, "event_type_not_declared", "declares no event type"},
		{"empty", "pub", `{"events":[]}`, 400, "bad_request", "1 to 500"},
		{"unknown field", "pub", `{"events":[{"type":"pub.job.done.v1","colour":1}]}`, 400, "bad_request", "unknown field"},
		{"data off schema", "pub", `{"events":[{"type":"pub.thing.changed.v1","data":{"n":"x"},"to":["user:default/a"]}]}`, 400, "bad_request", "data:"},
		{"data without schema", "pub", `{"events":[{"type":"pub.job.done.v1","data":{"n":1}}]}`, 400, "bad_request", "carry no data"},
		{"to on a plugins type", "pub", `{"events":[{"type":"pub.job.done.v1","to":["user:default/a"]}]}`, 400, "bad_request", "visibility plugins"},
		{"browser type without to", "pub", `{"events":[{"type":"pub.thing.changed.v1","data":{"n":1}}]}`, 400, "bad_request", "to names 1 to"},
		{"short ref", "pub", `{"events":[{"type":"pub.thing.changed.v1","data":{"n":1},"to":["alice"]}]}`, 400, "bad_request", "not a full user"},
		{"other kind", "pub", `{"events":[{"type":"pub.thing.changed.v1","data":{"n":1},"to":["component:default/x"]}]}`, 400, "bad_request", "not a full user"},
		{"bad traceparent", "pub", `{"events":[{"type":"pub.job.done.v1","traceparent":"x"}]}`, 400, "bad_request", "traceparent"},
		{"control subject", "pub", `{"events":[{"type":"pub.job.done.v1","subject":"a\nb"}]}`, 400, "bad_request", "subject"},
		{"one bad of two", "pub", `{"events":[{"type":"pub.job.done.v1"},{"type":"pub.nope.v1"}]}`, 403, "event_type_not_declared", "events[1]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := e.publish(t, c.plugin, c.body)
			if rec.Code != c.code || errCode(t, rec) != c.errCode || !strings.Contains(rec.Body.String(), c.msg) {
				t.Errorf("%d %s", rec.Code, rec.Body)
			}
		})
	}
	if h := e.hub.headVersion(); h != 0 {
		t.Fatalf("refused publishes took events: head %d", h)
	}
	vs := e.published(t, `{"events":[{"type":"pub.job.done.v1","id":"j1"},`+thing(1, "user:default/alice")+`]}`)
	if len(vs) != 2 || vs[0] != e.hub.version(1) || vs[1] != e.hub.version(2) {
		t.Errorf("versions %v", vs)
	}
}

func TestPublishRate(t *testing.T) {
	e := eventsSetup(t, EventsOptions{PublishRate: &Rate{PerMinute: 60, Burst: 2}})
	e.published(t, `{"events":[{"type":"pub.job.done.v1"},{"type":"pub.job.done.v1"}]}`)
	rec := e.publish(t, "pub", `{"events":[{"type":"pub.job.done.v1"}]}`)
	if rec.Code != 429 || rec.Header().Get("Retry-After") != "1" {
		t.Errorf("over the rate: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
}

func TestListEvents(t *testing.T) {
	e := eventsSetup(t, EventsOptions{})
	e.published(t, `{"events":[{"type":"pub.job.done.v1","subject":"job:1"},`+thing(1, "user:default/alice")+`]}`)
	list := func(hdr map[string]string, query string) (int, []cloudEvent, string) {
		rec := do(e.h, "GET", eventsPath+query, hdr)
		var out struct {
			Items           []cloudEvent
			ResourceVersion string
		}
		json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out.Items, out.ResourceVersion
	}
	code, items, head := list(bearer("sub"), "")
	if code != 200 || len(items) != 2 || items[0].Type != "pub.thing.changed.v1" || string(items[0].Data) != `{"n":1}` || items[1].Subject != "job:1" || head != e.hub.version(2) {
		t.Errorf("sub: %d %+v %s", code, items, head)
	}
	if items[0].SpecVersion != "1.0" || items[0].Source != "pub" || items[0].ID == "" || items[0].DataContentType != "application/json" || items[0].ResourceVersion != e.hub.version(2) {
		t.Errorf("envelope %+v", items[0])
	}
	if code, items, _ := list(bearer("sub"), "?types=pub.job.done.v1"); code != 200 || len(items) != 1 {
		t.Errorf("types: %d %+v", code, items)
	}
	if code, items, _ := list(bearer("sub"), "?subject=thing:1&source=pub"); code != 200 || len(items) != 1 || items[0].Subject != "thing:1" {
		t.Errorf("subject: %d %+v", code, items)
	}
	if code, items, head := list(bearer("sub"), "?limit=0"); code != 200 || len(items) != 0 || head != e.hub.version(2) {
		t.Errorf("limit=0: %d %+v %s", code, items, head)
	}
	if code, _, _ := list(bearer("quiet"), ""); code != 403 {
		t.Errorf("a plugin subscribing to nothing: %d", code)
	}
	if code, _, _ := list(bearer("sub"), "?types=other.*"); code != 403 {
		t.Errorf("outside the subscriptions: %d", code)
	}
	if code, _, _ := list(bearer("sub"), "?types=nope"); code != 400 {
		t.Errorf("bad type: %d", code)
	}
	if code, _, _ := list(as("alice"), ""); code != 403 {
		t.Errorf("a user lists: %d", code)
	}
	if code, _, _ := list(as("alice"), "?all=true"); code != 403 {
		t.Errorf("a user without core.events.watch, all: %d", code)
	}
	if code, items, _ := list(as("admin"), "?all=true"); code != 200 || len(items) != 2 || string(items[0].Data) != `{"n":1}` {
		t.Errorf("admin: %d %+v", code, items)
	}
	if code, _, _ := list(nil, ""); code != 401 {
		t.Errorf("nobody: %d", code)
	}
}

// sse is one Server-Sent Event.
type sse struct{ event, id, data string }

// stream reads a watch's events.
type stream struct {
	t      *testing.T
	resp   *http.Response
	events chan sse
}

func (e *eventsEnv) watch(t *testing.T, hdr map[string]string, query string) (*stream, *http.Response) {
	t.Helper()
	srv := httptest.NewServer(e.h)
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+eventsPath+"?watch=true"+query, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != 200 {
		return nil, resp
	}
	s := &stream{t: t, resp: resp, events: make(chan sse, 100)}
	go func() {
		defer close(s.events)
		sc := bufio.NewScanner(resp.Body)
		var cur sse
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if cur != (sse{}) {
					s.events <- cur
				}
				cur = sse{}
			case strings.HasPrefix(line, "event: "):
				cur.event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "id: "):
				cur.id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "data: "):
				cur.data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	return s, resp
}

// next is the stream's next event, failing after a second.
func (s *stream) next() sse {
	s.t.Helper()
	select {
	case ev, ok := <-s.events:
		if !ok {
			s.t.Fatal("the stream ended")
		}
		return ev
	case <-time.After(time.Second):
		s.t.Fatal("no event in time")
	}
	return sse{}
}

// ended reports whether the stream ends within a second.
func (s *stream) ended() bool {
	timeout := time.After(time.Second)
	for {
		select {
		case _, ok := <-s.events:
			if !ok {
				return true
			}
		case <-timeout:
			return false
		}
	}
}

func (s *stream) ready() (version string, relist bool) {
	s.t.Helper()
	ev := s.next()
	var r struct {
		ResourceVersion string
		Relist          bool
	}
	if ev.event != "ready" || json.Unmarshal([]byte(ev.data), &r) != nil {
		s.t.Fatalf("want ready, got %+v", ev)
	}
	return r.ResourceVersion, r.Relist
}

func (s *stream) event() cloudEvent {
	s.t.Helper()
	ev := s.next()
	var ce cloudEvent
	if ev.event != "" || json.Unmarshal([]byte(ev.data), &ce) != nil || ev.id != ce.ResourceVersion {
		s.t.Fatalf("want an event, got %+v", ev)
	}
	return ce
}

func TestWatchPlugin(t *testing.T) {
	e := eventsSetup(t, EventsOptions{})
	e.published(t, `{"events":[{"type":"pub.job.done.v1","subject":"before"}]}`)
	s, _ := e.watch(t, bearer("sub"), "")
	if v, relist := s.ready(); v != e.hub.version(1) || relist {
		t.Fatalf("ready %s %v", v, relist)
	}
	e.published(t, `{"events":[{"type":"pub.job.done.v1","subject":"job:1"},`+thing(7, "user:default/alice")+`]}`)
	if ce := s.event(); ce.Subject != "job:1" || ce.ResourceVersion != e.hub.version(2) {
		t.Errorf("first %+v", ce)
	}
	if ce := s.event(); ce.Type != "pub.thing.changed.v1" || string(ce.Data) != `{"n":7}` {
		t.Errorf("second %+v", ce)
	}
	if _, resp := e.watch(t, bearer("quiet"), ""); resp.StatusCode != 403 {
		t.Errorf("subscribing to nothing: %d", resp.StatusCode)
	}
}

// exportPlugins add exp, which publishes a type that may leave kigumi
// and one that may not, and out, the plugin kigumi.yml lets export events.
var exportPlugins = extraPlugins{
	nodes: []graph.Node{{Name: "exp", Mount: "/exp"}, {Name: "out", Mount: "/out"}},
	manifests: map[string]*manifest.Manifest{
		"exp": {Name: "exp", Events: &manifest.Events{Publishes: []manifest.EventType{
			{Type: "exp.thing.changed.v1", Description: "A thing changed", Schema: map[string]any{
				"type": "object", "additionalProperties": false, "properties": map[string]any{
					"owners": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					"by":     map[string]any{"type": "string"},
				},
			}, Export: &apispec.EventExport{Entities: "subject", Refs: []string{"data.owners", "data.by"}}},
			{Type: "exp.secret.changed.v1", Description: "Something inside changed"},
		}}},
		"out": {Name: "out"},
	},
}

// An event of a type that may leave kigumi names its entities and refs in
// full, so whoever delivers it can check them; one about no entity is
// allowed, to be told as something to read again.
func TestPublishExportable(t *testing.T) {
	e := eventsSetupWith(t, EventsOptions{}, exportPlugins)
	for body, want := range map[string]string{
		`{"type":"exp.thing.changed.v1","subject":"receipts","data":{}}`:                                                        "is not a full entity ref",
		`{"type":"exp.thing.changed.v1","subject":"component:default/receipts","data":{"owners":["group:default/a","team-b"]}}`: "team-b",
		`{"type":"exp.thing.changed.v1","subject":"component:default/receipts","data":{"by":"alice"}}`:                          "data.by",
	} {
		if rec := e.publish(t, "exp", `{"events":[`+body+`]}`); rec.Code != 400 || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	for _, body := range []string{
		`{"type":"exp.thing.changed.v1","subject":"component:default/receipts","data":{"owners":["group:default/a"],"by":"user:default/alice"}}`,
		`{"type":"exp.thing.changed.v1","data":{}}`,
		`{"type":"exp.secret.changed.v1","subject":"anything"}`,
	} {
		if rec := e.publish(t, "exp", `{"events":[`+body+`]}`); rec.Code != 202 {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
}

// An open stream ends, with no further event, once a reload takes the right
// to export away.
func TestWatchExportableEndsWithTheRight(t *testing.T) {
	var may atomic.Pointer[PluginSettings]
	may.Store(&PluginSettings{ExportEvents: map[string]bool{"out": true}})
	e := eventsSetupWith(t, EventsOptions{}, exportPlugins, func(o *Options) { o.Settings = may.Load })
	s, _ := e.watch(t, bearer("out"), "&exportable=true")
	s.ready()
	may.Store(&PluginSettings{})
	e.publish(t, "exp", `{"events":[{"type":"exp.thing.changed.v1","subject":"component:default/receipts","data":{}}]}`)
	select {
	case ev, ok := <-s.events:
		if ok {
			t.Errorf("heard %+v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Error("the stream goes on")
	}
}

// A plugin kigumi.yml lets export events hears every event of a type that
// may leave kigumi, with data, subscribing to none; no other plugin, and
// no person, hears them that way.
func TestWatchExportable(t *testing.T) {
	e := eventsSetupWith(t, EventsOptions{}, exportPlugins, func(o *Options) {
		o.Settings = FixedSettings(PluginSettings{ExportEvents: map[string]bool{"out": true}})
	})
	for name, hdr := range map[string]map[string]string{"plugin not let": bearer("sub"), "admin": as("admin")} {
		if _, resp := e.watch(t, hdr, "&exportable=true"); resp.StatusCode != 403 {
			t.Errorf("%s: %d", name, resp.StatusCode)
		}
	}
	s, _ := e.watch(t, bearer("out"), "&exportable=true")
	s.ready()
	e.publish(t, "exp", `{"events":[{"type":"exp.secret.changed.v1","subject":"x"},{"type":"exp.thing.changed.v1","subject":"component:default/receipts","data":{"by":"user:default/alice"}}]}`)
	e.published(t, `{"events":[{"type":"pub.job.done.v1","subject":"job:1"}]}`)
	if ce := s.event(); ce.Type != "exp.thing.changed.v1" || string(ce.Data) != `{"by":"user:default/alice"}` {
		t.Errorf("heard %+v", ce)
	}
	if _, resp := e.watch(t, bearer("out"), ""); resp.StatusCode != 403 {
		t.Errorf("without exportable, its subscriptions (none): %d", resp.StatusCode)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", eventTypesPath, nil)
	req.Header.Set("Authorization", "Bearer tok-out")
	e.h.ServeHTTP(rec, req)
	checkSpec("GET", eventTypesPath, rec)
	if !strings.Contains(rec.Body.String(), `"export":{"entities":"subject","refs":["data.owners","data.by"]}`) {
		t.Errorf("event types: %s", rec.Body)
	}
}

// A watcher resuming from a version it holds gets what it missed, then
// what follows, without a gap or a repeat.
func TestWatchResumes(t *testing.T) {
	e := eventsSetup(t, EventsOptions{})
	vs := e.published(t, `{"events":[{"type":"pub.job.done.v1","subject":"1"},{"type":"pub.job.done.v1","subject":"2"},{"type":"pub.job.done.v1","subject":"3"}]}`)
	s, _ := e.watch(t, bearer("sub"), "&resourceVersion="+vs[0])
	if v, _ := s.ready(); v != vs[0] {
		t.Errorf("ready %s", v)
	}
	for _, want := range []string{"2", "3"} {
		if ce := s.event(); ce.Subject != want {
			t.Errorf("want %s, got %+v", want, ce)
		}
	}
	e.published(t, `{"events":[{"type":"pub.job.done.v1","subject":"4"}]}`)
	if ce := s.event(); ce.Subject != "4" {
		t.Errorf("then %+v", ce)
	}
}

func TestWatchGone(t *testing.T) {
	e := eventsSetup(t, EventsOptions{MaxEvents: 2})
	vs := e.published(t, `{"events":[{"type":"pub.job.done.v1"},{"type":"pub.job.done.v1"},{"type":"pub.job.done.v1"},{"type":"pub.job.done.v1"}]}`)
	for _, c := range []struct{ name, version string }{
		{"left the window", vs[0]},
		{"another core's", "0123456789ab.3"},
		{"ahead of the head", e.hub.version(9)},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, resp := e.watch(t, bearer("sub"), "&resourceVersion="+c.version); resp.StatusCode != 410 {
				t.Errorf("%d", resp.StatusCode)
			}
		})
	}
	if _, resp := e.watch(t, bearer("sub"), "&resourceVersion=nope"); resp.StatusCode != 400 {
		t.Errorf("not a version: %d", resp.StatusCode)
	}
	// The oldest version still resumable is the last one dropped.
	s, _ := e.watch(t, bearer("sub"), "&resourceVersion="+vs[1])
	s.ready()
	if ce := s.event(); ce.ResourceVersion != vs[2] {
		t.Errorf("from the window's edge %+v", ce)
	}
	// A browser that cannot read a 410 starts at the head and relists.
	hdr := as("alice")
	hdr["Last-Event-ID"] = vs[0]
	s, _ = e.watch(t, hdr, "")
	if v, relist := s.ready(); v != vs[3] || !relist {
		t.Errorf("Last-Event-ID gone: %s %v", v, relist)
	}
	hdr["Last-Event-ID"] = vs[2]
	s, _ = e.watch(t, hdr, "")
	if v, relist := s.ready(); v != vs[2] || relist {
		t.Errorf("Last-Event-ID in the window: %s %v", v, relist)
	}
}

// People hear the browser-visible events addressed to them or a group of
// theirs, without data; admins hear everything with data.
func TestWatchPeople(t *testing.T) {
	e := eventsSetup(t, EventsOptions{})
	alice, _ := e.watch(t, as("alice", "dev"), "")
	alice.ready()
	bob, _ := e.watch(t, as("bob"), "")
	bob.ready()
	admin, _ := e.watch(t, as("admin"), "&all=true")
	admin.ready()
	e.published(t, `{"events":[`+thing(1, "user:default/bob")+`,{"type":"pub.job.done.v1","traceparent":"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"},`+thing(2, "group:default/dev")+`,`+thing(3, "user:default/alice", "group:default/dev")+`]}`)
	for _, n := range []string{"thing:2", "thing:3"} {
		ce := alice.event()
		if ce.Subject != n || ce.Data != nil || ce.DataContentType != "" {
			t.Errorf("alice: want %s without data, got %+v", n, ce)
		}
	}
	if ce := bob.event(); ce.Subject != "thing:1" {
		t.Errorf("bob %+v", ce)
	}
	var got []string
	for range 4 {
		ce := admin.event()
		got = append(got, ce.Type+" "+string(ce.Data)+" "+ce.TraceParent)
	}
	if want := []string{`pub.thing.changed.v1 {"n":1} `, "pub.job.done.v1  00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01", `pub.thing.changed.v1 {"n":2} `, `pub.thing.changed.v1 {"n":3} `}; !slices.Equal(got, want) {
		t.Errorf("admin %q", got)
	}
	if _, resp := e.watch(t, as("alice"), "&all=true"); resp.StatusCode != 403 {
		t.Errorf("all without core.events.watch: %d", resp.StatusCode)
	}
	if _, resp := e.watch(t, nil, ""); resp.StatusCode != 401 {
		t.Errorf("nobody: %d", resp.StatusCode)
	}
}

// Each beat sends the head as a bookmark and re-checks the caller: one who
// no longer authenticates stops hearing.
func TestWatchBeat(t *testing.T) {
	old := streamBeat
	streamBeat = 50 * time.Millisecond
	t.Cleanup(func() { streamBeat = old })
	e := eventsSetup(t, EventsOptions{})
	s, _ := e.watch(t, as("alice"), "")
	s.ready()
	e.published(t, `{"events":[`+thing(1, "user:default/bob")+`]}`)
	ev := s.next()
	if ev.event != "bookmark" || ev.id != e.hub.version(1) || ev.data != fmt.Sprintf(`{"resourceVersion":%q}`, e.hub.version(1)) {
		t.Errorf("bookmark %+v", ev)
	}
	e.off.Store(true)
	if !s.ended() {
		t.Error("the stream outlived its caller's sign-in")
	}
}

func TestWatchEndsWithHub(t *testing.T) {
	e := eventsSetup(t, EventsOptions{})
	s, _ := e.watch(t, bearer("sub"), "")
	s.ready()
	e.hub.close()
	if !s.ended() {
		t.Error("the stream outlived the hub")
	}
}

func TestWatchCaps(t *testing.T) {
	e := eventsSetup(t, EventsOptions{})
	for range maxWatchersPerCaller {
		s, _ := e.watch(t, as("alice"), "")
		s.ready()
	}
	if _, resp := e.watch(t, as("alice"), ""); resp.StatusCode != 429 {
		t.Errorf("one stream too many: %d", resp.StatusCode)
	}
	if s, _ := e.watch(t, as("bob"), ""); s == nil {
		t.Error("another caller is refused")
	}
}

// A watcher too far behind is ended, so it reconnects from the last
// version it had, rather than holding events in core.
func TestHubDropsSlowWatchers(t *testing.T) {
	h := newHub(EventsOptions{}, nil)
	w := &watcher{caller: "plugin:sub", kind: watcherPlugin, types: []string{"pub.*"}}
	if _, err := h.watch(w, 0); err != nil {
		t.Fatal(err)
	}
	for i := range watchBuffer + 1 {
		h.publish([]*hubEvent{{ev: cloudEvent{Type: "pub.job.done.v1", ID: fmt.Sprint(i)}}})
	}
	select {
	case <-w.over:
	default:
		t.Fatal("a watcher past its buffer was not ended")
	}
}

// The window keeps MaxEvents events and none older than Retention once
// newer ones arrive.
func TestHubWindow(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	h := newHub(EventsOptions{Retention: time.Minute, MaxEvents: 3}, func() time.Time { return now })
	add := func() { h.publish([]*hubEvent{{ev: cloudEvent{Type: "pub.job.done.v1"}}}) }
	for range 5 {
		add()
	}
	if len(h.events) != 3 || h.events[0].rv != 3 || h.gone != 2 {
		t.Fatalf("by count: %d events from %d, gone %d", len(h.events), h.events[0].rv, h.gone)
	}
	now = now.Add(2 * time.Minute)
	add()
	if len(h.events) != 1 || h.events[0].rv != 6 || h.gone != 5 {
		t.Fatalf("by age: %d events from %d, gone %d", len(h.events), h.events[0].rv, h.gone)
	}
	if _, err := h.watch(&watcher{caller: "x"}, 4); err != errGone {
		t.Errorf("from a dropped version: %v", err)
	}
	if _, err := h.watch(&watcher{caller: "x"}, 5); err != nil {
		t.Errorf("from the window's edge: %v", err)
	}
}

func TestEventWatchers(t *testing.T) {
	e := eventsSetup(t, EventsOptions{})
	s, _ := e.watch(t, bearer("sub"), "")
	s.ready()
	e.published(t, `{"events":[{"type":"pub.job.done.v1"}]}`)
	s.event()
	rec := do(e.h, "GET", eventWatchersPath, as("admin"))
	var out struct {
		Items           []watcherView
		ResourceVersion string
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != 200 || len(out.Items) != 1 || out.Items[0].Kind != "plugin" || out.Items[0].Who != "sub" || out.Items[0].Lag != 0 || out.Items[0].ResourceVersion != e.hub.version(1) {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	for _, hdr := range []map[string]string{as("alice"), bearer("sub")} {
		if rec := do(e.h, "GET", eventWatchersPath, hdr); rec.Code != 403 {
			t.Errorf("%v: %d", hdr, rec.Code)
		}
	}
}

func TestEventTypes(t *testing.T) {
	e := eventsSetup(t, EventsOptions{})
	rec := do(e.h, "GET", eventTypesPath, bearer("quiet"))
	var out struct {
		Items []struct {
			declaredEventType
			Subscribers []string
		}
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != 200 || len(out.Items) != 4 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for i, want := range []string{CapabilityChanged, PluginStatusChanged} {
		if c := out.Items[i]; c.Type != want || c.Plugin != "kigumi" || c.Schema["type"] != "object" {
			t.Errorf("core's %+v, want %s", c, want)
		}
	}
	job, th := out.Items[2], out.Items[3]
	if job.Type != "pub.job.done.v1" || job.Plugin != "pub" || job.Visibility != "plugins" || job.Schema != nil || !slices.Equal(job.Subscribers, []string{"sub"}) {
		t.Errorf("job %+v", job)
	}
	if th.Type != "pub.thing.changed.v1" || th.Visibility != "browser" || th.Schema["type"] != "object" {
		t.Errorf("thing %+v", th)
	}
	if rec := do(e.h, "GET", eventTypesPath, as("admin")); rec.Code != 200 {
		t.Errorf("admin: %d", rec.Code)
	}
	if rec := do(e.h, "GET", eventTypesPath, as("alice")); rec.Code != 403 {
		t.Errorf("alice: %d", rec.Code)
	}
	tag := rec.Header().Get("ETag")
	if rec := do(e.h, "GET", eventTypesPath, map[string]string{"Authorization": "Bearer tok-quiet", "If-None-Match": tag}); rec.Code != 304 {
		t.Errorf("If-None-Match: %d", rec.Code)
	}
}

// A person never hears an event of a type for plugins only, even one that
// somehow names them.
func TestHubPeopleHearBrowserTypesOnly(t *testing.T) {
	h := newHub(EventsOptions{}, nil)
	w := &watcher{caller: "user:alice", kind: watcherUser, refs: map[string]bool{"user:default/alice": true}}
	if _, err := h.watch(w, 0); err != nil {
		t.Fatal(err)
	}
	h.publish([]*hubEvent{
		{ev: cloudEvent{Type: "pub.job.done.v1", Subject: "plugins"}, to: []string{"user:default/alice"}},
		{ev: cloudEvent{Type: "pub.thing.changed.v1", Subject: "browser"}, to: []string{"user:default/alice"}, browser: true},
	})
	if got := (<-w.ch).ev.Subject; got != "browser" || len(w.ch) != 0 {
		t.Errorf("heard %s, %d more", got, len(w.ch))
	}
}

// Core's own events reach the plugins subscribed to them, with data, and
// never browsers.
func TestPublishCore(t *testing.T) {
	h := newHub(EventsOptions{}, nil)
	(&EventHub{h}).PublishCore(PluginStatusChanged, "plugin:a", map[string]string{"plugin": "a", "from": "ready", "to": "unhealthy"})
	evs, _ := h.list(&watcher{kind: "plugin", types: []string{"kigumi.plugin.*"}, data: true}, 10)
	if len(evs) != 1 {
		t.Fatalf("%d events", len(evs))
	}
	e := evs[0]
	if e.browser || e.ev.Source != "kigumi" || e.ev.Subject != "plugin:a" || e.ev.ID == "" || !strings.Contains(string(e.full), `"to":"unhealthy"`) {
		t.Errorf("%+v %s", e.ev, e.full)
	}
	typ := coreEventTypes[0]
	if err := typ.Compile(); err != nil {
		t.Fatal(err)
	}
	if err := typ.ValidateData(e.ev.Data); err != nil {
		t.Errorf("data does not match its schema: %v", err)
	}
	if err := typ.ValidateData([]byte(`{"plugin":"a","from":"ready","to":"gone"}`)); err == nil {
		t.Error("schema takes any status")
	}
}

// A type a contract declares is published by every provider of its
// capability that lists it (events.provides), checked against the
// contract's schema, and heard by a plugin subscribing to it once, the
// source naming which provider; no other plugin may publish it.
func TestContractEvents(t *testing.T) {
	provider := func(name string) *manifest.Manifest {
		return &manifest.Manifest{Name: name, Provides: []string{"workflow.v1"}, Events: &manifest.Events{Provides: []string{"workflow.run.changed.v1"}}}
	}
	e := eventsSetupWith(t, EventsOptions{}, extraPlugins{
		nodes: []graph.Node{{Name: "eng1", Mount: "/eng1", Provides: []string{"workflow.v1"}}, {Name: "eng2", Mount: "/eng2", Provides: []string{"workflow.v1"}}, {Name: "dep", Mount: "/dep"}},
		manifests: map[string]*manifest.Manifest{"eng1": provider("eng1"), "eng2": provider("eng2"),
			"dep": {Name: "dep", Events: &manifest.Events{Subscribes: []string{"workflow.run.changed.v1"}}}},
	})
	run := func(id string) string {
		return `{"events":[{"type":"workflow.run.changed.v1","subject":"component:default/a","data":{"run":"` + id + `","workflows":["workflow:default/deploy"]}}]}`
	}
	for _, c := range []struct {
		plugin, body string
		code         int
		msg          string
	}{
		{"eng1", run("r1"), 202, ""},
		{"eng2", run("r2"), 202, ""},
		{"eng1", `{"events":[{"type":"workflow.run.changed.v1","data":{"run":1}}]}`, 400, "data:"},
		{"eng1", `{"events":[{"type":"workflow.run.changed.v1","data":{"run":"r","params":{"A":"b"}}}]}`, 400, "data:"},
		{"pub", run("r3"), 403, "declares no event type"},
	} {
		if rec := e.publish(t, c.plugin, c.body); rec.Code != c.code || !strings.Contains(rec.Body.String(), c.msg) {
			t.Errorf("%s %s: %d %s", c.plugin, c.body, rec.Code, rec.Body)
		}
	}
	rec := do(e.h, "GET", eventsPath+"?types=workflow.run.changed.v1", bearer("dep"))
	var got struct{ Items []cloudEvent }
	json.Unmarshal(rec.Body.Bytes(), &got)
	// Newest first.
	if rec.Code != 200 || len(got.Items) != 2 || got.Items[0].Source != "eng2" || got.Items[1].Source != "eng1" {
		t.Errorf("dep hears: %d %s", rec.Code, rec.Body)
	}
	rec = do(e.h, "GET", eventTypesPath, bearer("dep"))
	var types struct {
		Items []struct {
			declaredEventType
			Subscribers []string
		}
	}
	json.Unmarshal(rec.Body.Bytes(), &types)
	var listed []string
	for _, it := range types.Items {
		if it.Type == "workflow.run.changed.v1" {
			if it.Contract != "workflow.v1" || it.Schema == nil || !slices.Equal(it.Subscribers, []string{"dep"}) {
				t.Errorf("%+v", it)
			}
			listed = append(listed, it.Plugin)
		}
	}
	if !slices.Equal(listed, []string{"eng1", "eng2"}) {
		t.Errorf("listed for %v", listed)
	}
}
