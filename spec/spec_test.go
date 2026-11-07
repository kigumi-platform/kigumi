package spec_test

import (
	"io/fs"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec"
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
