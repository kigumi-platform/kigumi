package catalog

import (
	"io/fs"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestBuiltinKeywordsPrefixed: the built-in kinds' schemas and the shared
// shapes use kigumi's keywords by their x-kigumi- names, as an extra
// kind's must.
func TestBuiltinKeywordsPrefixed(t *testing.T) {
	err := fs.WalkDir(FS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := FS.ReadFile(p)
		if err != nil {
			return err
		}
		var n yaml.Node
		if yaml.Unmarshal(b, &n) != nil {
			return nil
		}
		found := map[string]bool{}
		oldKeys(&n, found)
		for k := range found {
			t.Errorf("%s uses %s", p, k)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
