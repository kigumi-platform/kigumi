package spec

import (
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// PermissionVerbs are the verbs permissions end in: a plugin's permission is
// <area>.<resource>.<verb>, such as catalog.entity.read or
// workflow.run.start, as Grafana's are resource:action, so people read every
// plugin's alike. manage includes read; use is for putting a resource to use
// in something else, such as an entity picked for a workflow field
// (workflows.field.use). Plugins may need another verb; the
// first-party ones keep to these, and plugintest fails a plugin that does
// not.
var PermissionVerbs = []string{"read", "discover", "create", "update", "delete", "manage", "start", "stop", "use"}

// Permission is a permission a capability's contract declares
// (x-kigumi-permissions): every provider of the capability checks it in the
// same sense, so it is declared once, by the contract, rather than by each
// provider. Its name starts with the capability's without the version, as
// an event type's does (EventPrefix), such as workflow.run.start of
// workflow.v1.
type Permission struct {
	Capability  string `yaml:"-" json:"-"`
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description" json:"description"`
	// Resource is the type of resource it is checked on, "" for a global
	// permission.
	Resource string `yaml:"resource" json:"resource,omitempty"`
	// Implies are the permissions anyone granted it holds too, such as
	// read under manage.
	Implies []string `yaml:"implies" json:"implies,omitempty"`
}

// contractPermissions is every contract's x-kigumi-permissions, by name.
var contractPermissions = sync.OnceValue(func() map[string]Permission {
	docs, err := fs.Glob(FS, "capabilities/*/openapi.yml")
	if err != nil {
		panic(err)
	}
	out := map[string]Permission{}
	for _, d := range docs {
		src, err := fs.ReadFile(FS, d)
		if err != nil {
			panic(err)
		}
		var doc struct {
			Permissions []Permission `yaml:"x-kigumi-permissions"`
		}
		if err := yaml.Unmarshal(src, &doc); err != nil {
			panic(fmt.Sprintf("%s: %v", d, err)) // embedded at build time; tests catch it
		}
		capability := path.Base(path.Dir(d))
		for _, p := range doc.Permissions {
			p.Capability = capability
			if _, dup := out[p.Name]; dup {
				panic(fmt.Sprintf("%s: permission %s is declared twice", d, p.Name))
			}
			out[p.Name] = p
		}
	}
	return out
})

// ContractPermission is the permission name a contract declares, if one
// does.
func ContractPermission(name string) (Permission, bool) {
	p, ok := contractPermissions()[name]
	return p, ok
}

// ContractPermissions lists every permission the contracts declare, by
// name; with capabilities, only those of these capabilities.
func ContractPermissions(capabilities ...string) []Permission {
	var out []Permission
	for _, p := range contractPermissions() {
		if len(capabilities) == 0 || slices.Contains(capabilities, p.Capability) {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b Permission) int { return strings.Compare(a.Name, b.Name) })
	return out
}
