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

// callers maps each capability whose contract limits who may call it
// (x-kigumi-callers) to the capabilities whose providers may.
var callers = sync.OnceValue(func() map[string][]string {
	docs, err := fs.Glob(FS, "capabilities/*/openapi.yml")
	if err != nil {
		panic(err)
	}
	out := map[string][]string{}
	for _, d := range docs {
		src, err := fs.ReadFile(FS, d)
		if err != nil {
			panic(err)
		}
		var doc struct {
			Callers *[]string `yaml:"x-kigumi-callers"`
		}
		if err := yaml.Unmarshal(src, &doc); err != nil {
			panic(fmt.Sprintf("%s: %v", d, err)) // embedded at build time; tests catch it
		}
		if doc.Callers == nil {
			continue
		}
		if len(*doc.Callers) == 0 {
			panic(fmt.Sprintf("%s: x-kigumi-callers names no capability", d))
		}
		for _, c := range *doc.Callers {
			if _, err := fs.Stat(FS, "capabilities/"+c+"/openapi.yml"); err != nil {
				panic(fmt.Sprintf("%s: x-kigumi-callers names %q, which has no contract", d, c))
			}
		}
		out[path.Base(path.Dir(d))] = *doc.Callers
	}
	return out
})

// Callers lists the capabilities whose providers alone may call capability,
// as its contract says (x-kigumi-callers); none when any plugin may.
func Callers(capability string) []string { return callers()[capability] }
