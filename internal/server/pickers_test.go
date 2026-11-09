package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

func TestNamedPickers(t *testing.T) {
	nodes := []graph.Node{
		{Name: "cat", Provides: []string{"picker.v1"}, Mount: "/cat"},
		{Name: "gh", Provides: []string{"picker.v1"}, Mount: "/gh"},
		{Name: "down", Provides: []string{"picker.v1"}, Mount: "/down"},
		{Name: "perm", Provides: []string{"permission.v1"}, Mount: "/perm"},
	}
	g, err := graph.Resolve(nodes)
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	fake := &fakePerm{deny: map[string]bool{"plugin:gh": true}}
	var listed atomic.Int32
	listing := func(body string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != pickerListPath {
				http.NotFound(w, r)
				return
			}
			listed.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(body))
		})
	}
	handlers := map[string]http.Handler{
		"cat":  listing(`{"items":[{"id":"entity","label":"Entity","params":[{"name":"kind","multiple":true},{"name":"owner"}]}]}`),
		"gh":   listing(`{"items":[{"id":"repos","label":"Repositories","params":[]}]}`),
		"down": listing(`{"items":[]}`),
		"perm": fake,
	}
	for _, n := range nodes {
		srv := httptest.NewServer(handlers[n.Name])
		t.Cleanup(srv.Close)
		c, err := plugin.NewURLClient(n.Name, srv.URL, "tok-"+n.Name)
		if err != nil {
			t.Fatal(err)
		}
		reg.Add(&registry.Entry{Name: n.Name, Mount: n.Mount, Client: c, Token: "tok-" + n.Name})
		reg.SetHealth(n.Name, n.Name != "down", nil)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	vals := func(v ...string) map[string]config.PickerValues { return map[string]config.PickerValues{"kind": v} }
	pickers := map[string]config.Picker{
		"user":  {Source: "cat/entity", Params: vals("User")},
		"owner": {Source: "cat/entity", Params: vals("User", "Group")},
		"teams": {Source: "cat/entity", Params: map[string]config.PickerValues{"owner": {"a", "b"}}}, // owner takes one
		"typo":  {Source: "cat/entiti"},
		"color": {Source: "cat/entity", Params: map[string]config.PickerValues{"color": {"red"}}},
		"repo":  {Source: "gh/repos"},   // gh may not be accessed
		"later": {Source: "down/thing"}, // cannot be checked yet
	}
	h := New(Options{Registry: reg, Signer: signer, Auth: staticAuth{&identity.Identity{Subject: "user:default/alice"}},
		Permissions: NewPermissionChecker(reg, signer), Pickers: pickers})

	get := func() []namedPicker {
		t.Helper()
		rec := do(h, "GET", pickersPath, nil)
		var out struct{ Items []namedPicker }
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
		return out.Items
	}
	items := get()
	var names []string
	for _, p := range items {
		names = append(names, p.Name)
	}
	if got := len(names); got != 3 || names[0] != "later" || names[1] != "owner" || names[2] != "user" {
		t.Fatalf("names %v", names)
	}
	if p := items[1]; p.Source != "cat/entity" || len(p.Params["kind"]) != 2 || p.Params["kind"][1] != "Group" {
		t.Errorf("owner %+v", p)
	}
	n := listed.Load()
	get()
	if listed.Load() != n {
		t.Errorf("listings fetched again within %v", pickerListTTL)
	}
}

func TestPickerProblem(t *testing.T) {
	l := pickerListing{"entity": {"kind": true, "owner": false}}
	for _, c := range []struct {
		p    config.Picker
		want string
	}{
		{config.Picker{Source: "c/entity", Params: map[string]config.PickerValues{"kind": {"A", "B"}, "owner": {"x"}}}, ""},
		{config.Picker{Source: "c/repos"}, "the plugin has no picker repos"},
		{config.Picker{Source: "c/entity", Params: map[string]config.PickerValues{"tag": {"x"}}}, "picker entity takes no parameter tag"},
		{config.Picker{Source: "c/entity", Params: map[string]config.PickerValues{"owner": {"x", "y"}}}, "picker entity takes one value for owner"},
	} {
		if got := pickerProblem(c.p, l); got != c.want {
			t.Errorf("%+v: %q, want %q", c.p, got, c.want)
		}
	}
}
