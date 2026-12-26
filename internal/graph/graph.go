// Package graph checks plugin capability wiring and computes the order in
// which core lists and stops plugins (providers before requirers).
package graph

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	apispec "kigumi.sadman.xyz/kigumi/spec"
)

// ManyProviders reports whether capability may have any number of providers,
// as its contract marks it (x-kigumi-providers: many). Callers address one
// of them as <capability>@<plugin>.
func ManyProviders(capability string) bool {
	return apispec.ManyProviders(capability)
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

// Graph is the dependency graph of the plugins that fit together. It never
// changes: core builds another when a plugin comes, goes or changes.
type Graph struct {
	// Order is providers before requirers, ties by input order; within a
	// cycle, input order.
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

// Resolve builds the graph of nodes and reports every problem in one error,
// one line each: unmet requirements, then duplicate providers and mount
// collisions. kigumi validate uses it; core uses Build, which goes on
// without the plugins in conflict.
func Resolve(nodes []Node) (*Graph, error) {
	provided := map[string]bool{}
	for _, n := range nodes {
		for _, c := range n.Provides {
			provided[c] = true
		}
	}
	var errs []error
	for _, n := range nodes {
		for i, c := range n.Requires {
			if !provided[c] && !slices.Contains(n.Requires[:i], c) {
				errs = append(errs, fmt.Errorf("plugin %q requires %q but no plugin provides it", n.Name, c))
			}
		}
	}
	g, refused := Build(nodes)
	for _, n := range nodes {
		if err := refused[n.Name]; err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return g, nil
}

// Build computes the graph of the nodes that fit together. A node that
// provides a single-provider capability an earlier one provides, or whose
// mount collides with an earlier one's, is left out, and refused says why:
// the first in input order wins, whatever order plugins start in. An unmet
// requirement refuses nothing, and dependencies may form a cycle: a plugin
// serves what it can until its providers are there.
func Build(nodes []Node) (g *Graph, refused map[string]error) {
	refused = map[string]error{}
	g = &Graph{Providers: map[string]string{}, AllProviders: map[string][]string{}, Mounts: map[string]string{}, dependents: map[string]map[string]bool{}}
	var in []Node
	for _, n := range nodes {
		var errs []error
		for i, c := range n.Provides {
			if first, ok := g.Providers[c]; ok && !slices.Contains(n.Provides[:i], c) {
				errs = append(errs, fmt.Errorf("capability %q provided by both %q and %q", c, first, n.Name))
			}
		}
		for _, o := range in {
			if n.Mount != "" && o.Mount != "" && mountsCollide(o.Mount, n.Mount) {
				errs = append(errs, fmt.Errorf("mount collision: %q at %q and %q at %q", o.Name, o.Mount, n.Name, n.Mount))
			}
		}
		if len(errs) > 0 {
			refused[n.Name] = errors.Join(errs...)
			continue
		}
		in = append(in, n)
		for i, c := range n.Provides {
			if slices.Contains(n.Provides[:i], c) {
				continue
			}
			if !ManyProviders(c) {
				g.Providers[c] = n.Name
			}
			g.AllProviders[c] = append(g.AllProviders[c], n.Name)
		}
		if n.Mount != "" {
			g.Mounts[n.Mount] = n.Name
		}
	}

	// A requirer of a many-provider capability depends on every one of its
	// providers but itself: a plugin may provide one and use the others.
	waits := map[string]map[string]bool{} // requirer -> providers not ordered yet
	for _, n := range in {
		waits[n.Name] = map[string]bool{}
		for _, c := range n.Requires {
			for _, p := range g.AllProviders[c] {
				if p == n.Name {
					continue
				}
				waits[n.Name][p] = true
				if g.dependents[p] == nil {
					g.dependents[p] = map[string]bool{}
				}
				g.dependents[p][n.Name] = true
			}
		}
	}
	// Kahn's algorithm, the queue seeded in input order. When only cycles
	// are left, the first of them in input order goes next.
	var queue []string
	queued := map[string]bool{}
	push := func(n string) { queue, queued[n] = append(queue, n), true }
	for _, n := range in {
		if len(waits[n.Name]) == 0 {
			push(n.Name)
		}
	}
	for len(g.Order) < len(in) {
		if len(queue) == 0 {
			push(in[slices.IndexFunc(in, func(n Node) bool { return !queued[n.Name] })].Name)
		}
		p := queue[0]
		queue = queue[1:]
		g.Order = append(g.Order, p)
		for _, n := range in {
			if g.dependents[p][n.Name] {
				delete(waits[n.Name], p)
				if len(waits[n.Name]) == 0 && !queued[n.Name] {
					push(n.Name)
				}
			}
		}
	}
	return g, refused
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
