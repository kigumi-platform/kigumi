package spec_test

import (
	"io/fs"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/openapitest"
	"kigumi.sadman.xyz/kigumi/spec"
)

// Every document parses, and every response schema in it compiles, so a
// broken document fails here rather than in a plugin's tests or api-docs.
func TestDocumentsAreValid(t *testing.T) {
	files, err := fs.Glob(spec.FS, "*/*/openapi.yml")
	if err != nil {
		t.Fatal(err)
	}
	core, _ := fs.Glob(spec.FS, "core/openapi.yml")
	for _, name := range append(core, files...) {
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
		if err := d.CompileAll(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
