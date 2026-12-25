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

var update = flag.Bool("update", false, "write docs/catalog-entities.md from the schemas and examples")

// reference is the entity reference, with kigumi's other docs.
const reference = "../../docs/catalog-entities.md"

var kinds = []string{"Component", "Instance", "API", "Resource", "Environment", "System", "Domain", "Group", "User", "ServiceAccount", "Workflow", "Documentation", "Schedule", "Repository"}

// The entity reference is made from the schemas and the examples: a change
// to either without it fails here. go test ./catalog -update writes it.
func TestReadme(t *testing.T) {
	var b strings.Builder
	b.WriteString(`<!-- Made from spec/catalog's entity.yml, kinds/*.yml and examples/*.yaml by ` + "`go test ./catalog -update`" + ` in spec/. Edit those, not this file. -->

# Catalog entities

What a kigumi catalog entity holds: the contract between the catalog, which reads entity files such as ` + "`catalog-info.yaml`" + `, and everything that reads entities from it. The schemas are [entity.yml](../spec/catalog/entity.yml), for what every kind shares, and [kinds/](../spec/catalog/kinds), one for each built-in kind's ` + "`spec`" + `. Each kind below starts with a whole document that has every field, from [examples/](../spec/catalog/examples), checked against the schemas. A catalog may load other kinds as well, each a group's, such as permission-rbac's ` + "`Policy`" + ` in ` + "`rbac.kigumi`" + ` (see [other kinds](#other-kinds)).

Fields the schemas do not name are allowed and kept as written. Backstage files (` + "`apiVersion: backstage.io/v1alpha1`" + ` or ` + "`v1beta1`" + `) are read as they are; kigumi's own is ` + "`kigumi/v1`" + `.

` + "```yaml" + `
apiVersion: kigumi/v1
kind: Component
metadata:
  name: payments
spec:
  owner: dev
` + "```" + `

In an editor with the YAML language server, such as VS Code's or JetBrains' YAML support, ` + "`kigumi catalog schema > catalog.schema.json`" + ` and a first line of ` + "`# yaml-language-server: $schema=./catalog.schema.json`" + ` give completion, these descriptions on hover and errors as you type. ` + "`kigumi catalog schema --kind Component`" + ` gives the schema of one kind's entities, for tools that work with one kind. ` + "`kigumi catalog validate`" + ` checks what a schema cannot, such as the kinds a ref or an entity selector names and names given twice; with ` + "`--server`" + `, also what the plugins that own a kind check, such as a selector's ` + "`filter`" + `.

`)
	entity := load(t, "entity.yml")
	b.WriteString("## Every entity\n\nEvery entity, of any kind, has these.\n\n")
	b.WriteString(example(t, "entity"))
	b.WriteString(table(t, "entity"))
	b.WriteString("\n### metadata\n\n")
	b.WriteString(table(t, "metadata"))
	b.WriteString("\n### metadata.links\n\nEach link:\n\n")
	b.WriteString(table(t, "link"))
	b.WriteString("\n### metadata.annotations\n\nAnnotations are free-form text. These, with keys starting `kigumi/`, are kigumi's own:\n\n")
	b.WriteString(table(t, "annotations"))
	b.WriteString("\n## Kinds\n\nEach built-in kind, with the fields its entities have under `spec`.\n\n| Kind | What it is |\n|---|---|\n")
	for _, k := range kinds {
		fmt.Fprintf(&b, "| [%s](#%s) | %s |\n", k, strings.ToLower(k), firstSentence(load(t, "kinds/"+strings.ToLower(k)+".yml").Description))
	}
	for _, k := range kinds {
		s := load(t, "kinds/"+strings.ToLower(k)+".yml")
		fmt.Fprintf(&b, "\n### %s\n\n%s\n\n%sIn `spec`:\n\n", k, oneLine(s.Description), example(t, strings.ToLower(k)))
		b.WriteString(table(t, k))
		for _, path := range listFields(t, k) {
			fmt.Fprintf(&b, "\n#### %s: %s\n\nEach item of `spec.%s`:\n\n", k, path, path)
			b.WriteString(table(t, k+"."+path))
		}
		for _, path := range objectFields[k] {
			fmt.Fprintf(&b, "\n#### %s: %s\n\n`spec.%s`:\n\n", k, path, strings.Replace(path, "triggers.", "triggers[].", 1))
			b.WriteString(table(t, k+"."+path))
		}
	}
	b.WriteString(otherKinds)
	b.WriteString("\n## Shared shapes\n\nWhat several kinds' fields hold.\n\n### Refs\n\n")
	fmt.Fprintf(&b, "%s A field that holds refs says which kinds its refs may name, such as `ref (group or user)`: the first is the kind of a ref without one, and a ref to another kind is left out, with an error.\n\n", oneLine(entity.Defs["ref"].Description))
	b.WriteString("### repositories\n\n")
	fmt.Fprintf(&b, "%s Each item of a kind's `spec.repositories`, such as a Component's:\n\n", oneLine(entity.Defs["repositories"].Description))
	b.WriteString(table(t, "repositories"))
	b.WriteString("\n```yaml\nspec:\n  repositories:\n    - repository: payments          # repository:<name>\n      path: services/payments-api   # the folder it is in; left out, the whole repository\n    - repository: payments-gitops\n```\n\n")
	b.WriteString("### secretRef\n\n")
	fmt.Fprintf(&b, "%s A field that names a secret, such as a Repository's `spec.credentials.read`, holds one; another kind's schema names it by its URL, `https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/secretRef`, and the catalog finds it as it finds a built-in kind's.\n\n", oneLine(entity.Defs["secretRef"].Description))
	b.WriteString(table(t, "secretRef"))
	b.WriteString("\nA secret itself is never written in the catalog. An entity with what looks like one anywhere in it, such as a private key, a GitHub, GitLab or Slack token, an AWS access key or a password in a URL, is not loaded, so it is not shown, kept in history or sent on; the problem names the field, never the value. Remove it from the file, rotate it, and name where it is kept instead.\n\n")
	b.WriteString("### globs\n\n")
	fmt.Fprintf(&b, "%s A Workflow trigger's branches, tags and paths are globs:\n\n", oneLine(load(t, "kinds/workflow.yml").Defs["globs"].Description))
	b.WriteString(table(t, "Workflow.globs"))
	b.WriteString("\nEach of these is checked against the matcher every plugin uses:\n\n")
	b.WriteString(globTable())
	b.WriteString("\n")
	b.WriteString("### profile\n\nThe `profile` of a User or Group:\n\n")
	b.WriteString(table(t, "profile"))
	b.WriteString(selectorSection(t))
	got := b.String()
	if *update {
		if err := os.WriteFile(reference, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if old, err := os.ReadFile(reference); err != nil || string(old) != got {
		t.Errorf("docs/catalog-entities.md is not what the schemas and examples say: run go test ./catalog -update in spec/ (%v)", err)
	}
}

// selectorSection is the entity selector's reference, made from
// selector.yml: its description, a table of its fields, of the items of
// relations, and its examples.
func selectorSection(t *testing.T) string {
	t.Helper()
	var doc yaml.Node
	b, err := catalog.FS.ReadFile("selector.yml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	fmt.Fprintf(&out, "\n## Entity selectors\n\nThe schema is [selector.yml](../spec/catalog/selector.yml), for YAML or JSON.\n\n%s\n\n", oneLine(load(t, "selector.yml").Description))
	out.WriteString(table(t, "selector"))
	out.WriteString("\n### relations\n\nEach item of `relations`:\n\n")
	out.WriteString(table(t, "selector.relations"))
	out.WriteString("\n### Examples\n\nEach of these is checked against the schema.\n\n")
	ex := value(doc.Content[0], "examples")
	for _, e := range ex.Content {
		blockStyle(e)
		out.WriteString("```yaml\n")
		enc := yaml.NewEncoder(&out)
		enc.SetIndent(2)
		if err := enc.Encode(e); err != nil {
			t.Fatal(err)
		}
		enc.Close()
		out.WriteString("```\n\n")
	}
	return strings.TrimRight(out.String(), "\n") + "\n"
}

// blockStyle drops the flow style of mappings and lists, so examples written
// compactly in the schema show as plain YAML.
func blockStyle(n *yaml.Node) {
	if n.Kind == yaml.MappingNode || n.Kind == yaml.SequenceNode {
		n.Style = 0
	}
	for _, c := range n.Content {
		blockStyle(c)
	}
}

// example is examples/<name>.yaml as a YAML block.
func example(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("examples/" + name + ".yaml")
	if err != nil {
		t.Fatal(err)
	}
	return "```yaml\n" + strings.TrimRight(string(b), "\n") + "\n```\n\n"
}

const otherKinds = `
### Other kinds

A kind that is not built in is a group's, as in Kubernetes: the plugin or organization that owns it names it with a group, a DNS name it owns (` + "`acme.com`" + `; ` + "`*.kigumi`" + ` for kigumi's own plugins), such as permission-rbac's ` + "`Policy`" + ` in ` + "`rbac.kigumi`" + `. Two groups may each have a ` + "`Policy`" + `; a catalog loads both. Its documents say the group and version in ` + "`apiVersion`" + `:

` + "```yaml" + `
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: guard, namespace: kigumi-system}
spec: {}
` + "```" + `

The kind brings a schema: a JSON Schema of its ` + "`spec`" + `, in YAML or JSON, naming the kind with ` + "`x-kigumi-kind`" + ` and its group and version with ` + "`x-kigumi-api-version`" + `, one schema for each version. It may use the shared shapes below by their URL, such as ` + "`https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/ref`" + `, and its own ` + "`$defs`" + `. The plugin that reads the kind ships it; permission-rbac's are in its ` + "`schemas/`" + `.

` + "```yaml" + `
x-kigumi-kind: Ticket
x-kigumi-api-version: tickets.acme.com/v1
type: object
required: [queue]
properties:
  queue: { type: string, description: Where the tickets go. }
  owner:
    $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/ref"
    x-kigumi-default-kind: group
    x-kigumi-allowed-kinds: [group, user]
    x-kigumi-relation: ownedBy
    x-kigumi-inverse-relation: ownerOf
` + "```" + `

A field with ` + "`x-kigumi-default-kind`" + ` holds refs, as a built-in kind's ` + "`owner`" + ` does: one, or a list when it is an array or ` + "`$defs/refs`" + `. It may be at any depth: in a mapping, or in each item of a list of mappings, such as a policy's ` + "`routes[].activeDuring`" + `, the schema's own ` + "`$defs`" + ` followed; problems and relations name the place, such as ` + "`spec.routes[1].activeDuring`" + `. It names the kind of a ref without one, ` + "`x-kigumi-allowed-kinds`" + ` the kinds its refs may name (any when left out), and ` + "`x-kigumi-relation`" + ` and ` + "`x-kigumi-inverse-relation`" + ` the relations it makes, from the entity and back. A field may also hold reserved values that are not refs, declared with ` + "`x-kigumi-ref-literals`" + `, such as ` + "`[\"*\"]`" + ` for everyone: kept as written, making no relation. A literal must not read as a ref.

Another kind's ref field names only the kinds it allows, built-in ones for a built-in kind. A kind may ask to be named there too, with ` + "`x-kigumi-ref-targets`" + `: the ref fields of each kind that may name it, beyond their ` + "`x-kigumi-allowed-kinds`" + `. The field must have ` + "`x-kigumi-allowed-kinds`" + `; a field that allows any kind names it already.

` + "```yaml" + `
x-kigumi-kind: Database
x-kigumi-api-version: data.acme.com/v1
x-kigumi-ref-targets:
  component: [dependsOn]
  resource: [dependsOn]
` + "```" + `

A component may then depend on ` + "`database:payments-db`" + `, its relations made as for any other target. Without the kind loaded, the ref is a problem, as any ref to a kind not allowed. Before adding a kind for something a built-in kind already is, such as a database, consider a ` + "`Resource`" + ` with its ` + "`type`" + `: every field that names resources names it, with nothing to load.

A kind names the icon that shows its entities with ` + "`x-kigumi-icon`" + `, one of kigumi's icons (` + "`spec.Icons`" + `, drawn in ui-shell's docs/icons), such as ` + "`x-kigumi-icon: shield`" + `; any other name is an error when the schema loads. Without it, its entities show a plain dot. The colour is not the kind's to choose: the catalog gives each group one of a few muted colours, so a group's kinds share a colour and their icons tell them apart, and a group's kinds never take a built-in kind's colour. The operator may set either, by kind or by group, in the catalog's config (` + "`kindStyles`" + `).

A ref names such a kind with its group: ` + "`ticket.tickets.acme.com:default/t-1`" + `, and that is how a catalog answers it, whatever else is installed. A file may leave the group out, ` + "`ticket:t-1`" + `: a built-in kind's name means the built-in kind, then a kind of the group of the schema or document it is written in, then the kind of the one loaded group that has it; when several do, the ref is a problem that names the choices. So installing another group's kind never changes what a group's own files mean.

` + "`kigumi catalog validate --extra-kind-schemas <dir>`" + ` loads the kinds of the schemas in ` + "`<dir>`" + ` and checks their entities against them, and ` + "`kigumi catalog schema --extra-kind-schemas <dir>`" + ` adds them for editors (` + "`--kind ticket`" + ` for one). The catalog plugin loads them with ` + "`extraKindSchemas`" + `: their ref fields make relations and its check operation checks their entities against them; ` + "`kigumi catalog schema --server <url>`" + ` prints the schema a running kigumi applies.
`

// objectFields are the mappings within a kind's list items that get a
// table of their own, beside each list's.
var objectFields = map[string][]string{
	"Workflow": {"triggers.event", "triggers.repository", "triggers.repository.push", "triggers.repository.pullRequest", "triggers.repository.tag"},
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

// listFields are the paths of a kind's list fields whose items are
// mappings it describes, such as intervals and intervals.times, in the
// order the schema lists them.
func listFields(t *testing.T, kind string) []string {
	t.Helper()
	b, err := catalog.FS.ReadFile("kinds/" + strings.ToLower(kind) + ".yml")
	if err != nil {
		t.Fatal(err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	var out []string
	var walk func(obj *yaml.Node, prefix string)
	walk = func(obj *yaml.Node, prefix string) {
		props := value(obj, "properties")
		if props == nil {
			return
		}
		for i := 0; i+1 < len(props.Content); i += 2 {
			items := value(props.Content[i+1], "items")
			if ref := value(items, "$ref"); ref != nil && strings.HasPrefix(ref.Value, "#/$defs/") {
				items = value(value(doc.Content[0], "$defs"), strings.TrimPrefix(ref.Value, "#/$defs/"))
			}
			if value(items, "properties") == nil {
				continue
			}
			path := prefix + props.Content[i].Value
			out = append(out, path)
			walk(items, path+".")
		}
	}
	walk(doc.Content[0], "")
	return out
}

func value(n *yaml.Node, key string) *yaml.Node {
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

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// firstSentence is a description's first sentence, for a summary.
func firstSentence(s string) string {
	s = oneLine(s)
	if i := strings.Index(s, ". "); i >= 0 {
		return s[:i+1]
	}
	return s
}

// TestFieldTable checks the tables of list items, by path, and how values
// of several types, shapes and examples are told.
func TestFieldTable(t *testing.T) {
	for name, want := range map[string]string{
		"Schedule":                 "| `timezone` | text | The IANA time zone its times and dates are in. Such as `Asia/Tokyo`, `Europe/Stockholm`, `UTC`. Required. |",
		"Schedule.intervals":       "| `daysOfMonth` | list of text or integers |",
		"Schedule.intervals.times": "| `start` | text | A time of day, `HH:MM`. Required. |",
		"Schedule.periods":         "| `title` | text | What it is, such as `New Year's Day`. |",
		"entity":                   "| `kind` | text |",
	} {
		if got := table(t, name); !strings.Contains(got, want) {
			t.Errorf("%s: want %q in\n%s", name, want, got)
		}
	}
	// A list or mapping example is left out of the cell.
	if got := table(t, "Schedule"); strings.Contains(got, "Such as ``") || strings.Contains(got, "weekdays: ") {
		t.Errorf("an example that is no value:\n%s", got)
	}
	for _, name := range []string{"Schedule.owner", "Schedule.intervals.nope", "Nope.x"} {
		if _, err := catalog.FieldTable(name); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
