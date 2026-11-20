package catalog_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/spec/catalog"
)

// The README shows a whole document of every built-in kind, from
// examples/<kind>.yaml, and of every entity, from examples/entity.yaml.
// Each must be valid and have every field its schema names, so it stays
// whole as the schemas change, and no field they do not, so a typo is
// not shown as a field.
func TestExamples(t *testing.T) {
	sch, err := core.Compile()
	if err != nil {
		t.Fatal(err)
	}
	// What every document has: apiVersion, kind and metadata.
	every := fieldSet{paths: map[string]bool{}}
	every.walk(t, "entity.yml", schemaNode(t, "entity.yml"), "", nil, "spec")
	for _, k := range append([]string{"entity"}, kinds...) {
		name := strings.ToLower(k)
		docs := exampleDocs(t, name)
		if len(docs) == 0 {
			t.Errorf("examples/%s.yaml has no document", name)
			continue
		}
		want := fieldSet{paths: map[string]bool{}}
		if k == "entity" {
			want.walk(t, "entity.yml", schemaNode(t, "entity.yml"), "", nil, "spec")
		} else {
			want.walk(t, "kinds/"+name+".yml", schemaNode(t, "kinds/"+name+".yml"), "spec.", nil, "")
		}
		have := map[string]bool{}
		for i, doc := range docs {
			if k != "entity" && doc.Content[0].Kind == yaml.MappingNode && kindOf(doc) != k {
				t.Errorf("examples/%s.yaml #%d: kind %s, want %s", name, i, kindOf(doc), k)
			}
			if _, probs := core.Decode(doc.Content[0]); len(probs) > 0 {
				t.Errorf("examples/%s.yaml #%d: %q", name, i, probs)
			}
			var v any
			if err := doc.Decode(&v); err != nil {
				t.Fatal(err)
			}
			if probs := sch.Validate(v); len(probs) > 0 {
				t.Errorf("examples/%s.yaml #%d: %v", name, i, probs)
			}
			fields(v, "", have)
		}
		for p := range want.paths {
			if !have[p] {
				t.Errorf("examples/%s.yaml has no %s", name, p)
			}
		}
		for p := range have {
			known := want.paths[p] || want.open(p) || p == "spec"
			if strings.HasPrefix(p, "spec.") {
				known = known || k == "entity" // the kind's, shown on its own
			} else {
				known = known || every.paths[p] || every.open(p)
			}
			if !known {
				t.Errorf("examples/%s.yaml has %s, which the schema does not name", name, p)
			}
		}
	}
}

func exampleDocs(t *testing.T, name string) []*yaml.Node {
	t.Helper()
	b, err := os.ReadFile("examples/" + name + ".yaml")
	if err != nil {
		t.Fatal(err)
	}
	var out []*yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(b))
	for {
		var n yaml.Node
		if err := dec.Decode(&n); errors.Is(err, io.EOF) {
			return out
		} else if err != nil {
			t.Fatalf("examples/%s.yaml: %v", name, err)
		}
		out = append(out, &n)
	}
}

func kindOf(doc *yaml.Node) string {
	var d struct{ Kind string }
	_ = doc.Decode(&d)
	return d.Kind
}

func schemaNode(t *testing.T, file string) map[string]any {
	t.Helper()
	b, err := catalog.FS.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := yaml.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// fieldSet is the fields a schema names, as paths such as spec.steps[].title,
// and the paths whose fields are anyone's, such as metadata.labels.
type fieldSet struct {
	paths map[string]bool
	free  []string
}

func (f *fieldSet) open(p string) bool {
	return slices.ContainsFunc(f.free, func(free string) bool { return strings.HasPrefix(p, free+".") || strings.HasPrefix(p, free+"[].") })
}

// walk adds the fields of node, a schema in file, at prefix. It follows
// $refs to the file's $defs and to entity.yml's, once on each path; skip is
// a top-level field left out. Annotations are anyone's: kigumi's own are
// for the entities they are about, not every example.
func (f *fieldSet) walk(t *testing.T, file string, node map[string]any, prefix string, seen []string, skip string) {
	if ref, _ := node["$ref"].(string); ref != "" {
		if strings.HasSuffix(ref, "selector.yml") {
			// An entity selector, whose fields selector_test.go shows.
			f.free = append(f.free, strings.TrimSuffix(prefix, "."))
			return
		}
		target, def, _ := strings.Cut(ref, "#/$defs/")
		if target != "" {
			file = "entity.yml"
		}
		if def == "annotations" {
			f.free = append(f.free, strings.TrimSuffix(prefix, "."))
			return
		}
		if slices.Contains(seen, file+def) {
			// The shape again, as a match's not: named where it was first.
			f.free = append(f.free, strings.TrimSuffix(prefix, "."))
			return
		}
		defs, _ := schemaNode(t, file)["$defs"].(map[string]any)
		d, ok := defs[def].(map[string]any)
		if !ok {
			t.Fatalf("%s: no $defs/%s", file, def)
		}
		f.walk(t, file, d, prefix, append(seen, file+def), skip)
	}
	if _, ok := node["additionalProperties"].(map[string]any); ok && prefix != "" {
		f.free = append(f.free, strings.TrimSuffix(prefix, "."))
	}
	if items, ok := node["items"].(map[string]any); ok && prefix != "" {
		f.walk(t, file, items, strings.TrimSuffix(prefix, ".")+"[].", seen, "")
	}
	props, _ := node["properties"].(map[string]any)
	for k, v := range props {
		if k == skip {
			continue
		}
		f.paths[prefix+k] = true
		sub, _ := v.(map[string]any)
		if sub["type"] == nil && sub["$ref"] == nil && sub["properties"] == nil {
			// Any value, kept as written, such as metadata.access.
			f.free = append(f.free, prefix+k)
			continue
		}
		f.walk(t, file, sub, prefix+k+".", seen, "")
	}
}

// fields adds the paths of v's fields at prefix to out.
func fields(v any, prefix string, out map[string]bool) {
	switch v := v.(type) {
	case map[string]any:
		for k, sub := range v {
			out[prefix+k] = true
			fields(sub, prefix+k+".", out)
		}
	case []any:
		for _, sub := range v {
			fields(sub, strings.TrimSuffix(prefix, ".")+"[].", out)
		}
	}
}
