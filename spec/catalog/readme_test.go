package catalog_test

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/spec/catalog"
)

var update = flag.Bool("update", false, "write README.md from the schemas")

var kinds = []string{"Component", "API", "Resource", "System", "Domain", "Group", "User", "Workflow", "Documentation"}

// README.md is made from the schemas: a schema change without it fails
// here. go test ./catalog -update writes it.
func TestReadme(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!-- Made from entity.yml and kinds/*.yml by ` + "`go test ./catalog -update`" + ` in spec/. Edit the schemas, not this file. -->

# Catalog entities

What a kigumi catalog entity holds: the contract between the catalog, which reads entity files such as ` + "`catalog-info.yaml`" + `, and everything that reads entities from it. The schemas are [entity.yml](entity.yml), for what every kind shares, and [kinds/](kinds), one for each built-in kind's ` + "`spec`" + `. A catalog may load other kinds as well, such as permission-rbac's ` + "`Role`" + `; they get what every kind shares only.

Fields the schemas do not name are allowed and kept as written. Backstage files (` + "`apiVersion: backstage.io/v1alpha1`" + ` or ` + "`v1beta1`" + `) are read as they are; kigumi's own is ` + "`kigumi/v1`" + `.

` + "```yaml" + `
apiVersion: kigumi/v1
kind: Component
metadata:
  name: payments
spec:
  owner: dev
` + "```" + `

## Refs

`)
	entity := load(t, "entity.yml")
	fmt.Fprintf(&b, "%s A field that holds refs says which kind a ref without one is, such as `ref (group)`.\n\n", oneLine(entity.Defs["ref"].Description))
	b.WriteString("## metadata\n\nEvery kind has the same `metadata`.\n\n")
	b.WriteString(table(t, "metadata"))
	b.WriteString("\nEach of `links`:\n\n")
	b.WriteString(table(t, "link"))
	b.WriteString("\n## Annotations\n\nAnnotations are free-form text. These, with keys starting `kigumi/`, are kigumi's own:\n\n")
	b.WriteString(table(t, "annotations"))
	b.WriteString("\n## profile\n\nUsers and Groups have a `profile`:\n\n")
	b.WriteString(table(t, "profile"))
	for _, k := range kinds {
		s := load(t, "kinds/"+strings.ToLower(k)+".yml")
		fmt.Fprintf(&b, "\n## %s\n\n%s\n\n", k, oneLine(s.Description))
		b.WriteString(table(t, k))
	}
	got := b.String()
	if *update {
		if err := os.WriteFile("README.md", []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if old, err := os.ReadFile("README.md"); err != nil || string(old) != got {
		t.Errorf("README.md is not what the schemas say: run go test ./catalog -update in spec/ (%v)", err)
	}
}

type schema struct {
	Description string `yaml:"description"`
	Defs        map[string]struct {
		Description string `yaml:"description"`
	} `yaml:"$defs"`
}

func load(t *testing.T, name string) schema {
	t.Helper()
	b, err := catalog.FS.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var s schema
	if err := yaml.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func table(t *testing.T, name string) string {
	t.Helper()
	s, err := catalog.FieldTable(name)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
