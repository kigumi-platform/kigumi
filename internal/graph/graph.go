// Package graph checks plugin capability wiring and computes the order in
// which core configures plugins (providers before requirers).
package graph

import (
	"errors"
	"fmt"
	"strings"
)

// manyProviders lists the capabilities that may have any number of
// providers. Every other capability has at most one.
var manyProviders = map[string]bool{
	"auth.v1":              true,
	"catalog-source.v1":    true,
	"catalog-entity-ui.v1": true,
	"workflow.v1":          true,
	"docs-source.v1":       true,
	"picker.v1":            true,
	"diagram.v1":           true,
	"signin-observer.v1":   true,
}

// ManyProviders reports whether capability may have any number of providers.
// Callers address one of them as <capability>@<plugin>.
func ManyProviders(capability string) bool {
	return manyProviders[capability]
}

// Node is one plugin's effective wiring.
type Node struct {
	Name     string
	Provides []string
	Requires []string
	// Optional capabilities are used only when installed. They never make the
	// graph invalid and never affect configuration order.
	Optional []string
	Mount    string
}

// Graph is a resolved, valid plugin dependency graph.
type Graph struct {
	// Order is the configuration order: providers before requirers, ties by input order.
	Order []string
	// Providers maps each single-provider capability to the plugin providing
	// it. Many-provider capabilities are not in it.
	Providers map[string]string
	// AllProviders maps every provided capability to its providers in input
	// order: one plugin for a single-provider capability, any number for a
	// many-provider one.
	AllProviders map[string][]string
	// Mounts maps each plugin's mount to its name.
	Mounts map[string]string

	dependents map[string]map[string]bool // provider -> requirers
}

// Resolve validates the wiring of nodes and computes the configuration order.
// All problems are reported in one error, one line each: unmet requirements,
// duplicate providers, mount collisions, then a dependency cycle. A requirer
// of a many-provider capability depends on every one of its providers.
func Resolve(nodes []Node) (*Graph, error) {
	var unmet, dups, mounts, cycles []error

	// Providers: the first provider in input order wins.
	providers := map[string]string{}
	allProviders := map[string][]int{} // capability -> node indexes, input order
	for i, n := range nodes {
		seen := map[string]bool{}
		for _, c := range n.Provides {
			if seen[c] {
				continue
			}
			seen[c] = true
			if _, ok := providers[c]; !ok && !ManyProviders(c) {
				providers[c] = n.Name
			}
			allProviders[c] = append(allProviders[c], i)
		}
	}

	// deps[i] = indexes of nodes that i requires something from, input order.
	deps := make([][]int, len(nodes))
	for i, n := range nodes {
		seenCap := map[string]bool{}
		seenDep := map[int]bool{}
		for _, c := range n.Requires {
			if seenCap[c] {
				continue
			}
			seenCap[c] = true
			ps := allProviders[c]
			if len(ps) == 0 {
				unmet = append(unmet, fmt.Errorf("plugin %q requires %q but no plugin provides it", n.Name, c))
				continue
			}
			if !ManyProviders(c) {
				ps = ps[:1]
			}
			for _, j := range ps {
				if !seenDep[j] {
					seenDep[j] = true
					deps[i] = append(deps[i], j)
				}
			}
		}
	}

	// Duplicate providers, grouped by the earlier plugin.
	for i, n := range nodes {
		seen := map[string]bool{}
		for _, c := range n.Provides {
			if seen[c] {
				continue
			}
			seen[c] = true
			if idx := allProviders[c]; idx[0] == i && !ManyProviders(c) {
				for _, j := range idx[1:] {
					dups = append(dups, fmt.Errorf("capability %q provided by both %q and %q", c, n.Name, nodes[j].Name))
				}
			}
		}
	}

	// Mount collisions.
	for i, a := range nodes {
		if a.Mount == "" {
			continue
		}
		for _, b := range nodes[i+1:] {
			if b.Mount != "" && mountsCollide(a.Mount, b.Mount) {
				mounts = append(mounts, fmt.Errorf("mount collision: %q at %q and %q at %q", a.Name, a.Mount, b.Name, b.Mount))
			}
		}
	}

	// Kahn's algorithm, queue seeded in input order.
	indeg := make([]int, len(nodes))
	out := make([][]int, len(nodes)) // provider -> requirers, input order
	for i := range nodes {
		indeg[i] = len(deps[i])
		for _, j := range deps[i] {
			out[j] = append(out[j], i)
		}
	}
	var queue, order []int
	for i := range nodes {
		if indeg[i] == 0 {
			queue = append(queue, i)
		}
	}
	for len(queue) > 0 {
		i := queue[0]
		queue = queue[1:]
		order = append(order, i)
		for _, k := range out[i] {
			if indeg[k]--; indeg[k] == 0 {
				queue = append(queue, k)
			}
		}
	}

	if len(order) < len(nodes) {
		cycles = append(cycles, findCycle(nodes, deps, indeg))
	}

	errs := append(append(append(unmet, dups...), mounts...), cycles...)
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	g := &Graph{Providers: providers, AllProviders: map[string][]string{}, Mounts: map[string]string{}, dependents: map[string]map[string]bool{}}
	for c, idx := range allProviders {
		for _, i := range idx {
			g.AllProviders[c] = append(g.AllProviders[c], nodes[i].Name)
		}
	}
	for _, i := range order {
		g.Order = append(g.Order, nodes[i].Name)
	}
	for _, n := range nodes {
		if n.Mount != "" {
			g.Mounts[n.Mount] = n.Name
		}
	}
	for i, ds := range deps {
		for _, j := range ds {
			p := nodes[j].Name
			if g.dependents[p] == nil {
				g.dependents[p] = map[string]bool{}
			}
			g.dependents[p][nodes[i].Name] = true
		}
	}
	return g, nil
}

// Dependents returns the plugins that require any capability name provides, in Order.
func (g *Graph) Dependents(name string) []string {
	var res []string
	for _, n := range g.Order {
		if g.dependents[name][n] {
			res = append(res, n)
		}
	}
	return res
}

// mountsCollide reports whether a and b are equal or one is a path-segment prefix of the other.
func mountsCollide(a, b string) bool {
	return a == b || strings.HasPrefix(b, a+"/") || strings.HasPrefix(a, b+"/")
}

// findCycle returns an error describing one cycle among the nodes Kahn's
// algorithm could not order (those with indeg > 0). Every such node has at
// least one unordered dependency, so walking the first one must revisit a node.
func findCycle(nodes []Node, deps [][]int, indeg []int) error {
	start := 0
	for indeg[start] == 0 {
		start++
	}
	pos := map[int]int{}
	var path []int
	for cur := start; ; {
		if p, ok := pos[cur]; ok {
			path = append(path[p:], cur)
			break
		}
		pos[cur] = len(path)
		path = append(path, cur)
		for _, d := range deps[cur] {
			if indeg[d] > 0 {
				cur = d
				break
			}
		}
	}
	names := make([]string, len(path))
	for i, p := range path {
		names[i] = nodes[p].Name
	}
	return fmt.Errorf("dependency cycle: %s", strings.Join(names, " -> "))
}
