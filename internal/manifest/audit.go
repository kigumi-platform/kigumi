package manifest

import (
	"slices"

	"kigumi.sadman.xyz/kigumi/spec"
)

// maxAuditTypes bounds a plugin's own audit types.
const maxAuditTypes = 32

// Audit is what a plugin records in core's audit trail (POST
// /_kigumi/audit): the types of its own, beside those of the capabilities
// it provides, which their contracts declare.
type Audit struct {
	// Types are the plugin's own audit types, named for it, such as
	// auth-token.token.create: held to the rules contracts' types are
	// (spec.AuditType.Problems).
	Types []spec.AuditType `yaml:"types" json:"types,omitempty"`
}

func (a *Audit) validate(name string, add func(string, ...any)) {
	if len(a.Types) > maxAuditTypes {
		add("audit.types: at most %d", maxAuditTypes)
	}
	for i := range a.Types {
		t := &a.Types[i]
		t.Owner = name
		for _, p := range t.Problems(name + ".") {
			add("audit.types[%d]: %s", i, p)
		}
		if c, ok := spec.ContractAuditType(t.Type); ok {
			add("audit.types[%d].type: %s is declared by %s's contract", i, t.Type, c.Owner)
		}
		if slices.IndexFunc(a.Types, func(u spec.AuditType) bool { return u.Type == t.Type }) < i {
			add("audit.types[%d].type: duplicate type %q", i, t.Type)
		}
	}
}

// AuditType is the type t the plugin may record: one of its own
// (audit.types), or one a contract of a capability it provides declares.
// Core's own types are core's alone.
func (m *Manifest) AuditType(t string) (spec.AuditType, bool) {
	if m.Audit != nil {
		if i := slices.IndexFunc(m.Audit.Types, func(u spec.AuditType) bool { return u.Type == t }); i >= 0 {
			return m.Audit.Types[i], true
		}
	}
	c, ok := spec.ContractAuditType(t)
	if !ok || c.Owner == "core" || !slices.Contains(m.Provides, c.Owner) {
		return spec.AuditType{}, false
	}
	return c, true
}
