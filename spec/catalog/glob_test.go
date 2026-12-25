package catalog_test

import (
	"fmt"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec/catalog"
)

// globCases are what a glob matches, and the table of Globs in
// docs/catalog-entities/workflow.md, so the docs show what the matcher does.
var globCases = []struct {
	glob, name string
	match      bool
	why        string
}{
	{"main", "main", true, "a name matches itself"},
	{"main", "Main", false, "case counts"},
	{"release/*", "release/1.2", true, "`*` is any text within one part"},
	{"release/*", "release/1.2/hotfix", false, "but not past a `/`"},
	{"services/**", "services/payments/main.go", true, "`**` is any number of parts"},
	{"services/**", "services", true, "none included"},
	{"**/*.md", "README.md", true, "so `**/` matches at the root too"},
	{"**/*.md", "docs/guides/setup.md", true, ""},
	{"services/*/Dockerfile", "services/payments/Dockerfile", true, ""},
	{"services/*/Dockerfile", "services/payments/api/Dockerfile", false, "`*` is one part"},
	{"v?.*", "v1.4", true, "`?` is one character"},
	{"v[0-9]*", "v12", true, "`[0-9]` is one of a range"},
	{"v[!0]*", "v0.9", false, "`[!0]` is any but those"},
	{"*.go", "cmd/main.go", false, "a glob matches the whole path, from the root"},
}

func TestGlobs(t *testing.T) {
	for _, c := range globCases {
		if got := catalog.MatchGlob(c.glob, c.name); got != c.match {
			t.Errorf("MatchGlob(%q, %q) = %v", c.glob, c.name, got)
		}
	}
	g := catalog.Globs{Include: []string{"services/**"}, Exclude: []string{"**/*.md"}}
	for name, want := range map[string]bool{"services/a/main.go": true, "services/a/README.md": false, "docs/x.go": false} {
		if got := g.Match(name); got != want {
			t.Errorf("Match(%q) = %v", name, got)
		}
	}
	if !(catalog.Globs{}).Match("anything") || (catalog.Globs{Exclude: []string{"**"}}).Match("x") {
		t.Error("no include matches all; exclude wins")
	}
	for _, bad := range []string{"", "/services/**", "a**/b", "v[0-9"} {
		if err := catalog.CheckGlob(bad); err == nil {
			t.Errorf("CheckGlob(%q) took it", bad)
		}
		if catalog.MatchGlob(bad, "v1") {
			t.Errorf("%q matched", bad)
		}
	}
	if err := (catalog.Globs{Include: []string{"ok/**"}, Exclude: []string{"x[]"}}).Check(); err == nil {
		t.Error("Check took x[]")
	}
	if !catalog.MatchGlob("[]a]", "]") || !catalog.MatchGlob("é?", "éü") {
		t.Error("] in a class, or runes")
	}
}

// globTable is the docs' table of globCases.
func globTable() string {
	var b strings.Builder
	b.WriteString("| Glob | Name | Matches | |\n|---|---|---|---|\n")
	for _, c := range globCases {
		m := "no"
		if c.match {
			m = "yes"
		}
		fmt.Fprintf(&b, "| `%s` | `%s` | %s | %s |\n", c.glob, c.name, m, c.why)
	}
	return b.String()
}
