package server

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/naming"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/tracing"
	apispec "kigumi.sadman.xyz/kigumi/spec"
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
// trailing slash). The segment may address one provider as
// <capability>@<plugin>; at is that plugin, and the provider-side path never
// carries it. ok is false when the capability segment is missing or malformed.
func splitCapability(p, prefix string) (capability, at, outPath string, ok bool) {
	rest := strings.TrimPrefix(strings.TrimPrefix(p, prefix), "/")
	seg, tail, hasTail := strings.Cut(rest, "/")
	capability, at, hasAt := strings.Cut(seg, "@")
	if !naming.Capability.MatchString(capability) || hasAt && !naming.PluginName.MatchString(at) {
		return "", "", "", false
	}
	outPath = pluginCapPrefix + "/" + capability
	if hasTail {
		outPath += "/" + tail
	}
	return capability, at, outPath, true
}

// providerFor resolves the ready provider of capability, or of its provider
// at when at is not empty, writing the error response and returning nil when
// there is none. A many-provider capability must name its provider.
func (s *server) providerFor(w http.ResponseWriter, capability, at string) *registry.Entry {
	var p *registry.Entry
	var ok, configured bool
	switch {
	case at != "":
		configured = s.reg.Provides(at, capability)
		p, ok = s.reg.Get(at)
		ok = ok && configured
	case graph.ManyProviders(capability):
		writeError(w, http.StatusBadRequest, "provider_required", capability+" has many providers: call "+capability+"@<plugin>")
		return nil
	default:
		configured = s.reg.HasProvider(capability)
		p, ok = s.reg.Provider(capability)
	}
	if !ok {
		// A provider the graph names but has not registered yet is booting,
		// not absent: callers must not read it as "feature off".
		if configured {
			writeError(w, http.StatusServiceUnavailable, "provider_unavailable", "provider of capability "+capability+" is not available")
			return nil
		}
		if at != "" {
			writeError(w, http.StatusNotFound, "capability_not_found", "plugin "+at+" does not provide capability "+capability)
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

// declares reports whether plugin e may call capability: it is in its
// requires or optional.
func declares(e *registry.Entry, capability string) bool {
	return slices.Contains(e.Requires, capability) || slices.Contains(e.Optional, capability)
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
	capability, at, outPath, ok := splitCapability(r.URL.Path, pluginCapPrefix)
	if !ok {
		writeError(sw, http.StatusBadRequest, "bad_capability", "malformed capability")
		return
	}
	if slices.Contains(pluginReserved, capability) {
		s.recordRefusal(r, caller.Name, capability, outPath, "capability_reserved")
		writeCapabilityReserved(sw, capability)
		return
	}
	tracing.Annotate(r.Context(), attribute.String("kigumi.capability", capability), attribute.String("kigumi.caller", caller.Name))
	if !declares(caller, capability) {
		s.recordRefusal(r, caller.Name, capability, outPath, "capability_not_required")
		writeCapabilityNotRequired(sw, caller, capability)
		return
	}
	if by := apispec.Callers(capability); by != nil && !slices.ContainsFunc(by, func(c string) bool { return s.reg.Provides(caller.Name, c) }) {
		s.recordRefusal(r, caller.Name, capability, outPath, "caller_not_allowed")
		writeError(sw, http.StatusForbidden, "caller_not_allowed", "only a provider of "+strings.Join(by, " or ")+" can call "+capability)
		return
	}
	if at == caller.Name {
		writeError(sw, http.StatusBadRequest, "self_call", "plugin "+caller.Name+" called its own "+capability+": answer it in-process")
		return
	}
	spec := forwardSpec{rid: rid, path: outPath, caller: caller.Name, trustRoot: s.trustRoot(caller.Name), unreachableCode: "provider_unreachable"}
	if tok := r.Header.Get("X-Kigumi-Identity"); tok != "" {
		id, err := s.signer.VerifyFor(tok, caller.Name, time.Now())
		if err != nil {
			writeError(sw, http.StatusUnauthorized, "invalid_identity", "invalid identity")
			return
		}
		noteIdentity(r, &id)
		spec.parent = s.chains.get(id.TokenID)
		if spec.chain, ok = extendChain(sw, spec.parent, capability); !ok {
			return
		}
		id = s.delegate(id, caller.Name, capability)
		spec.id = &id
	} else {
		sw.system = true
		if spec.id, ok = s.unaskedIdentity(sw, r, caller, capability, strings.TrimPrefix(outPath, pluginCapPrefix+"/"+capability)); !ok {
			return
		}
		if spec.id != nil {
			noteIdentity(r, spec.id)
			spec.chain, _ = extendChain(sw, nil, capability)
		}
	}
	if spec.target = s.providerFor(sw, capability, at); spec.target == nil {
		return
	}
	*label = spec.target.Name
	sw.capability, sw.caller = capability, caller.Name
	if capability == permissionCapability && outPath == permissionPath {
		s.forwardAuthorize(sw, r, spec, caller.Name)
		return
	}
	s.forward(sw, r, spec)
}

// browserCapability serves /api/_cap/...: a user calling a capability.
func (s *server) browserCapability(w http.ResponseWriter, r *http.Request) {
	sw, rid, label, finish := s.observe(w, r)
	defer finish()

	capability, at, outPath, ok := splitCapability(r.URL.Path, browserCapPrefix)
	if !ok {
		writeError(sw, http.StatusBadRequest, "bad_capability", "malformed capability")
		return
	}
	tracing.Annotate(r.Context(), attribute.String("kigumi.capability", capability), attribute.String("kigumi.caller", "browser"))
	// Browsers reach only the capabilities whose contract is for them
	// (x-kigumi-browser), and there only the operations it lists; the rest
	// is plugin plumbing. A many-provider call names its provider, which the
	// user must be allowed to use.
	many := graph.ManyProviders(capability)
	if slices.Contains(browserReserved, capability) {
		writeCapabilityReserved(sw, capability)
		return
	}
	if _, forBrowsers := browserCapabilities()[capability]; !forBrowsers {
		writeError(sw, http.StatusForbidden, "capability_reserved", capability+" is for plugins: browsers call only capabilities whose contract is for browsers")
		return
	}
	allowed, read, anonymous, methods := browserAllows(capability, r.Method, strings.TrimPrefix(outPath, pluginCapPrefix+"/"+capability))
	if !allowed {
		if len(methods) == 0 {
			writeError(sw, http.StatusNotFound, "operation_not_found", capability+" has no such operation")
			return
		}
		sw.Header().Set("Allow", strings.Join(methods, ", "))
		writeError(sw, http.StatusMethodNotAllowed, "method_not_allowed", capability+" takes "+strings.Join(methods, ", ")+" here")
		return
	}
	if anonymous {
		// An operation for callers that hold no credential yet, such as a
		// command-line tool signing in, goes through as nobody's, whoever
		// calls: no identity, cookie or scope crosses, and the caller is
		// limited as an anonymous one, by address; a webhook by the
		// webhook limit, as hosts send many from few addresses.
		limit := func() error { return s.limit(r, nil) }
		webhook := browserWebhook(capability, r.Method, strings.TrimPrefix(outPath, pluginCapPrefix+"/"+capability))
		if webhook {
			limit = func() error { return s.limitWebhook(r) }
		}
		if err := limit(); err != nil {
			s.authFailed(sw, err)
			return
		}
		p := s.providerFor(sw, capability, at)
		if p == nil {
			return
		}
		*label = p.Name
		sw.capability, sw.caller = capability, browserCaller
		s.forward(sw, r, forwardSpec{target: p, rid: rid, path: outPath, anonymous: true, webhook: webhook, unreachableCode: "provider_unreachable"})
		return
	}
	id, err := s.authenticate(r)
	if err != nil {
		s.authFailed(sw, err)
		return
	}
	id, ok = s.requireIdentity(sw, r, id, false)
	if !ok {
		return
	}
	p := s.providerFor(sw, capability, at)
	if p == nil {
		return
	}
	sw.capability, sw.caller = capability, browserCaller
	// An operation the contract marks as only reading needs only read scope,
	// whatever its method, such as catalog.v1's check, which takes files.
	method := r.Method
	if read {
		method = http.MethodGet
	}
	if id != nil && !inScope(sw, method, id, p.Name) {
		return
	}
	if many && s.perms() != nil && !s.pluginAllowed(sw, r, id, p) {
		return
	}
	*label = p.Name
	s.forward(sw, r, forwardSpec{target: p, id: id, rid: rid, path: outPath, chain: []string{capability}, unreachableCode: "provider_unreachable"})
}

// callerFromToken returns the plugin identified by the request's bearer token.
func (s *server) callerFromToken(r *http.Request) (*registry.Entry, bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return nil, false
	}
	return s.reg.ByToken(tok)
}

func writeCapabilityNotRequired(w http.ResponseWriter, caller *registry.Entry, capability string) {
	writeError(w, http.StatusForbidden, "capability_not_required", "plugin "+caller.Name+" does not require "+capability)
}

func writeCapabilityReserved(w http.ResponseWriter, capability string) {
	who := "core"
	switch {
	case capability == authCapability:
	case capability == permissionCapability:
		who = "plugins and core"
	case graph.ManyProviders(capability):
		who = "plugins"
	}
	writeError(w, http.StatusForbidden, "capability_reserved", capability+" is reserved for "+who)
}

type providerItem struct {
	Name string `json:"name"`
	// Title names the provider for people: pluginTitle's.
	Title  string          `json:"title"`
	Status registry.Status `json:"status"`
	Mount  string          `json:"mount,omitempty"`
	// Isolation is set for registered providers: "kit", "frame" or "native".
	Isolation string `json:"isolation,omitempty"`
}

// handleProviders serves GET /_kigumi/providers/<capability>: a plugin
// listing the providers of a capability it declares, in configuration file
// order, so it can address each one as <capability>@<plugin>. With a
// forwarded user identity it lists only the providers that user may access
// (plugin.access), so a plugin can show what comes from the others only to
// users allowed to use them. The caller is never listed: a plugin that
// provides a capability and uses its other providers answers itself
// in-process.
func (s *server) handleProviders(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.callerFromToken(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "plugin token required")
		return
	}
	capability := r.PathValue("capability")
	if !naming.Capability.MatchString(capability) {
		writeError(w, http.StatusBadRequest, "bad_capability", "malformed capability")
		return
	}
	if slices.Contains(pluginReserved, capability) {
		writeCapabilityReserved(w, capability)
		return
	}
	if !declares(caller, capability) {
		s.recordRefusal(r, caller.Name, capability, "", "capability_not_required")
		writeCapabilityNotRequired(w, caller, capability)
		return
	}
	names := slices.DeleteFunc(s.reg.Providers(capability), func(n string) bool { return n == caller.Name })
	if tok := r.Header.Get("X-Kigumi-Identity"); tok != "" {
		id, err := s.signer.VerifyFor(tok, caller.Name, time.Now())
		if err != nil {
			writeError(w, http.StatusUnauthorized, "invalid_identity", "invalid identity")
			return
		}
		if s.perms() != nil && len(names) > 0 {
			allowed, err := s.perms().Allowed(r.Context(), id, names)
			if err != nil {
				s.permissionFailed(w, err)
				return
			}
			names = slices.DeleteFunc(names, func(n string) bool { return !allowed[n] })
		}
	}
	items := []providerItem{}
	for _, name := range names {
		it := providerItem{Name: name, Title: name, Status: s.reg.Status(name)}
		if it.Status == "" { // named by the graph, not registered yet
			it.Status = registry.StatusStarting
		}
		if e, ok := s.reg.Get(name); ok {
			it.Title, it.Mount, it.Isolation = pluginTitle(e), e.Mount, e.Isolation
		}
		items = append(items, it)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
