package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// chainSetup builds plugins "a" and "b", each providing picker.v1 and
// using its other providers, and "cat", providing catalog.v1, which a and
// b may call. A plugin answers a call by making the call its next names,
// as core calls it, with the identity it got, and answering what core
// answered; with no next call, 200. Tokens are "tok-<name>".
type chainRig struct {
	h      http.Handler
	signer *identity.Signer

	mu   sync.Mutex
	next map[string]string // plugin -> path it calls next
	got  map[string]int    // plugin -> what core answered its call
	ids  map[string]string // plugin -> the last identity it got
}

func chainSetup(t *testing.T) *chainRig {
	t.Helper()
	const cal = "picker.v1"
	nodes := []graph.Node{
		{Name: "a", Provides: []string{cal}, Optional: []string{cal, "catalog.v1"}},
		{Name: "b", Provides: []string{cal}, Optional: []string{cal, "catalog.v1"}},
		{Name: "cat", Provides: []string{"catalog.v1"}},
	}
	g, err := graph.Resolve(nodes)
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	c := &chainRig{next: map[string]string{}, got: map[string]int{}, ids: map[string]string{}}
	for _, n := range nodes {
		name := n.Name
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c.mu.Lock()
			next := c.next[name]
			c.ids[name] = r.Header.Get("X-Kigumi-Identity")
			c.mu.Unlock()
			if next == "" {
				w.WriteHeader(http.StatusOK)
				return
			}
			rec := do(c.h, "GET", next, map[string]string{"Authorization": "Bearer tok-" + name, "X-Kigumi-Identity": r.Header.Get("X-Kigumi-Identity")})
			c.mu.Lock()
			c.got[name] = rec.Code
			c.mu.Unlock()
			w.Header().Set("Content-Type", rec.Header().Get("Content-Type"))
			w.WriteHeader(rec.Code)
			w.Write(rec.Body.Bytes())
		}))
		t.Cleanup(srv.Close)
		cl, err := plugin.NewURLClient(name, srv.URL, "tok-"+name)
		if err != nil {
			t.Fatal(err)
		}
		reg.Add(&registry.Entry{Name: name, Client: cl, Token: "tok-" + name, Requires: n.Requires, Optional: n.Optional})
		reg.SetHealth(name, true, nil)
	}
	c.signer, err = identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	c.h = New(Options{Registry: reg, Signer: c.signer, Auth: withGuest(nil, true)})
	return c
}

