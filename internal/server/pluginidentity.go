package server

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	apispec "kigumi.sadman.xyz/kigumi/spec"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// A plugin's capability call made for no user (it forwards no
// X-Kigumi-Identity) is made as someone all the same, so providers and
// policies scope it as any caller: as the service account kigumi.yml binds
// to the plugin (plugins[].serviceAccount), else as the plugin itself,
// plugin:default/<name>, as a Kubernetes pod runs as its namespace's
// default service account when it names none. The trust root is the
// exception: the providers of auth.v1, permission.v1 and catalog.v1, which
// policies themselves rest on (the permission provider reads its policies
// from the catalog), call as plain system calls, which providers do not
// scope. Without a permission provider nothing is scoped anyway. So is
// an operation a contract marks x-kigumi-system, which a plugin makes as
// itself by its nature, such as reporting its status of an entity under
// its own name: the provider knows the plugin by X-Kigumi-Caller.

// trustRootCapabilities are the capabilities whose providers call as
// system calls.
var trustRootCapabilities = plugin.TrustRootCapabilities

// trustRoot reports whether plugin name provides a trust-root capability.
func (s *server) trustRoot(name string) bool {
	return slices.ContainsFunc(trustRootCapabilities, func(c string) bool { return s.reg.Provides(name, c) })
}

// trustRootPlugins are the plugins that call as system calls, sorted.
func (s *server) trustRootPlugins() []string { return TrustRoot(s.reg) }

// TrustRoot are the plugins of reg core trusts to authenticate and decide
// permissions, whose calls are system calls, sorted.
func TrustRoot(reg *registry.Registry) []string {
	var out []string
	for _, c := range trustRootCapabilities {
		for _, p := range reg.Providers(c) {
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	slices.Sort(out)
	return out
}

// unaskedIdentity is who caller's call made for no user is made as: its
// bound service account, or itself; nil for a trust-root plugin and an
// x-kigumi-system operation. It
// writes the error and answers false when the bound account cannot be
// told.
func (s *server) unaskedIdentity(w http.ResponseWriter, r *http.Request, caller *registry.Entry, capability, path string) (*identity.Identity, bool) {
	if s.trustRoot(caller.Name) || systemOp(capability, r.Method, path) {
		return nil, true
	}
	a, _ := s.auth.(PluginAuth)
	bound := a.settings().BoundAccounts[caller.Name]
	if bound == "" {
		id := identity.Plugin(caller.Name)
		return &id, true
	}
	ref, err := entityref.Parse(bound, identity.ServiceAccountKind)
	if err != nil || a.Accounts == nil {
		writeError(w, http.StatusServiceUnavailable, "account_unavailable", "the service account kigumi.yml binds to "+caller.Name+" cannot be looked up: service accounts need a catalog")
		return nil, false
	}
	ctx, cancel := context.WithTimeout(r.Context(), a.timeoutOrDefault())
	defer cancel()
	acct, err := a.Accounts.Account(ctx, ref)
	switch {
	case err != nil:
		s.log.Warn("cannot look up a bound service account", "plugin", caller.Name, "account", bound, "error", err)
		writeError(w, http.StatusServiceUnavailable, "account_unavailable", "cannot look up the service account kigumi.yml binds to "+caller.Name+" now; try again shortly")
		return nil, false
	case acct == nil:
		writeError(w, http.StatusForbidden, "account_not_found", "the service account kigumi.yml binds to "+caller.Name+", "+bound+", is not in the catalog, or its owner is gone")
		return nil, false
	}
	return acct.identity(caller.Name), true
}

// systemOps maps each capability to the operations its contract marks
// x-kigumi-system: calls core forwards as plain system calls, whoever
// makes them.
var systemOps = sync.OnceValue(func() map[string][]browserOp {
	out := map[string][]browserOp{}
	for _, c := range capabilityDocs() {
		src, err := fs.ReadFile(apispec.FS, "capabilities/"+c+"/openapi.yml")
		if err != nil {
			continue
		}
		var doc struct {
			Paths map[string]map[string]any `yaml:"paths"`
		}
		if err := yaml.Unmarshal(src, &doc); err != nil {
			panic(fmt.Sprintf("spec %s: %v", c, err)) // embedded at build time; tests catch it
		}
		prefix := pluginCapPrefix + "/" + c
		for p, item := range doc.Paths {
			for _, m := range browserMethods {
				if op, ok := item[m].(map[string]any); ok && op["x-kigumi-system"] == true {
					out[c] = append(out[c], browserOp{method: strings.ToUpper(m), segs: strings.Split(strings.TrimPrefix(p, prefix), "/")})
				}
			}
		}
	}
	return out
})

// systemOp reports whether method on path (below
// /_kigumi/cap/<capability>) is an x-kigumi-system operation.
func systemOp(capability, method, path string) bool {
	segs := strings.Split(path, "/")
	return slices.ContainsFunc(systemOps()[capability], func(op browserOp) bool { return op.method == method && matchSegs(op.segs, segs) })
}
