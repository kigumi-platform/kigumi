package spec_test

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"kigumi.sadman.xyz/kigumi/spec"
)

// Every event type a contract declares is named for its capability, says
// what it means and whose it is, and has a schema that compiles: the
// manifest's rules for a plugin's own types, with the capability in the
// plugin's place.
func TestContractEventTypes(t *testing.T) {
	typeRE := regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*)+\.v[1-9][0-9]*$`)
	all := spec.ContractEventTypes()
	if len(all) == 0 {
		t.Fatal("no contract declares an event type")
	}
	for _, e := range all {
		if !typeRE.MatchString(e.Type) || len(e.Type) > 128 {
			t.Errorf("%s (%s): not an event type", e.Type, e.Capability)
		}
		if !strings.HasPrefix(e.Type, spec.EventPrefix(e.Capability)) {
			t.Errorf("%s: must start with %s, its capability %s", e.Type, spec.EventPrefix(e.Capability), e.Capability)
		}
		if n := utf8.RuneCountInString(e.Description); n < 1 || n > 200 {
			t.Errorf("%s: description of %d characters, 1 to 200", e.Type, n)
		}
		if e.Visibility != "plugins" && e.Visibility != "browser" {
			t.Errorf("%s: visibility %q, plugins or browser", e.Type, e.Visibility)
		}
		if got, ok := spec.ContractEventType(e.Type); !ok || got.Capability != e.Capability {
			t.Errorf("%s: not found by its type", e.Type)
		}
		if e.Schema == nil {
			continue
		}
		// A property that is not a schema, as YAML makes of a comma in
		// a flow mapping, would compile and allow anything.
		props, _ := e.Schema["properties"].(map[string]any)
		for k, v := range props {
			if p, ok := v.(map[string]any); !ok || p["type"] == nil {
				t.Errorf("%s: property %s is not a schema with a type", e.Type, k)
			}
			if p, ok := v.(map[string]any); ok {
				for kw, x := range p {
					if x == nil {
						t.Errorf("%s: property %s has %q with no value: quote a description with a comma", e.Type, k, kw)
					}
				}
			}
		}
		raw, _ := json.Marshal(e.Schema)
		doc, err := jsonschema.UnmarshalJSON(strings.NewReader(string(raw)))
		c := jsonschema.NewCompiler()
		c.UseLoader(jsonschema.SchemeURLLoader{})
		if err == nil {
			err = c.AddResource("kigumi:///events/"+e.Type+".json", doc)
		}
		if err == nil {
			_, err = c.Compile("kigumi:///events/" + e.Type + ".json")
		}
		if err != nil {
			t.Errorf("%s: schema: %v", e.Type, err)
		}
	}
	if _, ok := spec.ContractEventType("workflow.run.changed.v1"); !ok {
		t.Error("workflow.v1 declares workflow.run.changed.v1")
	}
}

// A contract type that may leave kigumi names its entities and refs by
// fields its schema has, and a contract permission on catalog entities.
func TestContractEventExports(t *testing.T) {
	contractResource := func(name string) (string, bool) {
		p, ok := spec.ContractPermission(name)
		return p.Resource, ok
	}
	n := 0
	for _, e := range spec.ContractEventTypes() {
		if e.Export == nil {
			continue
		}
		n++
		for _, msg := range e.Export.Check(e.Schema, contractResource) {
			t.Errorf("%s: export.%s", e.Type, msg)
		}
	}
	if n == 0 {
		t.Error("no contract event type may leave kigumi")
	}
}

func TestEventExportCheck(t *testing.T) {
	schema := map[string]any{"properties": map[string]any{
		"repositories": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"entity":       map[string]any{"type": "string"},
		"count":        map[string]any{"type": "integer"},
	}}
	res := func(p string) (string, bool) {
		switch p {
		case "catalog.entity.read":
			return "catalog-entity", true
		case "scm.event.read":
			return "", true
		}
		return "", false
	}
	for name, c := range map[string]struct {
		x    spec.EventExport
		want string
	}{
		"subject":       {spec.EventExport{Entities: "subject"}, ""},
		"list and ref":  {spec.EventExport{Entities: "data.repositories", Refs: []string{"data.entity"}}, ""},
		"none":          {spec.EventExport{}, "entities: required"},
		"not data":      {spec.EventExport{Entities: "id"}, `entities: "id" must be data.<field>`},
		"nested":        {spec.EventExport{Entities: "data.a.b"}, "must be data.<field>"},
		"missing field": {spec.EventExport{Entities: "data.nope"}, "data.nope must be a text field"},
		"number":        {spec.EventExport{Entities: "data.count"}, "data.count must be a text field"},
		"twice":         {spec.EventExport{Entities: "data.entity", Refs: []string{"data.entity"}}, "named twice"},
		"unknown perm":  {spec.EventExport{Entities: "subject", Permission: "x.y.read"}, "x.y.read is not a declared permission"},
		"global perm":   {spec.EventExport{Entities: "subject", Permission: "scm.event.read"}, "not checked on catalog entities"},
	} {
		got := strings.Join(c.x.Check(schema, res), "; ")
		if c.want == "" && got != "" || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestEventPrefix(t *testing.T) {
	for in, want := range map[string]string{"workflow.v1": "workflow.", "deployment-source.v1": "deployment-source.", "catalog-entity-ui.v12": "catalog-entity-ui."} {
		if got := spec.EventPrefix(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}
