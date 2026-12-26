package server

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A plugin may provide a many-provider capability and call its other
// providers, so two such plugins could call each other through core
// without end. Core follows each user's call chain: it knows the identity
// token it signs for each capability call it forwards (its jti), and while
// that call is in flight, which capabilities the chain that led to it went
// through. When the provider forwards that identity to call on, core refuses
// a capability already in the chain, and a chain deeper than maxCallDepth.
// System calls, made without an identity, have no chain to follow.
//
// A chain has one time limit too. A plugin has callTimeout to start its
// answer, and what it calls while making it has what is left of that, less a
// little (callMargin), so each caller hears in time to answer something
// itself. A plugin is told how long it has (plugin.TimeoutHeader).

// maxCallDepth is the most capability calls one user's request may lead to,
// each made while answering the one before.
const maxCallDepth = 8

// callMargin is the share of the time left, and the most of it, a plugin
// keeps for itself when it calls on.
const (
	callMarginShare = 10
	maxCallMargin   = time.Second
)

// inFlight is a request core forwarded and has no answer to yet.
type inFlight struct {
	chain []string // the capabilities that led to it, itself included; none for a page

	mu       sync.Mutex
	deadline time.Time // when its answer must have started; zero while there is no limit
}

// timeLeft is how long a call made while answering f may take, at most
// limit; without f, as for a chain's first call, limit.
func (f *inFlight) timeLeft(now time.Time, limit time.Duration) time.Duration {
	if f == nil {
		return limit
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deadline.IsZero() {
		return limit
	}
	left := f.deadline.Sub(now)
	return min(limit, left-min(left/callMarginShare, maxCallMargin))
}

func (f *inFlight) setDeadline(t time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deadline = t
}

// callChains holds the requests in flight that carry an identity, by the jti
// of the identity core signed for each.
type callChains struct {
	mu sync.Mutex
	m  map[string]*inFlight
}

func newCallChains() *callChains { return &callChains{m: map[string]*inFlight{}} }

// get answers the request whose identity has jti, or nil when it is not in
// flight.
func (c *callChains) get(jti string) *inFlight {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.m[jti]
}

func (c *callChains) add(jti string, f *inFlight) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[jti] = f
}

func (c *callChains) remove(jti string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.m, jti)
}

// extendChain answers parent's chain with capability, or writes why the
// call is refused: capability is already in it, or it is too deep.
func extendChain(w http.ResponseWriter, from *inFlight, capability string) ([]string, bool) {
	var parent []string
	if from != nil {
		parent = from.chain
	}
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
