package server

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// A plugin may provide a many-provider capability and call its other
// providers, so two such plugins could call each other through core
// without end. Core follows each user's call chain: it knows the identity
// token it signs for each capability call it forwards (its jti), and while
// that call is in flight, which capabilities the chain that led to it went
// through. When the provider forwards that identity to call on, core refuses
// a capability already in the chain, and a chain deeper than maxCallDepth.
// System calls, made without an identity, have no chain to follow.

// maxCallDepth is the most capability calls one user's request may lead to,
// each made while answering the one before.
const maxCallDepth = 8

// callChains holds the chains of the capability calls in flight, by the jti
// of the identity core signed for each.
type callChains struct {
	mu sync.Mutex
	m  map[string][]string
}

func newCallChains() *callChains { return &callChains{m: map[string][]string{}} }

// get answers the chain that led to the call whose identity has jti, or
// none when that is no capability call in flight.
func (c *callChains) get(jti string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[jti]
}

func (c *callChains) add(jti string, chain []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[jti] = chain
}

func (c *callChains) remove(jti string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, jti)
}

// extendChain answers parent's chain with capability, or writes why the
// call is refused: capability is already in it, or it is too deep.
func extendChain(w http.ResponseWriter, parent []string, capability string) ([]string, bool) {
	trail := func() string { return strings.Join(append(slices.Clone(parent), capability), " -> ") }
	switch {
	case slices.Contains(parent, capability):
		writeError(w, http.StatusLoopDetected, "capability_loop", "refused a call to "+capability+" made while answering one: "+trail())
		return nil, false
	case len(parent) >= maxCallDepth:
		writeError(w, http.StatusLoopDetected, "call_too_deep", "refused a call more than "+strconv.Itoa(maxCallDepth)+" capability calls deep: "+trail())
		return nil, false
	}
	return append(slices.Clone(parent), capability), true
}
