package core

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// TestPluginReplicas: replicas of a plugin that runs elsewhere each get their
// config, and an upgrade goes one at a time: a version that can stand in
// works beside the old one, another waits until the old one is gone.
func TestPluginReplicas(t *testing.T) {
	old := manifestYAML("app", []string{"app.v1"}, nil, "")
	version := func(v string, provides []string) string {
		return strings.Replace(manifestYAML("app", provides, nil, ""), "version: 1.0.0", "version: "+v, 1)
	}
	fakes := []*fakePlugin{newFake(t, old, nil), newFake(t, old, nil), newFake(t, version("1.1.0", []string{"app.v1", "more.v1"}), nil), newFake(t, version("2.0.0", []string{"other.v1"}), nil)}
	port := "0"
	for i, f := range fakes {
		ip := fmt.Sprintf("127.0.0.%d", i+1)
		ln, err := net.Listen("tcp", net.JoinHostPort(ip, port))
		if err != nil {
			t.Skipf("no %s here: %v", ip, err)
		}
		_, port, _ = net.SplitHostPort(ln.Addr().String())
		h := f.Config.Handler
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/_kigumi/health" {
				code := http.StatusOK
				if !f.healthy.Load() {
					code = http.StatusServiceUnavailable
				}
				w.WriteHeader(code)
				fmt.Fprintf(w, `{"status":"ok","replica":{"id":"id%d","name":"r%d"}}`, i, i)
				return
			}
			h.ServeHTTP(w, r)
		}))
		srv.Listener.Close()
		srv.Listener = ln
		srv.Start()
		t.Cleanup(srv.Close)
	}
	var there atomic.Pointer[[]netip.Addr]
	set := func(is ...int) {
		var out []netip.Addr
		for _, i := range is {
			out = append(out, netip.AddrFrom4([4]byte{127, 0, 0, byte(i + 1)}))
		}
		there.Store(&out)
	}
	set(0, 1)
	c := newCore(t, parseConfig(t, t.TempDir(), guestPlugins(t)+external("app", "http://app.example:"+port, "    config: {x: 1}\n")))
	c.lookup = func(context.Context, string) ([]netip.Addr, error) { return *there.Load(), nil }
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	state := func() string {
		for _, d := range c.reg.Details() {
			if d.Name == "app" {
				var out []string
				for _, v := range d.Replicas {
					out = append(out, strings.TrimSpace(v.Name+" "+v.Version+" "+v.State+" "+v.Reason))
				}
				return string(d.Status) + " " + d.Version + ": " + strings.Join(out, ", ")
			}
		}
		return ""
	}
	want := func(what, s string) {
		t.Helper()
		for end := time.Now().Add(15 * time.Second); state() != s; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: %s\nwant %s", what, state(), s)
			}
		}
	}
	want("start", "ready 1.0.0: r0 1.0.0 ready, r1 1.0.0 ready")
	if a, b := fakes[0].config.Load(), fakes[1].config.Load(); a == nil || b == nil || *a != *b || !strings.Contains(*a, `"x":1`) {
		t.Errorf("configs %v, %v", a, b)
	}
	set(1, 2)
	want("a version that stands in", "ready 1.0.0: r1 1.0.0 ready, r2 1.1.0 ready")
	set(2)
	want("it goes on alone", "ready 1.1.0: r2 1.1.0 ready")
	if !c.reg.Provides("app", "more.v1") {
		t.Error("what the new version adds is not used")
	}
	set(2, 3)
	want("one that can't", "ready 1.1.0: r2 1.1.0 ready, r3 2.0.0 waiting "+plugin.HeldVersion)
	set(3)
	want("it takes over", "ready 2.0.0: r3 2.0.0 ready")
	if c.reg.Provides("app", "app.v1") || !c.reg.Provides("app", "other.v1") {
		t.Error("the plugin still counts as the old version")
	}
	if c.reg.Status("app") != registry.StatusReady {
		t.Error(state())
	}
}

func TestStandsIn(t *testing.T) {
	old := manifest.Manifest{Version: "1", Provides: []string{"a.v1"}, Requires: []string{"r.v1"}, Mount: "/a"}
	for _, c := range []struct {
		name string
		edit func(*manifest.Manifest)
		want bool
	}{
		{"version", func(m *manifest.Manifest) { m.Version = "2" }, true},
		{"offers more", func(m *manifest.Manifest) { m.Provides = []string{"b.v1", "a.v1"} }, true},
		{"offers less", func(m *manifest.Manifest) { m.Provides = nil }, false},
		{"needs less", func(m *manifest.Manifest) { m.Requires = nil }, true},
		{"needs more", func(m *manifest.Manifest) { m.Requires = []string{"r.v1", "s.v1"} }, false},
		{"another path", func(m *manifest.Manifest) { m.Mount = "/b" }, false},
	} {
		m := old
		c.edit(&m)
		if got := standsIn(&old, &m); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}
