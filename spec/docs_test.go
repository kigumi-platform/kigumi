package spec_test

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec"
)

// TestManyProviderLists ties the docs' lists of many-provider capabilities
// to the contracts: every run of three or more capabilities in the docs
// that names any of them is such a list, and must name exactly those whose
// contract says x-kigumi-providers: many.
func TestManyProviderLists(t *testing.T) {
	caps, err := fs.Glob(spec.FS, "capabilities/*/openapi.yml")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, c := range caps {
		if name := path.Base(path.Dir(c)); spec.ManyProviders(name) {
			want = append(want, name)
		}
	}
	sort.Strings(want)
	docs, _ := filepath.Glob("../docs/*.md")
	plugins, _ := filepath.Glob("../docs/plugins/*.md")
	docs = append(docs, plugins...)
	if len(docs) == 0 {
		t.Fatal("no docs")
	}
	list := regexp.MustCompile("`[a-z0-9-]+\\.v[0-9]+`(?:, `[a-z0-9-]+\\.v[0-9]+`){2,}")
	item := regexp.MustCompile("`([a-z0-9-]+\\.v[0-9]+)`")
	lists := 0
	for _, d := range docs {
		src, err := os.ReadFile(d)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range list.FindAllString(string(src), -1) {
			var got []string
			for _, m := range item.FindAllStringSubmatch(l, -1) {
				got = append(got, m[1])
			}
			if !slices.ContainsFunc(got, spec.ManyProviders) {
				continue // a list of others, such as single-provider ones
			}
			sort.Strings(got)
			lists++
			if !slices.Equal(got, want) {
				t.Errorf("%s lists %v as many-provider capabilities; the contracts say %v", d, got, want)
			}
		}
	}
	if lists == 0 {
		t.Error("found no list of many-provider capabilities in the docs")
	}
}

// Core's docs link to the plugins' by their site, never by a path into a
// checkout beside this one: the docs site serves each repository on its
// own, so such a link leads nowhere there.
func TestNoLinksIntoPluginsCheckout(t *testing.T) {
	docs, _ := filepath.Glob("../docs/*.md")
	plugins, _ := filepath.Glob("../docs/plugins/*.md")
	docs = append(docs, plugins...)
	docs = append(docs, "../README.md", "../AGENTS.md")
	link := regexp.MustCompile(`\]\((\.\./)+kigumi-plugins/`)
	for _, d := range docs {
		src, err := os.ReadFile(d)
		if err != nil {
			t.Fatal(err)
		}
		if m := link.Find(src); m != nil {
			t.Errorf("%s: %s…: link to https://kigumi.sadman.xyz/kigumi-plugins instead", d, m)
		}
	}
}
