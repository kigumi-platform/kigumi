package plugintest

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const configManifest = `{"apiVersion":"kigumi/v1","name":"p","version":"1","configSchema":{"description":"d","type":"object","properties":{
	"refresh":{"description":"d","type":"string"},
	"page":{"description":"d","type":"object","properties":{"layouts":{"description":"d","type":"array","items":{"description":"d","type":"object","properties":{"name":{"description":"d","type":"string"}}}},
		"deep":{"description":"d","type":"object","properties":{"x":{"description":"d","type":"string"}}}}}}}}`

func TestConfigDocumented(t *testing.T) {
	for _, c := range []struct{ name, readme, want string }{
		{"complete", "# p\n\n## Configuration\n\n| Key | Notes |\n|---|---|\n| `refresh` | |\n| `page.layouts` | items have `name` |\n\n`page` and `page.deep` are objects.\n\n## Next\n", ""},
		{"missing", "## Configuration\n\n| `refresh` | |\n| `page` | |\n| `page.deep` | |\n", "does not document `page.layouts`"},
		{"stale", "## Configuration\n\n| `refresh` | |\n| `page` | |\n| `page.layouts` | |\n| `page.deep` | |\n| `gone` | |\n", "documents `gone`, which the configSchema does not have"},
		{"deep rows are options too", "## Configuration\n\n| `refresh` | |\n| `page` | |\n| `page.layouts` | |\n| `page.layouts[].name` | |\n| `page.deep.x` | |\n`page.deep`\n", ""},
		{"outside the section", "## Configuration\n\n| `refresh` | |\n| `page` | |\n| `page.layouts` | |\n\n## Other\n\n`page.deep`\n", "does not document `page.deep`"},
		{"in the parent's row", "## Configuration\n\n| `refresh` | |\n| `page` | `layouts`, `deep` |\n", ""},
		{"through a child's row", "## Configuration\n\n| `refresh` | |\n| `page.layouts` | |\n| `page.deep` | |\n", ""},
		{"not in another row", "## Configuration\n\n| `refresh` | `layouts` |\n| `page` | `deep` |\n", "does not document `page.layouts`"},
		{"no section", "# p\n", `has no "## Configuration" section`},
	} {
		t.Run(c.name, func(t *testing.T) {
			readme := filepath.Join(t.TempDir(), "README.md")
			if err := os.WriteFile(readme, []byte(c.readme), 0o644); err != nil {
				t.Fatal(err)
			}
			s := New("tok").Config(readme)
			serve(s, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(configManifest))
			}, "GET", "/_kigumi/manifest", nil)
			got := strings.Join(s.configDocumented(), "\n")
			if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
	if got := New("tok").Config("README.md").configDocumented(); len(got) != 1 || !strings.Contains(got[0], "no test fetched the manifest") {
		t.Errorf("without a manifest: %q", got)
	}
}

func TestUndescribed(t *testing.T) {
	schema := map[string]any{"type": "object", "properties": map[string]any{
		"ok":   map[string]any{"type": "string", "description": "d"},
		"bare": map[string]any{"type": "string"},
		"list": map[string]any{"type": "array", "description": "d", "items": map[string]any{
			"properties": map[string]any{"name": map[string]any{"type": "string"}}}},
		"byKey": map[string]any{"type": "object", "description": "d", "additionalProperties": map[string]any{
			"properties": map[string]any{"v": map[string]any{"type": "string"}}}},
		"either": map[string]any{"description": "d", "anyOf": []any{
			map[string]any{"properties": map[string]any{"a": map[string]any{"type": "string"}}},
			map[string]any{"properties": map[string]any{"a": map[string]any{"type": "string"}}}}},
	}}
	got := strings.Join(undescribed(schema, ""), " ")
	if want := "bare byKey.*.v either.a list[].name"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestPermissionVerbs(t *testing.T) {
	s := New("tok")
	if got := s.permissionVerbs(); got != nil {
		t.Errorf("without a manifest: %q", got)
	}
	serve(s, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"apiVersion":"kigumi/v1","name":"p","version":"1","permissions":[
			{"name":"p.things.read","description":"d"},{"name":"p.things.manage","description":"d"},{"name":"p.things.use","description":"d"},{"name":"p.service-accounts.tokens","description":"d"}]}`))
	}, "GET", "/_kigumi/manifest", nil)
	if got := s.permissionVerbs(); len(got) != 1 || !strings.Contains(got[0], `p.service-accounts.tokens ends in "tokens"`) {
		t.Errorf("got %q", got)
	}
}
