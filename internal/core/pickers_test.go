package core

import (
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

func TestNamedPickers(t *testing.T) {
	plugins := func(provides map[string][]string) (map[string]*manifest.Manifest, *registry.Registry) {
		byName := map[string]*manifest.Manifest{}
		var nodes []graph.Node
		for name, p := range provides {
			byName[name] = &manifest.Manifest{Name: name, Provides: p}
			nodes = append(nodes, graph.Node{Name: name, Provides: p, Mount: "/" + name})
		}
		g, err := graph.Resolve(nodes)
		if err != nil {
			t.Fatal(err)
		}
		reg := registry.New(g)
		for name, m := range byName {
			reg.Add(&registry.Entry{Name: name, Manifest: m})
		}
		return byName, reg
	}

	set := map[string]config.Picker{"user": {Source: "gh/people"}}
	_, reg := plugins(map[string][]string{"cat": {"catalog.v1", "picker.v1"}, "gh": {"picker.v1"}})
	got := namedPickers(set, reg)
	if got["user"].Source != "gh/people" || got["group"].Source != "cat/entity" || got["group"].Params["kind"][0] != "Group" ||
		got["serviceaccount"].Source != "cat/entity" || got["serviceaccount"].Params["kind"][0] != "ServiceAccount" {
		t.Errorf("defaults under a set user: %+v", got)
	}
	if len(set) != 1 {
		t.Error("the defaults went into kigumi.yml's pickers")
	}

	byName, reg := plugins(map[string][]string{"cat": {"catalog.v1"}})
	if got := namedPickers(nil, reg); len(got) != 0 {
		t.Errorf("a catalog without picker.v1 has no defaults: %v", got)
	}
	errs := pickerProblems(map[string]config.Picker{"user": {Source: "cat/entity"}, "team": {Source: "not-running/x"}}, byName)
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "pickers.user: plugin cat does not provide picker.v1") {
		t.Errorf("problems %v", errs)
	}
}

// What plugins[].nav sets must be there: pages, a label, and a badge that is
// none or a global one a configured plugin declares.
func TestNavProblems(t *testing.T) {
	byName := map[string]*manifest.Manifest{
		"notes": {Name: "notes", Provides: []string{"badge.v1"}, Badges: []manifest.Badge{
			{ID: "unread", Scope: manifest.BadgeGlobal, Title: "Unread"}, {ID: "running", Scope: manifest.BadgeEntity, Title: "Runs"}}},
		"home":  {Name: "home", UI: &manifest.UI{Entry: "/", Nav: &manifest.Nav{Label: "Home"}}},
		"plain": {Name: "plain"},
		"pages": {Name: "pages", UI: &manifest.UI{Entry: "/"}},
	}
	check := func(name string, nav config.Nav, want string) {
		t.Helper()
		errs := navProblems([]config.PluginRef{{Name: name, Nav: &nav}, {Name: "notes"}}, byName)
		if want == "" && len(errs) != 0 || want != "" && (len(errs) != 1 || !strings.Contains(errs[0].Error(), want)) {
			t.Errorf("%s %+v: %v, want %q", name, nav, errs, want)
		}
	}
	for badge, want := range map[string]string{
		"notes/unread":  "",
		"none":          "",
		"":              "",
		"notes/nope":    "plugins.home.nav.badge: plugin notes declares no badge nope",
		"notes/running": "a badge about an entity, for a tab",
		"gone/unread":   "no plugin gone is configured",
		"unread":        `"unread" is not none or a badge as plugin/id`,
	} {
		check("home", config.Nav{Badge: badge}, want)
	}
	order := 5
	check("plain", config.Nav{Order: &order}, "plugin plain: nav is set but the plugin has no pages (no ui in its manifest)")
	check("pages", config.Nav{Order: &order}, "plugin pages: nav.label is required: the plugin has no nav entry of its own")
	check("plain", config.Nav{Hidden: true}, "")
	check("not-running", config.Nav{Order: &order}, "")
}
