package spec_test

import (
	"io/fs"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/spec"
	"kigumi.sadman.xyz/kigumi/spec/catalog"
	"kigumi.sadman.xyz/kigumi/spec/openapitest"
)

// Every document parses, has operations and passes Lint: its schemas
// compile, its errors have core's shape and its descriptions render. A
// broken document fails here rather than in a plugin's tests or api-docs.
func TestDocuments(t *testing.T) {
	caps, err := fs.Glob(spec.FS, "capabilities/*/openapi.yml")
	if err != nil {
		t.Fatal(err)
	}
	if len(caps) == 0 {
		t.Fatal("no capability contracts")
	}
	for _, name := range append([]string{"core/openapi.yml", "plugin/openapi.yml"}, caps...) {
		b, err := spec.FS.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		d, err := openapitest.Parse(b)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(d.Ops()) == 0 {
			t.Errorf("%s: no operations", name)
		}
		for _, err := range d.Lint() {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// catalog.v1 carries the entity selector as its Selector schema, as OpenAPI
// has no way to name another file's: it must be selector.yml as it is, with
// its local references pointing into the contract. A change to the selector
// is made in selector.yml and copied here.
func TestCatalogSelectorIsTheSchema(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas map[string]any `yaml:"schemas"`
		} `yaml:"components"`
	}
	b, err := spec.FS.ReadFile("capabilities/catalog.v1/openapi.yml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	b, err = catalog.FS.ReadFile("selector.yml")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := yaml.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	delete(want, "$schema")
	delete(want, "$id")
	const at = "#/components/schemas/Selector"
	var rewrite func(v any) any
	rewrite = func(v any) any {
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				if ref, ok := x.(string); ok && k == "$ref" {
					if ref == "#" {
						v[k] = at
					} else if rest, ok := strings.CutPrefix(ref, "#/"); ok {
						v[k] = at + "/" + rest
					}
					continue
				}
				v[k] = rewrite(x)
			}
		case []any:
			for i, x := range v {
				v[i] = rewrite(x)
			}
		}
		return v
	}
	rewrite(want)
	if got := doc.Components.Schemas["Selector"]; !reflect.DeepEqual(got, any(want)) {
		t.Error("catalog.v1's Selector schema differs from spec/catalog/selector.yml")
	}
}
