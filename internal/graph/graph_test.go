package graph

import (
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	apispec "kigumi.sadman.xyz/kigumi/spec"
)

func TestResolveOrder(t *testing.T) {
	tests := []struct {
		name  string
		nodes []Node
		want  []string
	}{
		{
			name: "linear chain",
			nodes: []Node{
				{Name: "c", Requires: []string{"b.v1"}},
				{Name: "b", Provides: []string{"b.v1"}, Requires: []string{"a.v1"}},
				{Name: "a", Provides: []string{"a.v1"}},
			},
			want: []string{"a", "b", "c"},
		},
		{
			name: "diamond",
			nodes: []Node{
				{Name: "d", Requires: []string{"b.v1", "c.v1"}},
				{Name: "b", Provides: []string{"b.v1"}, Requires: []string{"a.v1"}},
				{Name: "c", Provides: []string{"c.v1"}, Requires: []string{"a.v1"}},
				{Name: "a", Provides: []string{"a.v1"}},
			},
			want: []string{"a", "b", "c", "d"},
		},
		{
			name: "independent nodes keep input order",
			nodes: []Node{
				{Name: "z"}, {Name: "m"}, {Name: "a"},
			},
			want: []string{"z", "m", "a"},
		},
		{
			name: "optional provider configured later does not reorder",
			nodes: []Node{
				{Name: "catalog-fs", Provides: []string{"catalog.v1"}, Optional: []string{"permission.v1"}},
				{Name: "permission-rbac", Provides: []string{"permission.v1"}, Requires: []string{"catalog.v1"}},
			},
			want: []string{"catalog-fs", "permission-rbac"},
		},
		{
			name: "optional without provider resolves",
			nodes: []Node{
				{Name: "a", Optional: []string{"ghost.v1"}},
			},
			want: []string{"a"},
		},
		{
			name: "many-provider requirer after every provider",
			nodes: []Node{
				{Name: "catalog", Requires: []string{"catalog-source.v1"}},
				{Name: "catalog-fs", Provides: []string{"catalog-source.v1"}},
				{Name: "other"},
				{Name: "catalog-git", Provides: []string{"catalog-source.v1"}, Requires: []string{"git.v1"}},
				{Name: "git", Provides: []string{"git.v1"}},
			},
			want: []string{"catalog-fs", "other", "git", "catalog-git", "catalog"},
		},
		{
			name: "many-provider optional without provider resolves",
			nodes: []Node{
				{Name: "catalog", Optional: []string{"catalog-source.v1"}},
			},
			want: []string{"catalog"},
		},
		{
			name: "duplicate requires entries are allowed",
			nodes: []Node{
				{Name: "b", Requires: []string{"a.v1", "a.v1"}},
				{Name: "a", Provides: []string{"a.v1"}},
			},
			want: []string{"a", "b"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g, err := Resolve(tt.nodes)
			if err != nil {
				t.Fatalf("Resolve: %v", err)
			}
			if !reflect.DeepEqual(g.Order, tt.want) {
				t.Errorf("Order = %v, want %v", g.Order, tt.want)
			}
		})
	}
}

