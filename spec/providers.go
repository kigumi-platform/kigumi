package spec

import (
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sync"

	"gopkg.in/yaml.v3"
)

// manyProviders is the capabilities whose contract says
// x-kigumi-providers: many.
var manyProviders = sync.OnceValue(func() map[string]bool {
	docs, err := fs.Glob(FS, "capabilities/*/openapi.yml")
	if err != nil {
		panic(err)
	}
	out := map[string]bool{}
	for _, d := range docs {
		src, err := fs.ReadFile(FS, d)
		if err != nil {
			panic(err)
		}
		var doc struct {
			Providers string `yaml:"x-kigumi-providers"`
		}
		if err := yaml.Unmarshal(src, &doc); err != nil {
			panic(fmt.Sprintf("%s: %v", d, err)) // embedded at build time; tests catch it
		}
		switch doc.Providers {
		case "many":
			out[path.Base(path.Dir(d))] = true
		case "", "one":
		default:
			panic(fmt.Sprintf("%s: x-kigumi-providers is one or many, got %q", d, doc.Providers))
		}
	}
	return out
})

// ManyProviders reports whether a capability may have any number of
// providers, as its contract says (x-kigumi-providers: many; one when left
// out). Callers address each provider as <capability>@<plugin>.
func ManyProviders(capability string) bool { return manyProviders()[capability] }

// ManyProviderCapabilities lists them, sorted.
func ManyProviderCapabilities() []string {
	var out []string
	for c := range manyProviders() {
		out = append(out, c)
	}
	slices.Sort(out)
	return out
}
