package core

import (
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

func TestNamedPickers(t *testing.T) {
	plugins := func(provides map[string][]string) (map[string]*booted, *graph.Graph) {
		byName := map[string]*booted{}
		var nodes []graph.Node
		for name, p := range provides {
			byName[name] = &booted{m: &manifest.Manifest{Name: name, Provides: p}}
			nodes = append(nodes, graph.Node{Name: name, Provides: p, Mount: "/" + name})
		}
		g, err := graph.Resolve(nodes)
		if err != nil {
			t.Fatal(err)
		}
		return byName, g
	}

	byName, g := plugins(map[string][]string{"cat": {"catalog.v1", "picker.v1"}, "gh": {"picker.v1"}})
	got, err := namedPickers(map[string]config.Picker{"user": {Source: "gh/people"}}, byName, g)
	if err != nil {
		t.Fatal(err)
	}
	if got["user"].Source != "gh/people" || got["group"].Source != "cat/entity" || got["group"].Params["kind"][0] != "Group" ||
		got["serviceaccount"].Source != "cat/entity" || got["serviceaccount"].Params["kind"][0] != "ServiceAccount" {
		t.Errorf("defaults under a set user: %+v", got)
	}

	byName, g = plugins(map[string][]string{"cat": {"catalog.v1"}})
	if got, err := namedPickers(nil, byName, g); err != nil || len(got) != 0 {
		t.Errorf("a catalog without picker.v1 has no defaults: %v %v", got, err)
	}
	if _, err := namedPickers(map[string]config.Picker{"user": {Source: "cat/entity"}}, byName, g); err == nil || !strings.Contains(err.Error(), "pickers.user: plugin cat does not provide picker.v1") {
		t.Errorf("err %v", err)
	}
}
