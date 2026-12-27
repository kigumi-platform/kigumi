package spec

import (
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sync"

	"gopkg.in/yaml.v3"
)

// Areas are what a contract can be for (x-kigumi-area), in the order the
// docs show them.
var Areas = []string{"access", "catalog", "delivery", "secrets", "docs", "notifications", "ui", "audit"}

// Contract is what a capability's contract says about itself, for the docs
// made from it.
type Contract struct {
	Name    string   // catalog.v1
	Summary string   // what it is for, in a few words (info.summary)
	Area    string   // one of Areas (x-kigumi-area)
	Many    bool     // any number of plugins may provide it (ManyProviders)
	Browser bool     // pages may call it (x-kigumi-browser)
	Callers []string // whose providers alone may call it (Callers)
}

var contracts = sync.OnceValue(func() []Contract {
	docs, err := fs.Glob(FS, "capabilities/*/openapi.yml")
	if err != nil {
		panic(err)
	}
	var out []Contract
	for _, d := range docs {
		src, err := fs.ReadFile(FS, d)
		if err != nil {
			panic(err)
		}
		var doc struct {
			Info struct {
				Summary string `yaml:"summary"`
			} `yaml:"info"`
			Area    string `yaml:"x-kigumi-area"`
			Browser bool   `yaml:"x-kigumi-browser"`
		}
		if err := yaml.Unmarshal(src, &doc); err != nil {
			panic(fmt.Sprintf("%s: %v", d, err)) // embedded at build time; tests catch it
		}
		name := path.Base(path.Dir(d))
		out = append(out, Contract{
			Name: name, Summary: doc.Info.Summary, Area: doc.Area,
			Many: ManyProviders(name), Browser: doc.Browser, Callers: Callers(name),
		})
	}
	slices.SortStableFunc(out, func(a, b Contract) int {
		return slices.Index(Areas, a.Area) - slices.Index(Areas, b.Area)
	})
	return out
})

// Contracts lists every capability contract, by area and then by name.
func Contracts() []Contract { return slices.Clone(contracts()) }
