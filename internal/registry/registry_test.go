package registry

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
)

func newEntry(t *testing.T, name, mount, token string, requires, provides []string, url string) *Entry {
	t.Helper()
	if url == "" {
		url = "http://127.0.0.1:1"
	}
	c, err := plugin.NewURLClient(name, url, token)
	if err != nil {
		t.Fatal(err)
	}
	return &Entry{
		Name:     name,
		Mount:    mount,
		Manifest: &manifest.Manifest{Version: "1.2.3", Provides: provides},
		Client:   c,
		Requires: requires,
		Token:    token,
	}
}

// chainGraph: a provides a.v1; b requires a.v1 and provides b.v1; c requires b.v1.
func chainGraph() *graph.Graph {
	return &graph.Graph{
		Order:     []string{"a", "b", "c"},
		Providers: map[string]string{"a.v1": "a", "b.v1": "b"},
	}
}

func chainRegistry(t *testing.T) *Registry {
	r := New(chainGraph())
	r.Add(newEntry(t, "a", "/a", "ta", nil, []string{"a.v1"}, ""))
	r.Add(newEntry(t, "b", "/b", "tb", []string{"a.v1"}, []string{"b.v1"}, ""))
	r.Add(newEntry(t, "c", "/c", "tc", []string{"b.v1"}, nil, ""))
	return r
}

func TestStatusRules(t *testing.T) {
	r := chainRegistry(t)
	for _, n := range []string{"a", "b", "c"} {
		if got := r.Status(n); got != StatusStarting {
			t.Fatalf("%s before health = %q, want starting", n, got)
		}
	}
	if got := r.Status("nope"); got != "" {
		t.Fatalf("unknown = %q, want empty", got)
	}

	r.SetHealth("c", true, nil)
	r.SetHealth("b", true, nil)
	if got := r.Status("b"); got != StatusDegraded {
		t.Fatalf("b with provider a not yet healthy = %q, want degraded", got)
	}

	r.SetHealth("a", true, nil)
	for _, n := range []string{"a", "b", "c"} {
		if got := r.Status(n); got != StatusReady {
			t.Fatalf("%s = %q, want ready", n, got)
		}
	}

	r.SetHealth("a", false, errors.New("boom"))
	want := map[string]Status{"a": StatusUnhealthy, "b": StatusDegraded, "c": StatusReady} // b is up, so c has what it needs
	for n, w := range want {
		if got := r.Status(n); got != w {
			t.Fatalf("%s = %q, want %q", n, got, w)
		}
	}

	r.SetHealth("a", true, nil)
	if got := r.Status("c"); got != StatusReady {
		t.Fatalf("c after recovery = %q, want ready", got)
	}
}

func TestDegradedWhenProviderNotAdded(t *testing.T) {
	r := New(chainGraph())
	r.Add(newEntry(t, "b", "/b", "tb", []string{"a.v1"}, nil, ""))
	r.SetHealth("b", true, nil)
	if got := r.Status("b"); got != StatusDegraded {
		t.Fatalf("got %q, want degraded", got)
	}
}