func TestResolveProviders(t *testing.T) {
	g, err := Resolve([]Node{
		{Name: "a", Provides: []string{"a.v1", "x.v1"}},
		{Name: "b", Provides: []string{"b.v1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"a.v1": "a", "x.v1": "a", "b.v1": "b"}
	if !reflect.DeepEqual(g.Providers, want) {
		t.Errorf("Providers = %v, want %v", g.Providers, want)
	}
}

func TestResolveManyProviders(t *testing.T) {
	g, err := Resolve([]Node{
		{Name: "catalog", Provides: []string{"catalog.v1"}, Requires: []string{"catalog-source.v1"}},
		{Name: "git", Provides: []string{"catalog-source.v1"}},
		{Name: "fs", Provides: []string{"catalog-source.v1", "catalog-source.v1"}},
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if want := map[string]string{"catalog.v1": "catalog"}; !reflect.DeepEqual(g.Providers, want) {
		t.Errorf("Providers = %v, want %v", g.Providers, want)
	}
	want := map[string][]string{"catalog.v1": {"catalog"}, "catalog-source.v1": {"git", "fs"}}
	if !reflect.DeepEqual(g.AllProviders, want) {
		t.Errorf("AllProviders = %v, want %v", g.AllProviders, want)
	}
	for _, p := range []string{"git", "fs"} {
		if got := g.Dependents(p); !reflect.DeepEqual(got, []string{"catalog"}) {
			t.Errorf("Dependents(%q) = %v, want [catalog]", p, got)
		}
	}
	if !ManyProviders("catalog-source.v1") || !ManyProviders("auth.v1") || ManyProviders("catalog.v1") {
		t.Error("ManyProviders table wrong")
	}
}

// A plugin may provide a many-provider capability and require its other
// providers: it comes after them, not after itself.
func TestResolveManySelf(t *testing.T) {
	g, err := Resolve([]Node{
		{Name: "cal", Provides: []string{"calendar-source.v1"}, Requires: []string{"calendar-source.v1"}},
		{Name: "mutes", Provides: []string{"calendar-source.v1"}},
		{Name: "alone", Provides: []string{"picker.v1"}, Requires: []string{"picker.v1"}},
	})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if want := []string{"mutes", "alone", "cal"}; !reflect.DeepEqual(g.Order, want) {
		t.Errorf("Order = %v, want %v", g.Order, want)
	}
	if got := g.Dependents("cal"); len(got) != 0 {
		t.Errorf("Dependents(cal) = %v, want none", got)
	}
}

func TestResolveMounts(t *testing.T) {
	g, err := Resolve([]Node{
		{Name: "a", Mount: "/a"},
		{Name: "b", Mount: "/x/b"},
		{Name: "c"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"/a": "a", "/x/b": "b"}
	if !reflect.DeepEqual(g.Mounts, want) {
		t.Errorf("Mounts = %v, want %v", g.Mounts, want)
	}
}

func TestResolveErrors(t *testing.T) {
	tests := []struct {
		name  string
		nodes []Node
		want  []string // expected error lines, in order
	}{
		{
			name:  "unmet",
			nodes: []Node{{Name: "x", Requires: []string{"catalog.v1"}}},
			want:  []string{`plugin "x" requires "catalog.v1" but no plugin provides it`},
		},
		{
			name: "duplicate provider",
			nodes: []Node{
				{Name: "a", Provides: []string{"catalog.v1"}},
				{Name: "b", Provides: []string{"catalog.v1"}},
			},
			want: []string{`capability "catalog.v1" provided by both "a" and "b"`},
		},
		{
			name:  "many-provider required without provider",
			nodes: []Node{{Name: "catalog", Requires: []string{"catalog-source.v1"}}},
			want:  []string{`plugin "catalog" requires "catalog-source.v1" but no plugin provides it`},
		},
		{
			name: "duplicate provider beside many providers",
			nodes: []Node{
				{Name: "a", Provides: []string{"catalog.v1", "catalog-source.v1"}},
				{Name: "b", Provides: []string{"catalog.v1", "catalog-source.v1"}},
			},
			want: []string{`capability "catalog.v1" provided by both "a" and "b"`},
		},
		{
			name: "cycle through one of many providers",
			nodes: []Node{
				{Name: "catalog", Provides: []string{"catalog.v1"}, Requires: []string{"catalog-source.v1"}},
				{Name: "fs", Provides: []string{"catalog-source.v1"}},
				{Name: "mirror", Provides: []string{"catalog-source.v1"}, Requires: []string{"catalog.v1"}},
			},
			want: []string{`dependency cycle: catalog -> mirror -> catalog`},
		},
		{
			name: "cycle",
			nodes: []Node{
				{Name: "a", Provides: []string{"a.v1"}, Requires: []string{"b.v1"}},
				{Name: "b", Provides: []string{"b.v1"}, Requires: []string{"a.v1"}},
			},
			want: []string{`dependency cycle: a -> b -> a`},
		},
		{
			name: "self cycle",
			nodes: []Node{
				{Name: "a", Provides: []string{"a.v1"}, Requires: []string{"a.v1"}},
			},
			want: []string{`dependency cycle: a -> a`},
		},
		{
			name: "cycle with downstream node reports only the cycle",
			nodes: []Node{
				{Name: "z", Requires: []string{"a.v1"}},
				{Name: "a", Provides: []string{"a.v1"}, Requires: []string{"b.v1"}},
				{Name: "b", Provides: []string{"b.v1"}, Requires: []string{"a.v1"}},
			},
			want: []string{`dependency cycle: a -> b -> a`},
		},
		{
			name: "mount equal",
			nodes: []Node{
				{Name: "a", Mount: "/catalog"},
				{Name: "b", Mount: "/catalog"},
			},
			want: []string{`mount collision: "a" at "/catalog" and "b" at "/catalog"`},
		},
		{
			name: "mount prefix",
			nodes: []Node{
				{Name: "a", Mount: "/catalog"},
				{Name: "b", Mount: "/catalog/x"},
			},
			want: []string{`mount collision: "a" at "/catalog" and "b" at "/catalog/x"`},
		},
		{
			name: "mount prefix reversed order reports earlier first",
			nodes: []Node{
				{Name: "a", Mount: "/catalog/x"},
				{Name: "b", Mount: "/catalog"},
			},
			want: []string{`mount collision: "a" at "/catalog/x" and "b" at "/catalog"`},
		},
		{
			name: "multiple errors in group order",
			nodes: []Node{
				{Name: "a", Provides: []string{"a.v1"}, Requires: []string{"b.v1", "missing.v1"}, Mount: "/m"},
				{Name: "b", Provides: []string{"b.v1", "a.v1"}, Requires: []string{"a.v1"}, Mount: "/m/n"},
				{Name: "c", Requires: []string{"nope.v1"}},
			},
			want: []string{
				`plugin "a" requires "missing.v1" but no plugin provides it`,
				`plugin "c" requires "nope.v1" but no plugin provides it`,
				`capability "a.v1" provided by both "a" and "b"`,
				`mount collision: "a" at "/m" and "b" at "/m/n"`,
				`dependency cycle: a -> b -> a`,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g, err := Resolve(tt.nodes)
			if err == nil {
				t.Fatal("expected error")
			}
			if g != nil {
				t.Errorf("graph = %v, want nil on error", g)
			}
			if got := strings.Split(err.Error(), "\n"); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("error lines = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestResolveMountsNoCollision(t *testing.T) {
	_, err := Resolve([]Node{
		{Name: "a", Mount: "/catalog"},
		{Name: "b", Mount: "/catalogs"},
		{Name: "c"},
		{Name: "d"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDependents(t *testing.T) {
	g, err := Resolve([]Node{
		{Name: "d", Requires: []string{"b.v1", "c.v1"}},
		{Name: "b", Provides: []string{"b.v1"}, Requires: []string{"a.v1"}},
		{Name: "c", Provides: []string{"c.v1", "c2.v1"}, Requires: []string{"a.v1"}},
		{Name: "a", Provides: []string{"a.v1"}},
		{Name: "e", Requires: []string{"c2.v1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		want []string
	}{
		{"a", []string{"b", "c"}},
		{"b", []string{"d"}},
		{"c", []string{"d", "e"}},
		{"d", nil},
		{"unknown", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := g.Dependents(tt.name); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Dependents(%q) = %v, want %v", tt.name, got, tt.want)
			}
		})
	}
}

func TestManyProviders(t *testing.T) {
	for _, c := range []string{"auth.v1", "catalog-source.v1", "catalog-entity-ui.v1", "workflow.v1", "docs-source.v1"} {
		if !ManyProviders(c) {
			t.Errorf("%s: want many providers", c)
		}
	}
	for _, c := range []string{"catalog.v1", "permission.v1", "ui.v1"} {
		if ManyProviders(c) {
			t.Errorf("%s: want one provider", c)
		}
	}
}

// The docs list the many-provider capabilities as their contracts mark
// them (x-kigumi-providers: many).
func TestDocsListManyProviders(t *testing.T) {
	want := apispec.ManyProviderCapabilities()
	if len(want) == 0 {
		t.Fatal("no contract is marked x-kigumi-providers: many")
	}
	for _, doc := range []string{"../../docs/plugins/capabilities.md", "../../docs/architecture.md"} {
		b, err := os.ReadFile(doc)
		if err != nil {
			t.Fatal(err)
		}
		line := regexp.MustCompile(`(?i)many[- ]providers?\**[^\n(:]*?(?:: |\()((?:` + "`[a-z0-9.-]+`" + `(?:, )?)+)`).FindSubmatch(b)
		if line == nil {
			t.Errorf("%s: no list of many-provider capabilities", doc)
			continue
		}
		got := regexp.MustCompile("`([a-z0-9.-]+)`").FindAllSubmatch(line[1], -1)
		var names []string
		for _, g := range got {
			names = append(names, string(g[1]))
		}
		slices.Sort(names)
		if !slices.Equal(names, want) {
			t.Errorf("%s lists %v; the contracts mark %v", doc, names, want)
		}
	}
}
