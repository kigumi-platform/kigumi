package server

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/kigumi/kigumi/internal/naming"
	"github.com/kigumi/kigumi/internal/registry"
)

const (
	pluginCapPrefix  = "/_kigumi/cap"
	browserCapPrefix = "/api/_cap"
)

// pluginReserved capabilities cannot be called by plugins, browserReserved
// ones cannot be called by browsers.
var (
	pluginReserved  = []string{authCapability}
	browserReserved = []string{authCapability, permissionCapability}
)

// splitCapability splits the path below prefix into the capability segment
// and the provider-side path (/_kigumi/cap/<capability>[/<rest>], keeping a
// trailing slash). ok is false when the capability segment is missing or
// malformed.
func splitCapability(p, prefix string) (capability, outPath string, ok bool) {
	rest := strings.TrimPrefix(strings.TrimPrefix(p, prefix), "/")
	capability, tail, hasTail := strings.Cut(rest, "/")
	if !naming.Capability.MatchString(capability) {
		return "", "", false
	}
	outPath = pluginCapPrefix + "/" + capability
	if hasTail {
		outPath += "/" + tail
	}
	return capability, outPath, true
}

// providerFor resolves the ready provider of capability, writing the error
// response and returning nil when there is none.
func (s *server) providerFor(w http.ResponseWriter, capability string) *registry.Entry {
	p, ok := s.reg.Provider(capability)
	if !ok {
		// A provider the graph names but has not registered yet is booting,
		// not absent: callers must not read it as "feature off".
		if s.reg.HasProvider(capability) {
			writeError(w, http.StatusServiceUnavailable, "provider_unavailable", "provider of capability "+capability+" is not available")
			return nil
		}
		writeError(w, http.StatusNotFound, "capability_not_found", "no provider for capability "+capability)
		return nil
	}
	switch s.reg.Status(p.Name) {
	case registry.StatusReady, registry.StatusDegraded:
		return p
	}
	writeError(w, http.StatusServiceUnavailable, "provider_unavailable", "provider of capability "+capability+" is not available")
	return nil
}

// pluginCapability serves /_kigumi/cap/...: a plugin calling a capability.
func (s *server) pluginCapability(w http.ResponseWriter, r *http.Request) {
	sw, rid, label, finish := s.observe(w, r)
	defer finish()

	caller, ok := s.callerFromToken(r)
	if !ok {
		writeError(sw, http.StatusUnauthorized, "unauthenticated", "plugin token required")
		return
	}
	capability, outPath, ok := splitCapability(r.URL.Path, pluginCapPrefix)
	if !ok {
		writeError(sw, http.StatusBadRequest, "bad_capability", "malformed capability")
		return
	}
	if slices.Contains(pluginReserved, capability) {
		writeCapabilityReserved(sw, capability)
		return
	}
	if !slices.Contains(caller.Requires, capability) && !slices.Contains(caller.Optional, capability) {
		writeError(sw, http.StatusForbidden, "capability_not_required", "plugin "+caller.Name+" does not require "+capability)
		return
	}
	spec := forwardSpec{rid: rid, path: outPath, caller: caller.Name, unreachableCode: "provider_unreachable"}
	if tok := r.Header.Get("X-Kigumi-Identity"); tok != "" {
		id, err := s.signer.VerifyFor(tok, caller.Name, time.Now())
		if err != nil {
			writeError(sw, http.StatusUnauthorized, "invalid_identity", "invalid identity")
			return
		}
		spec.id = &id
	} else {
		sw.system = true
	}
	if spec.target = s.providerFor(sw, capability); spec.target == nil {
		return
	}
	*label = spec.target.Name
	s.forward(sw, r, spec)
}

// browserCapability serves /api/_cap/...: a user calling a capability.
func (s *server) browserCapability(w http.ResponseWriter, r *http.Request) {
	sw, rid, label, finish := s.observe(w, r)
	defer finish()

	capability, outPath, ok := splitCapability(r.URL.Path, browserCapPrefix)
	if !ok {
		writeError(sw, http.StatusBadRequest, "bad_capability", "malformed capability")
		return
	}
	if slices.Contains(browserReserved, capability) {
		writeCapabilityReserved(sw, capability)
		return
	}
	id, err := s.auth.Authenticate(r)
	if err != nil {
		s.authFailed(sw, err)
		return
	}
	id, ok = s.applyGuestPolicy(sw, r, id, false)
	if !ok {
		return
	}
	p := s.providerFor(sw, capability)
	if p == nil {
		return
	}
	*label = p.Name
	s.forward(sw, r, forwardSpec{target: p, id: id, rid: rid, path: outPath, unreachableCode: "provider_unreachable"})
}

// callerFromToken returns the plugin identified by the request's bearer token.
func (s *server) callerFromToken(r *http.Request) (*registry.Entry, bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return nil, false
	}
	return s.reg.ByToken(tok)
}

func writeCapabilityReserved(w http.ResponseWriter, capability string) {
	who := "core"
	if capability == permissionCapability {
		who = "plugins and core"
	}
	writeError(w, http.StatusForbidden, "capability_reserved", capability+" is reserved for "+who)
}
