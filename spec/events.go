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
