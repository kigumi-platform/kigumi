package spec

import (
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// AuditType is a kind of audit event a contract declares
// (x-kigumi-audit-types): core's own in core/openapi.yml, named core.*, and a
// capability's in its contract, named as its permissions are, such as
// workflow.run.start of workflow.v1. Its name is the action, so an event of
// it says the action was tried, and its outcome how it ended.
type AuditType struct {
	// Owner is core or the capability.
	Owner       string `yaml:"-" json:"-"`
	Type        string `yaml:"type" json:"type"`
	Description string `yaml:"description" json:"description"`
	// Class and Severity are audit.Classes' and audit.Severities'.
	Class    string `yaml:"class" json:"class"`
	Severity string `yaml:"severity" json:"severity"`
	// Activity is what its actions do to their resource, one of
	// audit.Activities. A contract's types say it; a plugin's may leave it
	// out, and its events say other.
	Activity string `yaml:"activity" json:"activity,omitempty"`
	// Resource is the type of resource its events are about, "" when
	// they are about none.
	Resource string `yaml:"resource" json:"resource,omitempty"`
	// When says when it is written, for a type no operation is audited
	// as, such as a permission check or kigumi.yml read at start.
	When string `yaml:"when" json:"when,omitempty"`
	// Schema is the JSON Schema of its events' data: what they may hold,
	// nothing else.
	Schema map[string]any `yaml:"schema" json:"schema,omitempty"`
	// Changes are the fields its events may say changed (audit.Event
	// Changes), by name; "*" stands for any field. A sensitive field's
	// values never reach an event, only that it changed.
	Changes map[string]AuditChange `yaml:"changes" json:"changes,omitempty"`
}

// AuditChange is a field an audit type's events may say changed.
type AuditChange struct {
	Description string `yaml:"description" json:"description"`
	Sensitive   bool   `yaml:"sensitive" json:"sensitive,omitempty"`
}

// AuditNeverRefused are the types of actions that end access: core does
// them even while its audit log cannot take their event, as refusing would
// keep a session or token alive that someone is trying to end. Their event
// is lost then, and core logs and counts it as any write that failed.
var AuditNeverRefused = []string{"core.session.signout", "core.session.end", "core.session.revoke", "core.session.revoke_all"}

// OperationAudit is what an operation says of the audit trail: the type of
// event it is audited as (x-kigumi-audit), or why it is not
// (x-kigumi-audit-exempt). Every operation that changes something, any but a
// GET, says one or the other.
type OperationAudit struct {
	// Owner is core, plugin (the plugin protocol) or the capability.
	Owner       string `yaml:"-" json:"-"`
	Method      string `yaml:"-" json:"-"` // upper case
	Path        string `yaml:"-" json:"-"`
	OperationID string `yaml:"-" json:"-"`
	// Exempt is why the operation is not audited, "" when it is.
	Exempt string `yaml:"-" json:"-"`
	// Responses are the statuses the operation documents, such as "503".
	Responses []string `yaml:"-" json:"-"`

	Type string `yaml:"type" json:"type"`
	// Emitter writes the event: core, as it serves or proxies the call, or
	// the capability's provider, which knows more of what happened and
	// reports it to core.
	Emitter string `yaml:"emitter" json:"emitter"`
	// Resource and Data are taken from the call, each value a literal or a
	// reference: $path.<parameter>, $query.<parameter>, $body.<field> of
	// the request or $response.<field> of a 2xx answer, top-level fields
	// only. Data holds only fields the type's schema has.
	Resource map[string]string `yaml:"resource" json:"resource,omitempty"`
	Data     map[string]string `yaml:"data" json:"data,omitempty"`
	// Correlation is the event's correlationId, a literal or a reference
	// as Resource's values are, such as the run an action is part of.
	Correlation string `yaml:"correlation" json:"correlation,omitempty"`
}

// AuditEmitters are who may write an operation's event.
var AuditEmitters = []string{"core", "provider"}

type auditDocs struct {
	types map[string]AuditType
	ops   []OperationAudit
}

// auditDocsOf reads every contract's audit types and operations.
var auditDocsOf = sync.OnceValue(func() auditDocs {
	docs, err := fs.Glob(FS, "capabilities/*/openapi.yml")
	if err != nil {
		panic(err)
	}
	docs = append([]string{"core/openapi.yml", "plugin/openapi.yml"}, docs...)
	out := auditDocs{types: map[string]AuditType{}}
	for _, d := range docs {
		src, err := fs.ReadFile(FS, d)
		if err != nil {
			panic(err)
		}
		var doc struct {
			Types []AuditType                     `yaml:"x-kigumi-audit-types"`
			Paths map[string]map[string]yaml.Node `yaml:"paths"`
		}
		if err := yaml.Unmarshal(src, &doc); err != nil {
			panic(fmt.Sprintf("%s: %v", d, err)) // embedded at build time; tests catch it
		}
		owner := path.Base(path.Dir(d))
		for _, t := range doc.Types {
			t.Owner = owner
			if _, dup := out.types[t.Type]; dup {
				panic(fmt.Sprintf("%s: audit type %s is declared twice", d, t.Type))
			}
			out.types[t.Type] = t
		}
		for p, item := range doc.Paths {
			for method, node := range item {
				if !slices.Contains([]string{"get", "put", "post", "delete", "patch"}, method) {
					continue
				}
				var op struct {
					ID        string               `yaml:"operationId"`
					Audit     *OperationAudit      `yaml:"x-kigumi-audit"`
					Exempt    string               `yaml:"x-kigumi-audit-exempt"`
					Responses map[string]yaml.Node `yaml:"responses"`
				}
				if err := node.Decode(&op); err != nil {
					panic(fmt.Sprintf("%s: %s %s: %v", d, method, p, err))
				}
				a := OperationAudit{}
				if op.Audit != nil {
					a = *op.Audit
				}
				a.Owner, a.Method, a.Path, a.OperationID, a.Exempt = owner, strings.ToUpper(method), p, op.ID, op.Exempt
				a.Responses = slices.Sorted(maps.Keys(op.Responses))
				out.ops = append(out.ops, a)
			}
		}
	}
	slices.SortFunc(out.ops, func(a, b OperationAudit) int {
		return strings.Compare(a.Owner+" "+a.Path+" "+a.Method, b.Owner+" "+b.Path+" "+b.Method)
	})
	return out
})

// ContractAuditType is the audit type t a contract declares, if one does.
func ContractAuditType(t string) (AuditType, bool) {
	a, ok := auditDocsOf().types[t]
	return a, ok
}

// ContractAuditTypes lists every audit type the contracts declare, by type.
func ContractAuditTypes() []AuditType {
	var out []AuditType
	for _, t := range auditDocsOf().types {
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b AuditType) int { return strings.Compare(a.Type, b.Type) })
	return out
}

// OperationAudits lists what every operation of core, the plugin protocol
// and the capabilities says of the audit trail, GETs that say nothing
// included, by owner and path.
func OperationAudits() []OperationAudit {
	return slices.Clone(auditDocsOf().ops)
}

// AuditPrefix is what the names of an owner's audit types start with:
// core. for core, and a capability's name without the version and a dot,
// as its permissions' (EventPrefix).
func AuditPrefix(owner string) string {
	if owner == "core" {
		return "core."
	}
	return EventPrefix(owner)
}