// call has plugin from call path as alice, with the identity core signed
// for it.
func (c *chainRig) call(t *testing.T, from, path string) *httptest.ResponseRecorder {
	t.Helper()
	tok, err := c.signer.Sign(identity.Identity{Subject: "user:default/alice"}, from, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return do(c.h, "GET", path, map[string]string{"Authorization": "Bearer tok-" + from, "X-Kigumi-Identity": tok})
}

func TestCallChainLoop(t *testing.T) {
	c := chainSetup(t)
	// a asks b; b, answering, asks a: the same capability again.
	c.next["b"] = "/_kigumi/cap/picker.v1@a/pickers"
	c.next["a"] = "/_kigumi/cap/picker.v1@b/pickers"
	rec := c.call(t, "a", "/_kigumi/cap/picker.v1@b/pickers")
	if c.got["b"] != http.StatusLoopDetected || rec.Code != http.StatusLoopDetected || errCode(t, rec) != "capability_loop" {
		t.Fatalf("b got %d; a got %d %s", c.got["b"], rec.Code, rec.Body)
	}
	if _, called := c.got["a"]; called {
		t.Error("a was asked again")
	}
	var e struct{ Error struct{ Message string } }
	if json.Unmarshal(rec.Body.Bytes(), &e); !strings.HasSuffix(e.Error.Message, ": picker.v1 -> picker.v1") {
		t.Errorf("message %q, want the trail", e.Error.Message)
	}
	// Once a's call is answered, the identity b got leaves its chain: b
	// may use it to call again, such as from work it goes on with.
	c.next["a"] = ""
	rec = do(c.h, "GET", "/_kigumi/cap/picker.v1@a/pickers", map[string]string{"Authorization": "Bearer tok-b", "X-Kigumi-Identity": c.ids["b"]})
	if rec.Code != 200 {
		t.Errorf("b's identity after the call: %d %s", rec.Code, rec.Body)
	}
}

func TestCallChainOther(t *testing.T) {
	c := chainSetup(t)
	// b, answering a, asks the catalog: another capability, allowed.
	c.next["b"] = "/_kigumi/cap/catalog.v1/entities"
	if rec := c.call(t, "a", "/_kigumi/cap/picker.v1@b/pickers"); rec.Code != 200 || c.got["b"] != 200 {
		t.Fatalf("b got %d; a got %d %s", c.got["b"], rec.Code, rec.Body)
	}
	// A call made after the first ended starts a chain of its own: the
	// identity's chain ends with its call.
	c.next["b"] = ""
	tok, _ := c.signer.Sign(identity.Identity{Subject: "user:default/alice"}, "a", time.Now())
	hdr := map[string]string{"Authorization": "Bearer tok-a", "X-Kigumi-Identity": tok}
	for range 2 {
		if rec := do(c.h, "GET", "/_kigumi/cap/picker.v1@b/pickers", hdr); rec.Code != 200 {
			t.Fatalf("again: %d %s", rec.Code, rec.Body)
		}
	}
	// A plugin's own call is made as the plugin, and carries a chain as a
	// user's does.
	c.next["b"] = "/_kigumi/cap/picker.v1@a/pickers"
	if rec := do(c.h, "GET", "/_kigumi/cap/picker.v1@b/pickers", map[string]string{"Authorization": "Bearer tok-a"}); rec.Code != 508 || errCode(t, rec) != "capability_loop" {
		t.Fatalf("plugin's own call: %d %s", rec.Code, rec.Body)
	}
}

func TestCallChainBrowserRoot(t *testing.T) {
	c := chainSetup(t)
	// A browser's call to b starts the chain: b, answering, may not ask
	// the same capability.
	c.next["b"] = "/_kigumi/cap/picker.v1@a/pickers"
	rec := do(c.h, "GET", "/api/_cap/picker.v1@b/pickers", nil)
	if c.got["b"] != http.StatusLoopDetected || rec.Code != http.StatusLoopDetected {
		t.Fatalf("b got %d; the browser %d %s", c.got["b"], rec.Code, rec.Body)
	}
	c.next["b"] = "/_kigumi/cap/catalog.v1/entities"
	if rec := do(c.h, "GET", "/api/_cap/picker.v1@b/pickers", nil); rec.Code != 200 {
		t.Fatalf("another capability: %d %s", rec.Code, rec.Body)
	}
}

func TestExtendChain(t *testing.T) {
	var parent []string
	for i := range maxCallDepth {
		parent = append(parent, fmt.Sprintf("c%d.v1", i))
	}
	rec := httptest.NewRecorder()
	if _, ok := extendChain(rec, parent, "x.v1"); ok || rec.Code != http.StatusLoopDetected || errCode(t, rec) != "call_too_deep" {
		t.Errorf("%d deep: ok %v, %d %s", len(parent), ok, rec.Code, rec.Body)
	}
	got, ok := extendChain(httptest.NewRecorder(), parent[:maxCallDepth-1], "x.v1")
	if !ok || !slices.Equal(got, append(slices.Clone(parent[:maxCallDepth-1]), "x.v1")) {
		t.Errorf("%d deep: %v %v", maxCallDepth-1, got, ok)
	}
	// The parent is not changed.
	p := make([]string, 1, 4)
	p[0] = "a.v1"
	one, _ := extendChain(httptest.NewRecorder(), p, "b.v1")
	two, _ := extendChain(httptest.NewRecorder(), p, "c.v1")
	if one[1] != "b.v1" || two[1] != "c.v1" {
		t.Errorf("chains share their parent: %v %v", one, two)
	}
}

func TestSelfCall(t *testing.T) {
	c := chainSetup(t)
	rec := c.call(t, "a", "/_kigumi/cap/picker.v1@a/pickers")
	if rec.Code != 400 || errCode(t, rec) != "self_call" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestProvidersLeaveOutCaller(t *testing.T) {
	c := chainSetup(t)
	rec := do(c.h, "GET", "/_kigumi/providers/picker.v1", map[string]string{"Authorization": "Bearer tok-a"})
	var b struct{ Items []struct{ Name string } }
	json.Unmarshal(rec.Body.Bytes(), &b)
	if rec.Code != 200 || len(b.Items) != 1 || b.Items[0].Name != "b" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
