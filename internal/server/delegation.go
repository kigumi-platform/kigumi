package server

import (
	"slices"

	apispec "kigumi.sadman.xyz/kigumi/spec"

	"kigumi.sadman.xyz/kigumi/internal/identity"
)

// A plugin calling a capability for a person (it forwards their
// X-Kigumi-Identity) may make the provider do only what the plugin takes of
// the capability's contract permissions for people: its manifest's
// delegation, narrowed by kigumi.yml's plugins[].delegation. Core withholds
// the contract's other permissions on the identity it hands the provider,
// and every check of one is denied (reason withheld), whatever the person
// may do: as an OAuth client gets only the scopes it asked for, never all
// its user's rights. A capability neither names keeps all its permissions,
// or, with permissions.delegation: declared, none.
// Withheld permissions gather along a call, so a provider calling on for
// the person never gets back what was withheld from it. A plugin's calls as
// itself are scoped by the policies that name it instead.

// delegated is what plugin takes of capability's contract permissions for
// a person, and false when it takes all of them.
func (s *server) delegated(plugin, capability string) ([]string, bool) {
	var (
		taken   []string
		limited bool
	)
	narrow := func(perms []string, ok bool) {
		if !ok {
			return
		}
		if !limited {
			taken, limited = slices.Clone(perms), true
			return
		}
		taken = slices.DeleteFunc(taken, func(p string) bool { return !slices.Contains(perms, p) })
	}
	e, ok := s.reg.Caller(plugin)
	if !ok {
		return nil, true // gone meanwhile: none
	}
	if e.Manifest != nil {
		perms, ok := e.Manifest.Delegation[capability]
		narrow(perms, ok)
	}
	perms, ok := s.settings().Delegation[plugin][capability]
	narrow(perms, ok)
	if !limited && s.settings().DelegationDeclared {
		return nil, true // undeclared: none
	}
	return taken, limited
}

// withheldFrom is capability's contract permissions plugin does not take
// for a person: those that none it takes is or implies. Nil when it takes
// all.
func (s *server) withheldFrom(plugin, capability string) []string {
	taken, limited := s.delegated(plugin, capability)
	if !limited {
		return nil
	}
	reg := s.permissionSet()
	var out []string
	for _, p := range apispec.ContractPermissions(capability) {
		if !slices.ContainsFunc(taken, func(t string) bool { return reg.grants(t, p.Name) }) {
			out = append(out, p.Name)
		}
	}
	return out
}

// delegate is id as plugin hands it to capability's provider: with what
// plugin does not take of the capability withheld too.
func (s *server) delegate(id identity.Identity, plugin, capability string) identity.Identity {
	add := s.withheldFrom(plugin, capability)
	if len(add) == 0 {
		return id
	}
	w := slices.Clone(id.Withheld)
	for _, p := range add {
		if !slices.Contains(w, p) {
			w = append(w, p)
		}
	}
	slices.Sort(w)
	id.Withheld = w
	return id
}

// withheld reports whether id may have no check of permission name allowed.
func withheld(id identity.Identity, name string) bool {
	return slices.Contains(id.Withheld, name)
}

// pluginWithheld maps each capability plugin requires or uses whose
// contract permissions it does not all take for people to those it does
// not, for the status page.
func (s *server) pluginWithheld(plugin string) map[string][]string {
	e, ok := s.reg.Get(plugin)
	if !ok || e.Manifest == nil {
		return nil
	}
	out := map[string][]string{}
	for _, c := range slices.Concat(e.Requires, e.Optional) {
		if w := s.withheldFrom(plugin, c); len(w) > 0 {
			out[c] = w
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
