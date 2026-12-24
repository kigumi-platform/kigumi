package catalog_test

import (
	"os"
	"reflect"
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
	"annotations", "owners", "systems", "environments", "within", "relations", "fields", "problems", "groupDepth", "not", "filter"}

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
		`{kinds: [outgoingwebhook.notify.kigumi, Component]}`,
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

// The extension contract's Match is selector.yml copied in, as OpenAPI files
// do not reference other files' schemas: the same fields and definitions,
// whatever the description says. A change to the selector must be made in
// both.
func TestExtensionMatchIsSelector(t *testing.T) {
	b, err := catalog.FS.ReadFile("selector.yml")
	if err != nil {
		t.Fatal(err)
	}
	var sel map[string]any
	if err := yaml.Unmarshal(b, &sel); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../capabilities/catalog-entity-ui.v1/openapi.yml")
	if err != nil {
		t.Fatal(err)
	}
	var api struct {
		Components struct {
			Schemas map[string]any `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(raw, &api); err != nil {
		t.Fatal(err)
	}
	renamed := map[string]string{"pattern": "SelectorPattern", "kind": "SelectorKind", "ref": "SelectorRef",
		"refOrUser": "SelectorRefOrUser", "targetRef": "SelectorTargetRef", "kindRef": "SelectorKindRef"}
	// back writes the contract's references as the selector's own.
	var back func(v any) any
	back = func(v any) any {
		switch v := v.(type) {
		case map[string]any:
			out := map[string]any{}
			for k, x := range v {
				if ref, ok := x.(string); ok && k == "$ref" {
					if ref == "#/components/schemas/Match" {
						x = "#"
					}
					for name, to := range renamed {
						if ref == "#/components/schemas/"+to {
							x = "#/$defs/" + name
						}
					}
					out[k] = x
					continue
				}
				out[k] = back(x)
			}
			return out
		case []any:
			out := make([]any, len(v))
			for i, x := range v {
				out[i] = back(x)
			}
			return out
		}
		return v
	}
	match, ok := api.Components.Schemas["Match"].(map[string]any)
	if !ok {
		t.Fatal("the contract has no Match schema")
	}
	if d, _ := match["description"].(string); !strings.Contains(d, "viewer") && !strings.Contains(d, "user who is looking") {
		t.Error("Match's description does not say the catalog evaluates it for the viewer")
	}
	want := map[string]any{}
	for k, v := range sel {
		switch k {
		case "$schema", "$id", "title", "description", "examples", "$defs":
		default:
			want[k] = v
		}
	}
	got := back(match).(map[string]any)
	delete(got, "description")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the contract's Match differs from selector.yml:\n got %v\nwant %v", got, want)
	}
	defs, _ := sel["$defs"].(map[string]any)
	for name, def := range defs {
		have, ok := api.Components.Schemas[renamed[name]]
		if !ok {
			t.Errorf("the contract has no %s for the selector's $defs/%s", renamed[name], name)
			continue
		}
		if !reflect.DeepEqual(back(have), def) {
			t.Errorf("the contract's %s differs from selector.yml's $defs/%s", renamed[name], name)
		}
	}
	if len(defs) != len(renamed) {
		t.Errorf("selector.yml has %d $defs, this test knows %d", len(defs), len(renamed))
	}
}

// A rule-like kind of another group, whose spec holds a selector by URL
// and, under a $def, a list of them.
const watchKind = `
x-kigumi-kind: Watch
x-kigumi-api-version: watch.acme.com/v1
type: object
properties:
  match: { $ref: https://kigumi.sadman.xyz/schemas/catalog/selector.yml }
  more: { $ref: "#/$defs/more" }
$defs:
  more:
    type: array
    items: { allOf: [{ $ref: https://kigumi.sadman.xyz/schemas/catalog/selector.yml }] }
`

// A second group's Watch, so a group-less watch is of two groups.
const otherWatchKind = `
x-kigumi-kind: Watch
x-kigumi-api-version: watch.other.io/v1
type: object
`

// SelectorProblems finds every selector the kind's schema says its spec
// holds, built in or not, and names each kind the set does not load, or
// cannot tell the group of, by its path; kinds the set resolves, and what
// the schema reports, are not its.
func TestSelectorProblems(t *testing.T) {
	var kinds []catalog.Kind
	for _, src := range []string{watchKind, otherWatchKind} {
		k, err := catalog.ParseKind([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, k)
	}
	set, err := catalog.NewKindSet(kinds...)
	if err != nil {
		t.Fatal(err)
	}
	doc := func(s string) any {
		var v any
		if err := yaml.Unmarshal([]byte(s), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	workflow := doc(`
apiVersion: kigumi/v1
kind: Workflow
metadata: {name: w}
spec:
  engine: e
  workflow: w
  targets:
    - {kinds: [component, compnent]}
    - {kinds: [Component], not: [{kinds: [watch.watch.acme.com, nope.acme.com]}]}
  fields:
    B: {entity: {kinds: [watch]}}
    A: {entity: {kinds: [Group, "not a kind"]}}
`)
	want := []string{
		`spec.targets[0].kinds[1]: unknown kind "compnent"; as written it selects nothing`,
		`spec.targets[1].not[0].kinds[1]: unknown kind "nope.acme.com"; as written it selects nothing`,
		`spec.fields.B.entity.kinds[0]: kind "watch" is in 2 groups: write watch.watch.acme.com or watch.watch.other.io; as written it selects nothing`,
	}
	got := strings.Join(problemStrings(set.SelectorProblems(workflow)), "\n")
	if got != strings.Join(want, "\n") {
		t.Errorf("Workflow:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	watch := doc(`
apiVersion: watch.acme.com/v1
kind: Watch
metadata: {name: w}
spec:
  match: {kinds: [workflow, ticket]}
  more: [{kinds: [user]}, {kinds: [Ticket]}]
`)
	want = []string{
		`spec.match.kinds[1]: unknown kind "ticket"; as written it selects nothing`,
		`spec.more[1].kinds[0]: unknown kind "Ticket"; as written it selects nothing`,
	}
	if got := problemStrings(set.SelectorProblems(watch)); !slices.Equal(got, want) {
		t.Errorf("Watch: %q, want %q", got, want)
	}
	// Without the kinds loaded, a Watch is not read, and the Workflow's
	// watch.acme.com is unknown.
	if got := (*catalog.KindSet)(nil).SelectorProblems(watch); len(got) != 0 {
		t.Errorf("Watch without its kind: %v", got)
	}
	if got := problemStrings((*catalog.KindSet)(nil).SelectorProblems(workflow)); len(got) != 4 || !strings.HasPrefix(got[1], "spec.targets[1].not[0].kinds[0]") {
		t.Errorf("Workflow with the built-in kinds only: %q", got)
	}
}

func problemStrings(ps []catalog.Problem) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.String()
	}
	return out
}
