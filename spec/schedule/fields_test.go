package schedule

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestFieldsAreTheSchemas checks that the fields the engine reads are the
// schema's, each object's: a field only one knows would be refused by the
// engine though the schema allows it, or allowed and ignored.
func TestFieldsAreTheSchemas(t *testing.T) {
	b, err := os.ReadFile("../catalog/kinds/schedule.yml")
	if err != nil {
		t.Fatal(err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	props := func(n *yaml.Node, path ...string) []string {
		for _, p := range path {
			n = get(get(n, "properties"), p)
			if items := get(n, "items"); items != nil {
				n = items
			}
		}
		var out []string
		ps := get(n, "properties")
		for i := 0; ps != nil && i+1 < len(ps.Content); i += 2 {
			out = append(out, ps.Content[i].Value)
		}
		return out
	}
	root := doc.Content[0]
	for of, path := range map[string][]string{"intervals": {"intervals"}, "times": {"intervals", "times"}, "periods": {"periods"}, "recurrences": {"recurrences"}, "every": {"recurrences", "every"}} {
		if got := props(root, path...); !slices.Equal(got, fields[of]) {
			t.Errorf("%s: schema %v, engine %v", of, got, fields[of])
		}
	}
	for typ, path := range map[reflect.Type][]string{
		reflect.TypeFor[spec]():           nil,
		reflect.TypeFor[intervalSpec]():   {"intervals"},
		reflect.TypeFor[timeRange]():      {"intervals", "times"},
		reflect.TypeFor[periodSpec]():     {"periods"},
		reflect.TypeFor[recurrenceSpec](): {"recurrences"},
		reflect.TypeFor[everySpec]():      {"recurrences", "every"},
	} {
		var tags []string
		for f := range typ.Fields() {
			tags = append(tags, strings.Split(f.Tag.Get("json"), ",")[0])
		}
		want := slices.DeleteFunc(props(root, path...), func(p string) bool { return p == "owner" }) // the catalog's
		if !slices.Equal(tags, want) {
			t.Errorf("%s: fields %v, schema %v", typ, tags, want)
		}
	}
}

func get(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}
