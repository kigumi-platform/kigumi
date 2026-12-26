package core

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	apispec "kigumi.sadman.xyz/kigumi/spec"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
)

// CheckTrustRoot has kigumi.yml confirm the trust root: every plugin in it
// has plugins[].trustRoot, and no other has, so installing a plugin never
// puts it beyond policy without the operator saying so. kigumi validate
// checks it too.
func CheckTrustRoot(refs []config.PluginRef, g *graph.Graph) error {
	var errs []error
	for _, ref := range refs {
		var provides []string
		for _, c := range plugin.TrustRootCapabilities {
			if slices.Contains(g.AllProviders[c], ref.Name) {
				provides = append(provides, c)
			}
		}
		if err := trustRootProblem(ref, provides); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// trustRootProblem says what is wrong with ref's trustRoot given what the
// plugin provides, or nil.
func trustRootProblem(ref config.PluginRef, provides []string) error {
	var trusted []string
	for _, c := range plugin.TrustRootCapabilities {
		if slices.Contains(provides, c) {
			trusted = append(trusted, c)
		}
	}
	switch {
	case len(trusted) > 0 && !ref.TrustRoot:
		return fmt.Errorf("plugin %s provides %s, so it is in the trust root: its calls are not scoped by any policy. Set trustRoot: true on it to confirm", ref.Name, strings.Join(trusted, " and "))
	case len(trusted) == 0 && ref.TrustRoot:
		return fmt.Errorf("plugin %s: trustRoot is only for plugins that provide %s", ref.Name, strings.Join(plugin.TrustRootCapabilities, ", "))
	}
	return nil
}

// CheckDelegation checks each plugins[].delegation against the plugin's
// manifest and requires (the manifest's and kigumi.yml's): a capability it
// requires or uses, that contract's permissions, and only what the
// manifest takes (it narrows). kigumi validate checks it too.
func CheckDelegation(refs []config.PluginRef, manifests map[string]*manifest.Manifest) error {
	var errs []error
	for _, ref := range refs {
		m := manifests[ref.Name]
		if m == nil {
			continue
		}
		for _, c := range slices.Sorted(maps.Keys(ref.Delegation)) {
			perms := ref.Delegation[c]
			key := "plugins." + ref.Name + ".delegation." + c
			if !slices.Contains(m.Requires, c) && !slices.Contains(ref.Requires, c) && !slices.Contains(m.Optional, c) {
				errs = append(errs, fmt.Errorf("%s: the plugin neither requires nor uses %s", key, c))
				continue
			}
			owned := apispec.ContractPermissions(c)
			taken, limited := m.Delegation[c]
			for _, p := range perms {
				switch {
				case !slices.ContainsFunc(owned, func(o apispec.Permission) bool { return o.Name == p }):
					errs = append(errs, fmt.Errorf("%s: %s is not one of %s's permissions (x-kigumi-permissions)", key, p, c))
				case limited && !slices.ContainsFunc(taken, func(t string) bool { return grantsContract(t, p) }):
					errs = append(errs, fmt.Errorf("%s: %s is more than the manifest takes (%s): kigumi.yml only narrows", key, p, strings.Join(taken, ", ")))
				}
			}
		}
	}
	return errors.Join(errs...)
}

// grantsContract reports whether contract permission held is want or
// implies it.
func grantsContract(held, want string) bool {
	seen := map[string]bool{}
	var walk func(string) bool
	walk = func(p string) bool {
		if p == want {
			return true
		}
		if seen[p] {
			return false
		}
		seen[p] = true
		c, ok := apispec.ContractPermission(p)
		return ok && slices.ContainsFunc(c.Implies, walk)
	}
	return walk(held)
}

// pluginToken is the bearer token core sends an external plugin: token, or
// what tokenFile holds.
func pluginToken(ref config.PluginRef) (string, error) {
	if ref.TokenFile == "" {
		return ref.Token, nil
	}
	b, err := os.ReadFile(ref.TokenFile)
	if err != nil {
		return "", fmt.Errorf("plugin %s: tokenFile: %w", ref.Name, err)
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", fmt.Errorf("plugin %s: tokenFile %s is empty", ref.Name, ref.TokenFile)
	}
	return tok, nil
}

// UndeclaredDelegation names, for permissions.delegation: declared, each
// capability a plugin requires or uses whose contract owns permissions,
// with no delegation for it in its manifest or kigumi.yml: on its calls
// for a person it takes none of them. Core logs each at boot and kigumi
// validate prints them, so a plugin that stops working for people says why.
func UndeclaredDelegation(refs []config.PluginRef, manifests map[string]*manifest.Manifest) []string {
	var out []string
	for _, ref := range refs {
		m := manifests[ref.Name]
		if m == nil {
			continue
		}
		caps := slices.Concat(m.Requires, ref.Requires, m.Optional)
		slices.Sort(caps)
		for _, c := range slices.Compact(caps) {
			_, inManifest := m.Delegation[c]
			_, inConfig := ref.Delegation[c]
			if inManifest || inConfig || len(apispec.ContractPermissions(c)) == 0 {
				continue
			}
			out = append(out, fmt.Sprintf("plugin %s declares no delegation for %s: with permissions.delegation: declared, it may make %s's provider do nothing that needs a permission for a person; give it plugins[].delegation if it needs to", ref.Name, c, c))
		}
	}
	return out
}
