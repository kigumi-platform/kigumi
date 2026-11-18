package catalog_test

import (
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/spec/catalog"
)

func compileSelector(t *testing.T) *catalog.Schema {
	t.Helper()
	s, err := catalog.CompileSelector()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// selectorFields are D1's fields: a field added to the schema must be added
// here, and so to the docs, which are made from the schema.
var selectorFields = []string{"kinds", "types", "lifecycles", "tiers", "namespaces", "names", "tags", "labels",
	"annotations", "owners", "systems", "environments", "relations", "fields", "problems", "groupDepth", "not", "filter"}

// The selector schema compiles, names exactly the selector's fields in
// order, and describes each, as the reference is made from the descriptions.
func TestSelectorSchema(t *testing.T) {
	compileSelector(t)
	var doc struct {
		Properties yaml.Node `yaml:"properties"`
		Extra      any       `yaml:"additionalProperties"`
		Examples   []any     `yaml:"examples"`
	}
	b, err := catalog.FS.ReadFile("selector.yml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	var got []string
	for i := 0; i+1 < len(doc.Properties.Content); i += 2 {
		name := doc.Properties.Content[i].Value
		got = append(got, name)
		var f struct {
			Description string `yaml:"description"`
		}
		if err := doc.Properties.Content[i+1].Decode(&f); err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(f.Description) == "" {
			t.Errorf("selector field %s has no description", name)
		}
	}
	if !slices.Equal(got, selectorFields) {
		t.Errorf("selector.yml has fields %v, want %v", got, selectorFields)
	}
	if doc.Extra != false {
		t.Errorf("additionalProperties = %v, want false", doc.Extra)
	}
	if len(doc.Examples) < 6 {
		t.Errorf("%d examples, want at least 6", len(doc.Examples))
	}
}

// Every example in the schema is a valid selector, and each field is shown
// in one.
func TestSelectorExamples(t *testing.T) {
	s := compileSelector(t)
	var doc struct {
		Examples []map[string]any `yaml:"examples"`
	}
	b, _ := catalog.FS.ReadFile("selector.yml")
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	for i, e := range doc.Examples {
		if probs := s.Validate(e); len(probs) > 0 {
			t.Errorf("example %d: %v", i, probs)
		}
		for k := range e {
			used[k] = true
		}
	}
	for _, f := range selectorFields {
		if !used[f] {
			t.Errorf("no example uses %s", f)
		}
	}
}

func TestSelectorValid(t *testing.T) {
	s := compileSelector(t)
	for _, src := range []string{
		`{}`,
		`{owners: [me, my-groups, dev, "group:default/dev"]}`,
		`{owners: [ME]}`,
		`{relations: [{type: hasMember, targets: [me, "user:alice", "user:default/alice"]}]}`,
		`{kinds: [webhook.notify.kigumi, Component]}`,
		`{fields: {"spec.region": "eu-*", "metadata.annotations.kigumi/x": "*", "spec.a.b-c": "1"}}`,
		`{groupDepth: 0}`,
		`{groupDepth: 5}`,
		`{problems: none}`,
		`{not: [{kinds: [api]}]}`,
		`{systems: ["system:default/billing", billing, "Me"]}`,
	} {
		if probs := s.Validate(decode(t, src)); len(probs) > 0 {
			t.Errorf("%s: %v", src, probs)
		}
	}
}

func TestSelectorInvalid(t *testing.T) {
	s := compileSelector(t)
	list := func(n int, item string) string {
		return "[" + strings.TrimSuffix(strings.Repeat(item+",", n), ",") + "]"
	}
	for name, src := range map[string]string{
		"unknown field":           `{kind: [component]}`,
		"unknown field in not":    `{not: [{tag: [x]}]}`,
		"nested not":              `{not: [{not: [{kinds: [api]}]}]}`,
		"nested not empty":        `{not: [{not: []}]}`,
		"more than 20 not":        `{not: ` + list(21, "{}") + `}`,
		"me in systems":           `{systems: [me]}`,
		"my-groups in systems":    `{systems: [my-groups]}`,
		"me in environments":      `{environments: [me]}`,
		"me in kinds":             `{kinds: [me, "bad kind"]}`,
		"kind with a colon":       `{kinds: ["group:default/dev"]}`,
		"bad ref":                 `{owners: ["a b"]}`,
		"relation target no kind": `{relations: [{type: hasMember, targets: [alice]}]}`,
		"relation no targets":     `{relations: [{type: hasMember, targets: []}]}`,
		"relation no type":        `{relations: [{targets: [me]}]}`,
		"relation extra":          `{relations: [{type: a, targets: [me], extra: 1}]}`,
		"path outside spec":       `{fields: {"status.phase": "x"}}`,
		"path of kind":            `{fields: {kind: "x"}}`,
		"path to the root":        `{fields: {spec: "x"}}`,
		"path with empty segment": `{fields: {"spec..a": "x"}}`,
		"too many fields":         `{fields: {` + strings.TrimSuffix(strings.Repeat(`"spec.a1": "x",`, 1), ",") + `, ` + manyFields(21) + `}}`,
		"field value not text":    `{fields: {"spec.n": 3}}`,
		"groupDepth 6":            `{groupDepth: 6}`,
		"groupDepth -1":           `{groupDepth: -1}`,
		"groupDepth text":         `{groupDepth: "1"}`,
		"unknown tier":            `{tiers: [prod]}`,
		"unknown problems":        `{problems: some}`,
		"51 kinds":                `{kinds: ` + list(51, "a") + `}`,
		"51 tags":                 `{tags: ` + list(51, `"a"`) + `}`,
		"51 owners":               `{owners: ` + list(51, "me") + `}`,
		"51 relations":            `{relations: ` + list(51, `{type: a, targets: [me]}`) + `}`,
		"51 targets":              `{relations: [{type: a, targets: ` + list(51, "me") + `}]}`,
		"long pattern":            `{names: ["` + strings.Repeat("a", 257) + `"]}`,
		"empty pattern":           `{names: [""]}`,
		"long label value":        `{labels: {a: "` + strings.Repeat("a", 257) + `"}}`,
		"label value not text":    `{labels: {a: [x]}}`,
		"long filter":             `{filter: "` + strings.Repeat("a", 2001) + `"}`,
		"empty filter":            `{filter: ""}`,
		"tags not a list":         `{tags: go}`,
		"not not a list":          `{not: {kinds: [api]}}`,
	} {
		if probs := s.Validate(decode(t, src)); len(probs) == 0 {
			t.Errorf("%s: %s is valid", name, src)
		}
	}
	// The limits are the schema's, not the parser's: the same lists, one
	// shorter, are fine.
	for name, src := range map[string]string{
		"50 kinds":     `{kinds: ` + list(50, "a") + `}`,
		"20 not":       `{not: ` + list(20, "{}") + `}`,
		"256 pattern":  `{names: ["` + strings.Repeat("a", 256) + `"]}`,
		"2000 filter":  `{filter: "` + strings.Repeat("a", 2000) + `"}`,
		"20 fields":    `{fields: {` + manyFields(20) + `}}`,
		"50 relations": `{relations: ` + list(50, `{type: a, targets: [me]}`) + `}`,
	} {
		if probs := s.Validate(decode(t, src)); len(probs) > 0 {
			t.Errorf("%s: %v", name, probs)
		}
	}
}

// manyFields is n distinct field paths with a pattern each, as YAML.
func manyFields(n int) string {
	var parts []string
	for i := range n {
		parts = append(parts, `"spec.f`+strings.Repeat("a", i+1)+`": "x"`)
	}
	return strings.Join(parts, ", ")
}
