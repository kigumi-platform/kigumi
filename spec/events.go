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

// EventType is an event type a capability's contract declares
// (x-kigumi-events): every provider of the capability may publish it, by
// listing it in its manifest's events.provides, and a watcher subscribes to
// it once to hear every provider. Its name starts with the capability's
// without the version, such as workflow.run.changed.v1 of workflow.v1, so
// the contract, not a plugin, owns it, as a Kubernetes API group owns its
// resources whichever controller writes them.
type EventType struct {
	Capability  string         `yaml:"-" json:"-"`
	Type        string         `yaml:"type" json:"type"`
	Description string         `yaml:"description" json:"description"`
	Visibility  string         `yaml:"visibility" json:"visibility,omitempty"`
	Schema      map[string]any `yaml:"schema" json:"schema,omitempty"`
	// Export lets the type's events leave kigumi, through a plugin
	// kigumi.yml lets export events; nil keeps them inside.
	Export *EventExport `yaml:"export" json:"export,omitempty"`
}

// EventExport says how a type's events may leave kigumi, to a tool outside
// it, such as a webhook a team subscribes: who may have one is who holds
// Permission on one of the entities it is about (Entities); the other
// entities it names (Refs) are left out for whoever may not read them.
// The publisher declares it, for it knows what its data says: everything
// in an exportable event's data is for whoever holds Permission on its
// entities.
type EventExport struct {
	// Entities is where the entities an event is about are: subject, its
	// subject a full entity ref; or data.<field>, a field of its data
	// holding a full ref or a list of them.
	Entities string `yaml:"entities" json:"entities"`
	// Refs are other fields of its data, data.<field>, holding a full
	// entity or identity ref, or a list of them.
	Refs []string `yaml:"refs" json:"refs,omitempty"`
	// Permission is what whoever has an event needs on one of its
	// entities; catalog.entity.read when left out.
	Permission string `yaml:"permission" json:"permission,omitempty"`
}

// ExportSubject is EventExport.Entities for events about their subject.
const ExportSubject = "subject"

// DefaultExportPermission is an EventExport's permission when it names
// none.
const DefaultExportPermission = "catalog.entity.read"

// Perm is the permission whoever has an event needs on its entities.
func (x *EventExport) Perm() string {
	if x.Permission == "" {
		return DefaultExportPermission
	}
	return x.Permission
}

// ExportField is the data field a path data.<field> names, if it does.
func ExportField(path string) (string, bool) {
	f, ok := strings.CutPrefix(path, "data.")
	return f, ok && f != "" && !strings.Contains(f, ".")
}

// Check answers what is wrong with x for events whose data schema is
// schema: its paths name fields of refs the schema has, and its permission
// is one resource names (answering its resource type, ok false for none
// known), checked on catalog entities.
func (x *EventExport) Check(schema map[string]any, resource func(permission string) (string, bool)) []string {
	var out []string
	props, _ := schema["properties"].(map[string]any)
	field := func(what, path string) {
		f, ok := ExportField(path)
		if !ok {
			out = append(out, fmt.Sprintf("%s: %q must be data.<field>", what, path))
			return
		}
		p, _ := props[f].(map[string]any)
		switch p["type"] {
		case "string":
		case "array":
			if it, _ := p["items"].(map[string]any); it["type"] != "string" {
				out = append(out, fmt.Sprintf("%s: data.%s must be a list of text", what, f))
			}
		default:
			out = append(out, fmt.Sprintf("%s: data.%s must be a text field or a list of text in the schema", what, f))
		}
	}
	switch {
	case x.Entities == "":
		out = append(out, "entities: required: subject, or data.<field>")
	case x.Entities != ExportSubject:
		field("entities", x.Entities)
	}
	for i, r := range x.Refs {
		field(fmt.Sprintf("refs[%d]", i), r)
		if slices.Index(x.Refs, r) < i || r == x.Entities {
			out = append(out, fmt.Sprintf("refs[%d]: %s is named twice", i, r))
		}
	}
	if res, ok := resource(x.Perm()); !ok {
		out = append(out, fmt.Sprintf("permission: %s is not a declared permission", x.Perm()))
	} else if res != "catalog-entity" {
		out = append(out, fmt.Sprintf("permission: %s is not checked on catalog entities", x.Perm()))
	}
	return out
}

// contractEvents is every contract's x-kigumi-events, by type.
var contractEvents = sync.OnceValue(func() map[string]EventType {
	docs, err := fs.Glob(FS, "capabilities/*/openapi.yml")
	if err != nil {
		panic(err)
	}
	out := map[string]EventType{}
	for _, d := range docs {
		src, err := fs.ReadFile(FS, d)
		if err != nil {
			panic(err)
		}
		var doc struct {
			Events []EventType `yaml:"x-kigumi-events"`
		}
		if err := yaml.Unmarshal(src, &doc); err != nil {
			panic(fmt.Sprintf("%s: %v", d, err)) // embedded at build time; tests catch it
		}
		capability := path.Base(path.Dir(d))
		for _, t := range doc.Events {
			t.Capability = capability
			if _, dup := out[t.Type]; dup {
				panic(fmt.Sprintf("%s: event type %s is declared twice", d, t.Type))
			}
			out[t.Type] = t
		}
	}
	return out
})

// ContractEventType is the event type t a contract declares, if one does.
func ContractEventType(t string) (EventType, bool) {
	e, ok := contractEvents()[t]
	return e, ok
}

// ContractEventTypes lists every type the contracts declare, by type.
func ContractEventTypes() []EventType {
	var out []EventType
	for _, t := range contractEvents() {
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b EventType) int { return strings.Compare(a.Type, b.Type) })
	return out
}

// EventPrefix is what the names of a capability's event types start with:
// its name without the version and a dot, such as workflow. for
// workflow.v1.
func EventPrefix(capability string) string {
	if i := strings.LastIndex(capability, ".v"); i > 0 {
		capability = capability[:i]
	}
	return capability + "."
}