func TestManyProviders(t *testing.T) {
	g, err := graph.Resolve([]graph.Node{
		{Name: "catalog", Requires: []string{"catalog-source.v1"}},
		{Name: "fs", Provides: []string{"catalog-source.v1"}},
		{Name: "git", Provides: []string{"catalog-source.v1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := New(g)
	r.Add(newEntry(t, "catalog", "/catalog", "tc", []string{"catalog-source.v1"}, nil, ""))
	r.Add(newEntry(t, "fs", "", "tf", nil, []string{"catalog-source.v1"}, ""))

	if got, want := r.Providers("catalog-source.v1"), []string{"fs", "git"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Providers = %v, want %v", got, want)
	}
	if got := r.Providers("missing.v1"); len(got) != 0 {
		t.Fatalf("Providers(missing.v1) = %v, want none", got)
	}
	if !r.Provides("git", "catalog-source.v1") || r.Provides("catalog", "catalog-source.v1") {
		t.Fatal("Provides wrong")
	}
	if _, ok := r.Provider("catalog-source.v1"); ok || r.HasProvider("catalog-source.v1") {
		t.Fatal("a many-provider capability has no single provider")
	}

	r.SetHealth("catalog", true, nil)
	r.SetHealth("fs", true, nil)
	if got := r.Status("catalog"); got != StatusReady {
		t.Fatalf("catalog with one source of two = %q, want ready", got)
	}
	r.Add(newEntry(t, "git", "", "tg", nil, []string{"catalog-source.v1"}, ""))
	r.SetHealth("git", true, nil)
	if got := r.Status("catalog"); got != StatusReady {
		t.Fatalf("catalog with every source ready = %q, want ready", got)
	}
	r.SetHealth("fs", false, errors.New("boom"))
	r.SetHealth("git", false, errors.New("boom"))
	if got := r.Status("catalog"); got != StatusDegraded {
		t.Fatalf("catalog with every source down = %q, want degraded", got)
	}
}

func TestStoppedIsSticky(t *testing.T) {
	r := chainRegistry(t)
	r.SetHealth("a", true, nil)
	r.SetStopped("a")
	if got := r.Status("a"); got != StatusStopped {
		t.Fatalf("got %q, want stopped", got)
	}
	r.SetHealth("a", true, nil)
	r.SetHealth("a", false, errors.New("x"))
	if got := r.Status("a"); got != StatusStopped {
		t.Fatalf("after SetHealth got %q, want stopped", got)
	}
	r.SetHealth("b", true, nil)
	if got := r.Status("b"); got != StatusDegraded {
		t.Fatalf("b with stopped provider = %q, want degraded", got)
	}
}

func TestStatesOrderAndJSON(t *testing.T) {
	r := New(chainGraph())
	r.Add(newEntry(t, "c", "/c", "tc", []string{"b.v1"}, nil, ""))
	r.Add(newEntry(t, "a", "/a", "ta", nil, []string{"a.v1"}, ""))
	r.SetHealth("a", false, errors.New("down"))

	st := r.States()
	if len(st) != 2 || st[0].Name != "a" || st[1].Name != "c" {
		t.Fatalf("states = %+v", st)
	}
	a := st[0]
	if a.Mount != "/a" || a.Version != "1.2.3" || a.Status != StatusUnhealthy || a.LastError != "down" ||
		!reflect.DeepEqual(a.Provides, []string{"a.v1"}) {
		t.Fatalf("a = %+v", a)
	}

	if ab, err := json.Marshal(a); err != nil || strings.Contains(string(ab), "lastError") || strings.Contains(string(ab), "down") {
		t.Fatalf("an error detail must never be serialised: %v %s", err, ab)
	}

	b, err := json.Marshal(st[1])
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if m["name"] != "c" || m["status"] != "starting" || m["version"] != "1.2.3" || m["mount"] != "/c" {
		t.Fatalf("json = %s", b)
	}
	if _, ok := m["lastError"]; ok {
		t.Fatalf("lastError should be omitted: %s", b)
	}
	if p, ok := m["provides"].([]any); !ok || len(p) != 0 {
		t.Fatalf("provides should be []: %s", b)
	}
	if q, ok := m["requires"].([]any); !ok || len(q) != 1 {
		t.Fatalf("requires: %s", b)
	}

	r.SetHealth("a", true, nil)
	if got := r.States()[0].LastError; got != "" {
		t.Fatalf("lastError not cleared: %q", got)
	}
}

func TestPending(t *testing.T) {
	g := &graph.Graph{Order: []string{"a", "b", "c"}, Mounts: map[string]string{"/a": "a", "/b": "b", "/a/sub": "c"}}
	r := New(g)
	r.Add(newEntry(t, "a", "/a", "ta", nil, nil, ""))
	tests := []struct {
		path, want string
	}{
		{"/b", "/b"},
		{"/b/x", "/b"},
		{"/bx", ""},
		{"/a", ""}, // added
		{"/a/x", ""},
		{"/a/sub/x", "/a/sub"}, // pending, nested under an added mount
		{"/zzz", ""},
	}
	for _, tt := range tests {
		if got := r.Pending(tt.path); got != tt.want {
			t.Errorf("Pending(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}
	r.Add(newEntry(t, "b", "/b", "tb", nil, nil, ""))
	if got := r.Pending("/b"); got != "" {
		t.Errorf("Pending after Add = %q", got)
	}
}

func TestByMount(t *testing.T) {
	g := &graph.Graph{Order: []string{"root", "docs", "docsx"}}
	r := New(g)
	r.Add(newEntry(t, "docs", "/docs", "t1", nil, nil, ""))
	r.Add(newEntry(t, "docsx", "/docs/extra", "t2", nil, nil, ""))
	r.Add(newEntry(t, "root", "/", "t3", nil, nil, ""))
	r.Add(newEntry(t, "other", "/other", "t4", nil, nil, ""))

	tests := []struct {
		path, want string
	}{
		{"/docs", "docs"},
		{"/docs/", "docs"},
		{"/docs/page", "docs"},
		{"/docs/extra", "docsx"},
		{"/docs/extra/deep", "docsx"},
		{"/docs/extras", "docs"},
		{"/documents", ""},
		{"/other/x", "other"},
		{"/otherwise", ""},
	}
	// "/" mount is a catch-all only when it is a segment prefix; "/" + "/" prefix
	// means "//", so it matches just the exact path "/".
	for _, tt := range tests {
		e, ok := r.ByMount(tt.path)
		got := ""
		if ok {
			got = e.Name
		}
		if got != tt.want {
			t.Errorf("ByMount(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}
	if e, ok := r.ByMount("/"); !ok || e.Name != "root" {
		t.Errorf("ByMount(/) = %v %v", e, ok)
	}
}

func TestByTokenAndGetAndProvider(t *testing.T) {
	r := chainRegistry(t)
	if e, ok := r.ByToken("tb"); !ok || e.Name != "b" {
		t.Fatalf("ByToken(tb) = %v %v", e, ok)
	}
	for _, tok := range []string{"", "t", "tbb", "nope"} {
		if _, ok := r.ByToken(tok); ok {
			t.Errorf("ByToken(%q) matched", tok)
		}
	}
	if e, ok := r.Get("c"); !ok || e.Name != "c" {
		t.Fatal("Get(c)")
	}
	if _, ok := r.Get("zzz"); ok {
		t.Fatal("Get(zzz)")
	}
	if e, ok := r.Provider("b.v1"); !ok || e.Name != "b" {
		t.Fatalf("Provider(b.v1) = %v %v", e, ok)
	}
	if _, ok := r.Provider("missing.v1"); ok {
		t.Fatal("Provider(missing.v1)")
	}

	// A provider in the graph that was never added is not returned.
	r2 := New(chainGraph())
	if _, ok := r2.Provider("a.v1"); ok {
		t.Fatal("Provider for un-added plugin")
	}
	// Empty stored token never matches empty query.
	r2.Add(newEntry(t, "a", "/a", "", nil, nil, ""))
	if _, ok := r2.ByToken(""); ok {
		t.Fatal("empty token matched")
	}
}

// healthPlugin is an httptest plugin whose health can be flipped.
func healthPlugin(t *testing.T, healthy bool) (*httptest.Server, *atomic.Bool) {
	t.Helper()
	var flag atomic.Bool
	flag.Store(healthy)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/_kigumi/health" && flag.Load() {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	return srv, &flag
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

type callLog struct {
	mu    sync.Mutex
	names []string
}

func (c *callLog) add(n string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.names = append(c.names, n)
}

func (c *callLog) count(n string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := 0
	for _, x := range c.names {
		if x == n {
			k++
		}
	}
	return k
}

func TestMonitor(t *testing.T) {
	srvA, flagA := healthPlugin(t, true)
	srvB, flagB := healthPlugin(t, false)
	g := &graph.Graph{Order: []string{"a", "b"}, Providers: map[string]string{"a.v1": "a"}}
	r := New(g)
	r.Add(newEntry(t, "a", "/a", "ta", nil, []string{"a.v1"}, srvA.URL))
	r.Add(newEntry(t, "b", "/b", "tb", []string{"a.v1"}, nil, srvB.URL))

	var calls callLog
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Monitor(ctx, 20*time.Millisecond, Hooks{Resync: calls.add})
	}()
	t.Cleanup(func() { cancel(); <-done })

	waitFor(t, "a ready, b unhealthy", func() bool {
		return r.Status("a") == StatusReady && r.Status("b") == StatusUnhealthy
	})
	if n := calls.count("b"); n != 0 {
		t.Fatalf("onUnhealthy(b) called %d times before b was ever healthy", n)
	}
	if st := r.States()[1]; st.LastError == "" {
		t.Fatal("b lastError empty")
	}

	flagB.Store(true)
	waitFor(t, "b ready", func() bool { return r.Status("b") == StatusReady })

	flagB.Store(false)
	waitFor(t, "onUnhealthy(b)", func() bool { return calls.count("b") > 0 })
	if r.Status("b") != StatusUnhealthy {
		t.Fatalf("b = %q", r.Status("b"))
	}
	if n := calls.count("a"); n != 0 {
		t.Fatalf("onUnhealthy(a) = %d", n)
	}

	flagA.Store(false)
	flagB.Store(true)
	waitFor(t, "a unhealthy, b degraded", func() bool {
		return r.Status("a") == StatusUnhealthy && r.Status("b") == StatusDegraded
	})

	// Stopped entries are not polled.
	r.SetStopped("a")
	time.Sleep(50 * time.Millisecond) // a check already on its way may still count
	before := calls.count("a")
	flagA.Store(true)
	time.Sleep(100 * time.Millisecond) // negative check: nothing should change
	if r.Status("a") != StatusStopped || calls.count("a") != before {
		t.Fatalf("stopped entry changed: %q", r.Status("a"))
	}
}

func TestMonitorHealthyBeforeStartCountsAndNilCallback(t *testing.T) {
	srv, flag := healthPlugin(t, true)
	r := New(&graph.Graph{Order: []string{"a"}})
	r.Add(newEntry(t, "a", "/a", "ta", nil, nil, srv.URL))
	r.SetHealth("a", true, nil) // boot-time health result

	flag.Store(false)
	var calls callLog
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.Monitor(ctx, 20*time.Millisecond, Hooks{Resync: calls.add}) }()
	waitFor(t, "onUnhealthy(a)", func() bool { return calls.count("a") > 0 })
	cancel()
	<-done

	// nil callback must not panic.
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	go func() { defer close(done2); r.Monitor(ctx2, 20*time.Millisecond, Hooks{}) }()
	waitFor(t, "unhealthy", func() bool { return r.Status("a") == StatusUnhealthy })
	cancel2()
	<-done2
}

// A restarted plugin that comes up healthy at once is resynced once, on its
// first passing poll.
func TestMonitorResyncsRestarted(t *testing.T) {
	srv, _ := healthPlugin(t, true)
	r := New(&graph.Graph{Order: []string{"a"}})
	r.Add(newEntry(t, "a", "/a", "ta", nil, nil, srv.URL))
	r.SetHealth("a", true, nil)
	r.MarkRestarted("nope") // unknown names are ignored

	var calls callLog
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.Monitor(ctx, 20*time.Millisecond, Hooks{Resync: calls.add}) }()
	t.Cleanup(func() { cancel(); <-done })

	time.Sleep(80 * time.Millisecond) // negative check: healthy and not restarted
	if n := calls.count("a"); n != 0 {
		t.Fatalf("resync(a) = %d before a restart", n)
	}
	r.MarkRestarted("a")
	waitFor(t, "resync(a)", func() bool { return calls.count("a") > 0 })
	time.Sleep(80 * time.Millisecond)
	if n := calls.count("a"); n != 1 {
		t.Fatalf("resync(a) = %d, want once", n)
	}
}

// A plugin still at work on its config, such as a first load, is not sent
// it again, which would start the work over; one that lost it is.
func TestMonitorLeavesConfiguredAlone(t *testing.T) {
	var answer atomic.Pointer[string]
	set := func(status string) {
		s := `{"status":"loading","conditions":[{"type":"Configured","status":"` + status + `"}]}`
		answer.Store(&s)
	}
	set("True")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, *answer.Load())
	}))
	t.Cleanup(srv.Close)
	r := New(&graph.Graph{Order: []string{"a"}})
	r.Add(newEntry(t, "a", "/a", "ta", nil, nil, srv.URL))
	r.SetConfigured("a")

	var calls callLog
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.Monitor(ctx, 20*time.Millisecond, Hooks{Resync: calls.add}) }()
	t.Cleanup(func() { cancel(); <-done })

	waitFor(t, "a unhealthy", func() bool { return r.Status("a") == StatusUnhealthy })
	time.Sleep(100 * time.Millisecond) // negative check: several polls
	if n := calls.count("a"); n != 0 {
		t.Fatalf("resync = %d while the plugin works on its config", n)
	}
	// Restarted, it gets its config once, whatever it answers.
	r.MarkRestarted("a")
	waitFor(t, "resync after a restart", func() bool { return calls.count("a") == 1 })
	time.Sleep(100 * time.Millisecond)
	if n := calls.count("a"); n != 1 {
		t.Fatalf("resync = %d after a restart, want once", n)
	}
	set("False")
	waitFor(t, "resync of one without its config", func() bool { return calls.count("a") > 2 })
}

func TestNavEntry(t *testing.T) {
	order := 7
	ui := func(n *manifest.Nav) *manifest.Manifest {
		return &manifest.Manifest{UI: &manifest.UI{Entry: "/", Nav: n}}
	}
	own := &manifest.Nav{Label: "Docs", Icon: "book", Order: 20}
	for _, tc := range []struct {
		name string
		e    Entry
		want *manifest.Nav
	}{
		{"own", Entry{Manifest: ui(own)}, own},
		{"order", Entry{Manifest: ui(own), Nav: &config.Nav{Order: &order}}, &manifest.Nav{Label: "Docs", Icon: "book", Order: 7}},
		{"label and icon", Entry{Manifest: ui(own), Nav: &config.Nav{Label: "Runbooks", Icon: "file"}}, &manifest.Nav{Label: "Runbooks", Icon: "file", Order: 20}},
		{"hidden", Entry{Manifest: ui(own), Nav: &config.Nav{Hidden: true}}, nil},
		{"none of its own", Entry{Manifest: ui(nil)}, nil},
		{"one from config", Entry{Manifest: ui(nil), Nav: &config.Nav{Label: "Tools"}}, &manifest.Nav{Label: "Tools"}},
		{"no label", Entry{Manifest: ui(nil), Nav: &config.Nav{Order: &order}}, nil},
		{"no pages", Entry{Manifest: &manifest.Manifest{}, Nav: &config.Nav{Label: "X"}}, nil},
	} {
		got := tc.e.NavEntry()
		if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
	if own.Order != 20 {
		t.Error("the manifest's entry changed")
	}
}

// modePlugin answers health as mode says: 0 ready with a condition, 1 503
// (alive, not ready), 2 not at all (the connection drops, as a hung or
// dead plugin's).
func modePlugin(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var mode atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch mode.Load() {
		case 0:
			w.Write([]byte(`{"status":"ok","conditions":[{"type":"Synced","status":"True","reason":"Listed","message":"line\none"},{"type":"bad type","status":"True"},{"type":"Odd","status":"Maybe"},{"type":"Synced","status":"False"}]}`))
		case 1:
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"status":"waiting for sources","conditions":[{"type":"Synced","status":"False","reason":"Listing"}]}`))
		default:
			c, _, _ := w.(http.Hijacker).Hijack()
			c.Close()
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &mode
}

// A ready plugin that stops answering at all is ended after
// LivenessMisses polls, once, and counted when it starts again; one that
// answers not ready is alive and left alone. Status moves are told.
func TestMonitorLiveness(t *testing.T) {
	srv, mode := modePlugin(t)
	r := New(&graph.Graph{Order: []string{"a"}})
	r.Add(newEntry(t, "a", "/a", "ta", nil, nil, srv.URL))
	var kills, moves callLog
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Monitor(ctx, 20*time.Millisecond, Hooks{Kill: kills.add, Changed: func(n string, from, to Status) { moves.add(string(from) + ">" + string(to)) }})
	}()
	t.Cleanup(func() { cancel(); <-done })

	// Since is set when the tick that polled records the move, just after
	// the status turns.
	waitFor(t, "ready", func() bool { return r.Status("a") == StatusReady && !r.Details()[0].Since.IsZero() })
	d := r.Details()[0]
	if d.Message != "ok" || len(d.Conditions) != 1 || d.Conditions[0].Type != "Synced" || d.Conditions[0].Message != "line one" {
		t.Errorf("detail %+v", d)
	}
	mode.Store(1)
	waitFor(t, "unhealthy", func() bool { return r.Status("a") == StatusUnhealthy })
	time.Sleep(10 * 20 * time.Millisecond)
	if kills.count("a") != 0 {
		t.Fatal("a plugin answering not ready was killed")
	}
	if d := r.Details()[0]; d.Message != "waiting for sources" || len(d.Conditions) != 1 || d.Conditions[0].Status != "False" {
		t.Errorf("not ready detail %+v", d)
	}
	mode.Store(0)
	waitFor(t, "ready again", func() bool { return r.Status("a") == StatusReady })
	mode.Store(2)
	waitFor(t, "killed", func() bool { return kills.count("a") == 1 })
	time.Sleep(10 * 20 * time.Millisecond)
	if n := kills.count("a"); n != 1 {
		t.Fatalf("killed %d times before it started again", n)
	}
	r.MarkRestarted("a")
	mode.Store(0)
	waitFor(t, "back", func() bool { return r.Status("a") == StatusReady })
	if d := r.Details()[0]; d.Restarts != 1 || d.LivenessRestarts != 1 || d.LastRestartReason != "LivenessFailed" || d.LastRestart.IsZero() {
		t.Errorf("restart detail %+v", d)
	}
	r.MarkRestarted("a") // ended by itself
	r.MarkRestarted("a")
	r.MarkRequested("a") // an admin asked: Requested, once
	r.MarkRestarted("a")
	if d := r.Details()[0]; d.LastRestartReason != "Requested" {
		t.Errorf("asked-for restart is %q", d.LastRestartReason)
	}
	r.MarkRestarted("a")
	by := map[string]int{}
	r.RestartsByReason(func(plugin, reason string, n int) { by[plugin+"/"+reason] = n })
	if len(by) != 3 || by["a/LivenessFailed"] != 1 || by["a/Exited"] != 3 || by["a/Requested"] != 1 {
		t.Errorf("restarts by reason %v", by)
	}
	moves.mu.Lock()
	got := strings.Join(moves.names, ",")
	moves.mu.Unlock()
	if got != ">ready,ready>unhealthy,unhealthy>ready,ready>unhealthy,unhealthy>ready" {
		t.Errorf("moves %s", got)
	}
}

// A slow resync holds back no poll, its plugin's or another's, runs once
// at a time per plugin, and a plugin that does not answer gets none: it
// cannot take its config, and the liveness check deals with it.
func TestMonitorResyncInBackground(t *testing.T) {
	srvA, modeA := modePlugin(t)
	srvB, flagB := healthPlugin(t, true)
	r := New(&graph.Graph{Order: []string{"a", "b"}})
	r.Add(newEntry(t, "a", "/a", "ta", nil, nil, srvA.URL))
	r.Add(newEntry(t, "b", "/b", "tb", nil, nil, srvB.URL))
	var calls callLog
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Monitor(ctx, 20*time.Millisecond, Hooks{Resync: func(n string) { calls.add(n); <-release }, Kill: func(string) {}})
	}()
	t.Cleanup(func() { close(release); cancel(); <-done })

	waitFor(t, "both ready", func() bool { return r.Status("a") == StatusReady && r.Status("b") == StatusReady })
	modeA.Store(1) // answers 503: resynced, and the resync hangs
	waitFor(t, "a resynced", func() bool { return calls.count("a") == 1 })
	flagB.Store(false)
	waitFor(t, "b seen unhealthy while a's resync hangs", func() bool { return r.Status("b") == StatusUnhealthy })
	time.Sleep(10 * 20 * time.Millisecond)
	if n := calls.count("a"); n != 1 {
		t.Fatalf("resync(a) = %d while one is in flight", n)
	}
	if n := calls.count("b"); n != 1 {
		t.Fatalf("resync(b) = %d", n)
	}
	modeA.Store(0)
	waitFor(t, "a ready", func() bool { return r.Status("a") == StatusReady })
	modeA.Store(2) // does not answer
	waitFor(t, "a unhealthy", func() bool { return r.Status("a") == StatusUnhealthy })
	release <- struct{}{} // a's first resync ends
	time.Sleep(10 * 20 * time.Millisecond)
	if n := calls.count("a"); n != 1 {
		t.Fatalf("resync(a) = %d for a plugin that does not answer", n)
	}
}

// A plugin that hangs before it was ever ready since it started is ended
// too, after StartupMisses polls rather than LivenessMisses, as a slow
// start is not a hang.
func TestMonitorStartupLiveness(t *testing.T) {
	srv, mode := modePlugin(t)
	mode.Store(2)
	r := New(&graph.Graph{Order: []string{"a"}})
	r.Add(newEntry(t, "a", "/a", "ta", nil, nil, srv.URL))
	var kills callLog
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Monitor(ctx, 20*time.Millisecond, Hooks{Kill: kills.add, Changed: func(string, Status, Status) {}})
	}()
	t.Cleanup(func() { cancel(); <-done })
	time.Sleep(LivenessMisses * 3 * 20 * time.Millisecond)
	if kills.count("a") != 0 {
		t.Fatal("a starting plugin was ended after LivenessMisses polls")
	}
	waitFor(t, "ended after StartupMisses", func() bool { return kills.count("a") == 1 })
}

// A plugin whose process ended is starting from then, with why, and the
// move is told at once rather than at the next poll, which a restart
// quicker than the poll would pass unseen; the next poll that finds it
// ready makes it ready again, since then.
func TestMarkExited(t *testing.T) {
	r := New(&graph.Graph{Order: []string{"a"}})
	r.Add(newEntry(t, "a", "/a", "ta", nil, nil, "http://127.0.0.1:1"))
	var moves callLog
	changed := func(n string, from, to Status) { moves.add(string(from) + ">" + string(to)) }
	r.SetHealth("a", true, nil) // a poll found it ready
	r.transitions(changed)
	readySince := r.Details()[0].Since
	time.Sleep(time.Millisecond)

	r.MarkRequested("a")
	r.MarkExited("a", changed)
	d := r.Details()[0]
	if d.Status != StatusStarting || d.Message != "restarting, as asked" || len(d.Conditions) != 0 || !d.Since.After(readySince) {
		t.Errorf("after exit %+v", d)
	}
	moves.mu.Lock()
	got := strings.Join(moves.names, ",")
	moves.mu.Unlock()
	if got != ">ready,ready>starting" {
		t.Errorf("moves %s", got)
	}
	r.MarkRestarted("a")
	r.MarkExited("a", changed) // a crash: no move, it is starting already
	if d := r.Details()[0]; d.Message != "restarting: it exited" {
		t.Errorf("crash message %q", d.Message)
	}
	startingSince := r.Details()[0].Since
	time.Sleep(time.Millisecond)
	r.SetProbe("a", plugin.Probe{Answered: true, Ready: true, Status: "ok"})
	r.transitions(changed)
	if d := r.Details()[0]; d.Status != StatusReady || d.Message != "ok" || !d.Since.After(startingSince) {
		t.Errorf("ready again %+v", d)
	}
	r.SetStopped("a")
	r.MarkExited("a", changed)
	if r.Status("a") != StatusStopped {
		t.Error("a stopped plugin is starting again")
	}
}

// Plugins read "nobody provides permission.v1" as permissions being off, so
// a trust-root plugin core cannot start must count as installed.
func TestUndecidedCapabilities(t *testing.T) {
	g, _ := graph.Build(nil)
	r := New(g)
	r.Expect("perm", "", true, nil)
	r.Expect("diagrams", "", false, nil)
	for _, c := range plugin.TrustRootCapabilities {
		if !r.HasProvider(c) || !r.Undecided(c) {
			t.Errorf("%s counts as not installed while a trust-root plugin is unknown", c)
		}
	}
	if r.HasProvider("notify.v1") {
		t.Error("notify.v1 counts as installed: no plugin is known to provide it")
	}
	if r.AllKnown() || r.Known("perm") || !r.Known("nobody") {
		t.Error("Known is wrong")
	}

	// Until every plugin had a try, one that kigumi.yml does not confirm
	// counts too; then only trustRoot does.
	early := New(g)
	early.Expect("perm", "", false, nil)
	if !early.HasProvider("permission.v1") {
		t.Error("permissions count as off while an unknown plugin is starting")
	}
	early.Settle()
	if early.HasProvider("permission.v1") {
		t.Error("a plugin kigumi.yml does not trust holds permission.v1 for good")
	}
	r.Settle()

	// Known, but refused, so not in the graph: only what it provides.
	r.SetKnown("perm", "/perm", []string{"permission.v1"})
	if !r.HasProvider("permission.v1") || r.HasProvider("catalog.v1") {
		t.Error("a refused plugin's own capabilities, and only those, count as installed")
	}
	if _, ok := r.Provider("permission.v1"); ok {
		t.Error("a refused plugin was called")
	}
	if got := r.Pending("/perm/x"); got != "/perm" {
		t.Errorf("Pending = %q, want /perm", got)
	}

	// Without the flag, its manifest file's guess still counts.
	r2 := New(g)
	r2.Expect("perm", "", false, []string{"permission.v1"})
	if !r2.HasProvider("permission.v1") {
		t.Error("a guessed provider counts as not installed")
	}
	r3 := New(g)
	r3.Require("permission.v1")
	if !r3.HasProvider("permission.v1") {
		t.Error("a required capability counts as not installed")
	}
}

func TestProblemsAndDependencies(t *testing.T) {
	g, _ := graph.Build([]graph.Node{
		{Name: "a", Provides: []string{"a.v1"}, Requires: []string{"b.v1"}},
		{Name: "b", Provides: []string{"b.v1"}, Requires: []string{"a.v1", "gone.v1"}},
	})
	r := New(g)
	for _, n := range []string{"a", "b", "broken"} {
		r.Expect(n, "", false, nil)
	}
	r.Add(newEntry(t, "a", "/a", "ta", []string{"b.v1"}, []string{"a.v1"}, ""))
	r.Add(newEntry(t, "b", "/b", "tb", []string{"a.v1", "gone.v1"}, []string{"b.v1"}, ""))
	r.SetHealth("a", true, nil)
	r.SetHealth("b", true, nil)
	if a, b := r.Status("a"), r.Status("b"); a != StatusReady || b != StatusDegraded {
		t.Errorf("in a cycle a = %q, b = %q, want ready and degraded", a, b)
	}
	if got := r.Status("broken"); got != StatusStarting {
		t.Errorf("broken = %q before anything is known, want starting", got)
	}
	p := Problem{Reason: "StartFailed", Message: "its program is missing"}
	if !r.SetProblem("broken", p) || r.SetProblem("broken", p) {
		t.Error("SetProblem must report only news")
	}
	ds := r.Details()
	if len(ds) != 3 || ds[2].Name != "broken" || ds[2].Status != StatusUnhealthy || len(ds[2].Conditions) != 1 ||
		ds[2].Conditions[0].Type != ConditionStarted || ds[2].Conditions[0].Reason != "StartFailed" {
		t.Errorf("details = %+v", ds)
	}
	for _, d := range ds {
		if d.Name == "b" && (len(d.Conditions) != 1 || d.Conditions[0].Type != ConditionDependencies || d.Conditions[0].Message != "no plugin provides gone.v1") {
			t.Errorf("b's conditions = %+v", d.Conditions)
		}
	}
	r.ClearProblem("broken")
	if got := r.Status("broken"); got != StatusStarting {
		t.Errorf("broken = %q after its problem went, want starting", got)
	}
	empty, _ := graph.Build(nil)
	r.SetGraph(empty)
	if _, ok := r.Get("a"); ok {
		t.Error("an entry outlived its plugin's place in the graph")
	}
}

// A capability's change is told once each time other plugins serve it.
func TestCapabilityChanges(t *testing.T) {
	g, err := graph.Resolve([]graph.Node{{Name: "a", Provides: []string{"picker.v1"}}, {Name: "b", Provides: []string{"picker.v1"}}})
	if err != nil {
		t.Fatal(err)
	}
	r := New(g)
	var got []string
	tick := func(want ...string) {
		t.Helper()
		got = nil
		r.capabilityChanges(func(c string, ps []string) { got = append(got, c+"="+strings.Join(ps, ",")) })
		if !slices.Equal(got, want) {
			t.Errorf("told %v, want %v", got, want)
		}
	}
	tick()
	r.Add(&Entry{Name: "a"})
	r.Add(&Entry{Name: "b"})
	tick()
	r.SetHealth("a", true, nil)
	tick("picker.v1=a")
	r.SetHealth("b", true, nil)
	tick("picker.v1=a,b")
	tick()
	r.SetHealth("a", false, nil)
	tick("picker.v1=b")
	r.Drain("b")
	tick("picker.v1=")
}

// Only the root cause alerts: a plugin whose provider is down waits for it
// (Info) and names it, one nobody serves has a problem of its own.
func TestDependenciesSeverity(t *testing.T) {
	g, err := graph.Resolve([]graph.Node{{Name: "a", Provides: []string{"catalog.v1"}}, {Name: "b", Requires: []string{"catalog.v1"}}})
	if err != nil {
		t.Fatal(err)
	}
	dep := func(r *Registry) plugin.Condition {
		t.Helper()
		for _, d := range r.Details() {
			for _, c := range d.Conditions {
				if d.Name == "b" && c.Type == "Dependencies" {
					return c
				}
			}
		}
		t.Fatal("no Dependencies condition")
		return plugin.Condition{}
	}
	r := New(g)
	r.Add(&Entry{Name: "a"})
	r.Add(&Entry{Name: "b", Requires: []string{"catalog.v1"}, Manifest: &manifest.Manifest{WhenDown: map[string]string{"catalog.v1": "stale"}}})
	r.SetHealth("b", true, nil)
	r.SetHealth("a", false, nil)
	if c := dep(r); c.Reason != "ProviderUnavailable" || c.Severity != plugin.SeverityInfo || !strings.Contains(c.Message, "a is ") || !strings.HasSuffix(c.Message, "The plugin goes on with the data it last read") {
		t.Errorf("provider down: %+v", c)
	}
	g, err = graph.Resolve([]graph.Node{{Name: "b"}})
	if err != nil {
		t.Fatal(err)
	}
	r = New(g)
	r.Add(&Entry{Name: "b", Requires: []string{"catalog.v1"}})
	r.SetHealth("b", true, nil)
	if c := dep(r); c.Reason != "ProviderNotInstalled" || c.Severity != plugin.SeverityWarning {
		t.Errorf("no provider: %+v", c)
	}
}
