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

// reference is the entity reference, with kigumi's other docs, and
// referenceDir holds its pages of their own.
const (
	reference    = "../../docs/catalog-entities.md"
	referenceDir = "../../docs/catalog-entities/"
)

var kinds = []string{"Component", "Instance", "API", "Resource", "Environment", "System", "Domain", "Group", "User", "ServiceAccount", "Workflow", "Documentation", "Schedule", "Repository", "SecretStore"}

const generated = "<!-- Made from spec/catalog's schemas, examples/*.yaml and readme_test.go by `go test ./catalog -update` in spec/. Edit those, not this file. -->\n"

// pages are the reference's pages, by file, made from the schemas, the
// examples and the prose here.
func pages(t *testing.T) map[string]string {
	return map[string]string{
		reference:                       generated + entitiesPage(t),
		referenceDir + "workflow.md":    generated + workflowPage(t),
		referenceDir + "selectors.md":   generated + selectorPage(t),
		referenceDir + "other-kinds.md": generated + otherKinds,
	}
}

// The entity reference is made from the schemas and the examples: a change
// to either without it fails here. go test ./catalog -update writes it.
func TestReadme(t *testing.T) {
	for file, want := range pages(t) {
		if *update {
			if err := os.MkdirAll(referenceDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(want), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if old, err := os.ReadFile(file); err != nil || string(old) != want {
			t.Errorf("%s is not what the schemas and examples say: run go test ./catalog -update in spec/ (%v)", file, err)
		}
	}
}

func entitiesPage(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	b.WriteString(entitiesIntro)
	entity := load(t, "entity.yml")
	b.WriteString("## Every entity\n\n")
	b.WriteString(example(t, "entity"))
	b.WriteString(fieldsOf(t, "entity"))
	b.WriteString("\n### metadata\n\n")
	b.WriteString(fieldsOf(t, "metadata"))
	b.WriteString("\n### metadata.links\n\nEach link:\n\n")
	b.WriteString(fieldsOf(t, "link"))
	b.WriteString("\n### metadata.annotations\n\nAnnotations are free-form text. Keys that start with `kigumi/` are kigumi's own:\n\n")
	b.WriteString(fieldsOf(t, "annotations"))
	b.WriteString("\n## Kinds\n\n| Kind | What it is |\n|---|---|\n")
	for _, k := range kinds {
		fmt.Fprintf(&b, "| [%s](#%s) | %s |\n", k, strings.ToLower(k), firstSentence(load(t, "kinds/"+strings.ToLower(k)+".yml").Description))
	}
	b.WriteString("\nA catalog can load more: see [other kinds](#other-kinds).\n")
	b.WriteString(relationsSection(t))
	for _, k := range kinds {
		fmt.Fprintf(&b, "\n### %s\n\n%s\n\n", k, catalog.Prose(load(t, "kinds/"+strings.ToLower(k)+".yml").Description))
		if k == "Workflow" {
			b.WriteString("Its fields have a page of their own: [Workflow](catalog-entities/workflow.md).\n")
			continue
		}
		b.WriteString(kindFields(t, k, "####"))
	}
	b.WriteString("\n### Other kinds\n\nPlugins and organizations can add kinds of their own, such as permission-rbac's `Policy`. [Other kinds](catalog-entities/other-kinds.md) explains how to use one and how to add one.\n")
	b.WriteString("\n## Shared shapes\n\nSeveral kinds have fields of these shapes.\n\n### Refs\n\n")
	fmt.Fprintf(&b, "%s\n\nThe tables show which kinds a field may name, such as `ref (group or user)`. The first is the kind of a ref that names none. A ref to another kind is left out, with an error.\n\n", catalog.Prose(entity.Defs["ref"].Description))
	b.WriteString("### repositories\n\n")
	fmt.Fprintf(&b, "%s\n\n", catalog.Prose(entity.Defs["repositories"].Description))
	b.WriteString("```yaml\nspec:\n  repositories:\n    - repository: payments          # repository:<name>\n      path: services/payments-api   # the folder it is in; left out, the whole repository\n    - repository: payments-gitops\n```\n\n")
	b.WriteString(fieldsOf(t, "repositories"))
	b.WriteString("\n### secretRef\n\n")
	fmt.Fprintf(&b, "%s\n\n", catalog.Prose(entity.Defs["secretRef"].Description))
	b.WriteString(fieldsOf(t, "secretRef"))
	b.WriteString(secrets)
	b.WriteString("\n### secretPaths\n\n")
	fmt.Fprintf(&b, "%s\n\n", catalog.Prose(entity.Defs["secretPaths"].Description))
	b.WriteString("```yaml\nspec:\n  secretPaths:\n    - store: payments-prod         # secretstore:<name>\n      path: payments-api\n```\n\n")
	b.WriteString(fieldsOf(t, "secretPaths"))
	b.WriteString("\n### profile\n\nThe `profile` of a User or Group:\n\n")
	b.WriteString(fieldsOf(t, "profile"))
	b.WriteString("\n## Entity selectors\n\nA selector describes a set of entities, such as `{kinds: [component], tags: [go]}`. Its fields and examples are in [Entity selectors](catalog-entities/selectors.md).\n")
	return b.String()
}

// kindFields is a kind's example, the fields of its spec, and those of the
// mappings and lists in it, each under a heading.
func kindFields(t *testing.T, k, heading string) string {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "%sIn `spec`:\n\n%s", example(t, strings.ToLower(k)), fieldsOf(t, k))
	for _, path := range listFields(t, k) {
		fmt.Fprintf(&b, "\n%s %s: %s\n\nEach item of `spec.%s`:\n\n%s", heading, k, path, path, fieldsOf(t, k+"."+path))
	}
	return b.String()
}

// workflowPage is the Workflow's own page: its parts in the order people
// meet them, each the fields of one path of the schema.
func workflowPage(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "\n# Workflow\n\n%s\n\n%s", catalog.Prose(load(t, "kinds/workflow.yml").Description), workflowIntro)
	b.WriteString("## spec\n\n" + fieldsOf(t, "Workflow"))
	said := map[string]bool{}
	for _, s := range workflowSections {
		said[s.path] = true
		fmt.Fprintf(&b, "\n%s %s\n\n%s:\n\n%s", s.heading, s.title, s.lead, fieldsOf(t, "Workflow."+s.path))
	}
	for _, path := range listFields(t, "Workflow") {
		if !said[path] {
			t.Errorf("workflowSections has no %s", path)
		}
	}
	b.WriteString("\n## Globs\n\nA trigger's branches, tags, paths and labels are globs.\n\n")
	fmt.Fprintf(&b, "%s\n\n%s", catalog.Prose(load(t, "kinds/workflow.yml").Defs["globs"].Description), fieldsOf(t, "Workflow.globs"))
	b.WriteString("\nEach of these is checked against the matcher every plugin uses:\n\n")
	b.WriteString(globTable())
	b.WriteString("\n## Examples\n\nTogether, these have every field. They are checked against the schema.\n\n")
	b.WriteString(strings.TrimRight(example(t, "workflow"), "\n") + "\n")
	return b.String()
}

var workflowSections = []struct{ heading, title, lead, path string }{
	{"##", "Form pages", "Each item of `spec.steps`", "steps"},
	{"##", "Form fields", "Each value of `spec.fields`", "field"},
	{"###", "Picker fields", "`picker` of a form field", "field.picker"},
	{"##", "Suspend", "`spec.suspend`", "suspend"},
	{"##", "Deployment", "`spec.deployment`", "deployment"},
	{"##", "Triggers", "Each item of `spec.triggers`", "triggers"},
	{"###", "Repository changes", "`repository` of a trigger", "triggers.repository"},
	{"####", "Pushes", "`repository.push`", "triggers.repository.push"},
	{"####", "Pull requests", "`repository.pullRequest`", "triggers.repository.pullRequest"},
	{"####", "Tags", "`repository.tag`", "triggers.repository.tag"},
	{"####", "Images", "`repository.image`", "triggers.repository.image"},
	{"###", "Another Workflow's runs", "`workflowRun` of a trigger", "triggers.workflowRun"},
	{"###", "Tools' events", "`event` of a trigger", "triggers.event"},
}

const workflowIntro = `` + "`" + "`" + "`" + `yaml
apiVersion: kigumi/v1
kind: Workflow
metadata: {name: restart-service}
spec:
  owner: platform
  engine: workflow-dagu         # the engine plugin, by its name in kigumi.yml
  workflow: restart-service     # its name in the engine
  targets:                      # people can start it from a service's page
    - {kinds: [component], types: [service]}
  prefill:
    SERVICE: "{name}"
` + "`" + "`" + "`" + `

[Examples](#examples) at the end show every field: a form, a deploy, and a build with triggers.

`

const entitiesIntro = `
# Catalog entities

An entity is one thing in the catalog, such as a service, a team or a database. You describe it in a YAML file, such as ` + "`" + `catalog-info.yaml` + "`" + `, next to your code:

` + "`" + "`" + "`" + `yaml
apiVersion: kigumi/v1
kind: Component
metadata:
  name: payments
spec:
  owner: dev
` + "`" + "`" + "`" + `

This page is the reference of every field. Each kind starts with an example that has all of its fields.

- [Every entity](#every-entity): the fields all kinds share
- [Kinds](#kinds): what each kind is for, its ` + "`" + `spec` + "`" + `, and [how they connect](#how-kinds-connect)
- [Workflow](catalog-entities/workflow.md): its form, triggers and deployments
- [Entity selectors](catalog-entities/selectors.md): how to describe a set of entities
- [Other kinds](catalog-entities/other-kinds.md): how to use or add a kind that is not built in
- [Shared shapes](#shared-shapes): refs, repositories, secrets and profiles

Good to know:

- Fields the schemas don't name are allowed, and kept as written.
- Backstage files (` + "`" + `apiVersion: backstage.io/v1alpha1` + "`" + ` or ` + "`" + `v1beta1` + "`" + `) are read as they are. kigumi's own is ` + "`" + `kigumi/v1` + "`" + `.
- The schemas are [entity.yml](../spec/catalog/entity.yml), for what every kind shares, and [kinds/](../spec/catalog/kinds), one for each kind's ` + "`" + `spec` + "`" + `. The examples are in [examples/](../spec/catalog/examples), checked against them.

## Check your files

**In your editor.** You get completion, these descriptions on hover, and errors as you type. It needs the YAML language server, such as in the YAML support of VS Code or JetBrains.

1. Run ` + "`" + `kigumi catalog schema > catalog.schema.json` + "`" + `.
2. Put this on the first line of your file: ` + "`" + `# yaml-language-server: $schema=./catalog.schema.json` + "`" + `

For a tool that works with one kind, ` + "`" + `kigumi catalog schema --kind Component` + "`" + ` prints the schema of that kind alone.

**In CI.** ` + "`" + `kigumi catalog validate` + "`" + ` also finds what a schema can't:

- a ref or an entity selector that names a kind it can't
- a name given twice
- with ` + "`" + `--server` + "`" + `, what the plugins that own a kind check, such as a selector's ` + "`" + `filter` + "`" + `

`

const secrets = `
A field that names a secret holds one, such as a Repository's ` + "`" + `spec.credentials.read` + "`" + `. In your own kind's schema, use its URL, ` + "`" + `https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/secretRef` + "`" + `. The catalog then finds it as in a built-in kind.

**Never write a secret in the catalog.** An entity that seems to hold one is not loaded. So it is not shown, kept in history or sent on. The catalog looks everywhere in the entity for such things as:

- a private key
- a GitHub, GitLab or Slack token
- an AWS access key
- a password in a URL

The problem names the field, never the value. Remove the secret from the file, rotate it, and name where it is kept instead.
`

// selectorPage is the entity selector's reference, made from selector.yml:
// its examples, its description and tables of its fields.
func selectorPage(t *testing.T) string {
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
	fmt.Fprintf(&out, "\n# Entity selectors\n\n%s\n\nThis one selects the production services written in Go:\n\n```yaml\nkinds: [component]\ntypes: [service]\nlifecycles: [production]\ntags: [go]\n```\n\n", catalog.Prose(load(t, "selector.yml").Description))
	out.WriteString("You meet selectors in plugins' config (`match`), in a Workflow's `targets` and in the catalog's API. The schema is [selector.yml](../../spec/catalog/selector.yml), for YAML or JSON.\n\n## Fields\n\n")
	out.WriteString(fieldsOf(t, "selector"))
	out.WriteString("\n### relations\n\nEach item of `relations`:\n\n")
	out.WriteString(fieldsOf(t, "selector.relations"))
	out.WriteString("\n## Examples\n\nEach of these is checked against the schema.\n\n")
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
# Other kinds

Fifteen [kinds](../catalog-entities.md#kinds) are built in. A plugin or an organization can add its own, such as permission-rbac's ` + "`" + `Policy` + "`" + `.

**Before you add a kind,** check whether a built-in one fits. A database is a ` + "`" + `Resource` + "`" + ` with the ` + "`" + `type` + "`" + ` ` + "`" + `database` + "`" + `: every field that names resources can name it, with nothing to load.

## Use one

Each added kind belongs to a **group**, as in Kubernetes. The group is a DNS name its owner has, such as ` + "`" + `acme.com` + "`" + `. kigumi's own plugins use ` + "`" + `*.kigumi` + "`" + `. Two groups may each have a ` + "`" + `Policy` + "`" + `, and a catalog loads both.

A document gives the group and version in ` + "`" + `apiVersion` + "`" + `:

` + "`" + "`" + "`" + `yaml
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: guard, namespace: kigumi-system}
spec: {}
` + "`" + "`" + "`" + `

### Load it

The plugin that reads the kind ships its schema. permission-rbac's are in its ` + "`" + `schemas/` + "`" + ` folder.

| Where | How |
|---|---|
| The catalog | The catalog plugin's ` + "`" + `extraKindSchemas` + "`" + `. It then checks the kind's entities, and makes relations from their ref fields. |
| CI | ` + "`" + `kigumi catalog validate --extra-kind-schemas <dir>` + "`" + ` |
| Editors | ` + "`" + `kigumi catalog schema --extra-kind-schemas <dir>` + "`" + `. Add ` + "`" + `--kind ticket` + "`" + ` for one kind. |

` + "`" + `kigumi catalog schema --server <url>` + "`" + ` prints the schema that a running kigumi applies.

### Name it in a ref

Write the kind with its group: ` + "`" + `ticket.tickets.acme.com:default/t-1` + "`" + `. The catalog always answers it that way.

In a file you can leave the group out, as in ` + "`" + `ticket:t-1` + "`" + `. The catalog then takes the first of these:

1. the built-in kind of that name
2. the kind of that name in the group of the schema or document the ref is written in
3. the kind of the one loaded group that has it

When several groups have it, the ref is a problem that names the choices. So installing another group's kind never changes what a group's own files mean.

## Add one

A kind is a JSON Schema of its ` + "`" + `spec` + "`" + `, in YAML or JSON. Write one schema for each version:

` + "`" + "`" + "`" + `yaml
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
` + "`" + "`" + "`" + `

| Keyword | Meaning |
|---|---|
| ` + "`" + `x-kigumi-kind` + "`" + ` | The kind. |
| ` + "`" + `x-kigumi-api-version` + "`" + ` | Its group and version. |
| ` + "`" + `x-kigumi-icon` + "`" + ` | The [icon](#icon-and-colour) of its entities. |
| ` + "`" + `x-kigumi-ref-targets` + "`" + ` | Built-in or other kinds' fields that [may name it](#let-other-kinds-name-it). |

The schema can use its own ` + "`" + `$defs` + "`" + `, and the [shared shapes](../catalog-entities.md#shared-shapes) by their URL, as ` + "`" + `owner` + "`" + ` does above.

### Ref fields

A field with ` + "`" + `x-kigumi-default-kind` + "`" + ` holds refs, like ` + "`" + `owner` + "`" + ` of a built-in kind. It holds one ref, or a list when it is an array or ` + "`" + `$defs/refs` + "`" + `.

| Keyword | Meaning |
|---|---|
| ` + "`" + `x-kigumi-default-kind` + "`" + ` | The kind of a ref that names none. |
| ` + "`" + `x-kigumi-allowed-kinds` + "`" + ` | The kinds its refs may name. Without it, any. |
| ` + "`" + `x-kigumi-relation` + "`" + ` | The relation it makes from the entity. |
| ` + "`" + `x-kigumi-inverse-relation` + "`" + ` | The relation it makes back. |
| ` + "`" + `x-kigumi-ref-literals` + "`" + ` | Reserved values that are not refs, such as ` + "`" + `["*"]` + "`" + ` for everyone. They are kept as written and make no relation. A literal must not read as a ref. |

A ref field can be at any depth: in a mapping, in each item of a list of mappings, in each value of a map (` + "`" + `additionalProperties` + "`" + `), or in the schema's own ` + "`" + `$defs` + "`" + `. A policy's ` + "`" + `routes[].activeDuring` + "`" + ` is one. Problems and relations name the place, such as ` + "`" + `spec.routes[1].activeDuring` + "`" + `.

### Let other kinds name it

A built-in kind's ref fields take only the kinds they allow. With ` + "`" + `x-kigumi-ref-targets` + "`" + `, your kind asks to be allowed too:

` + "`" + "`" + "`" + `yaml
x-kigumi-kind: Database
x-kigumi-api-version: data.acme.com/v1
x-kigumi-ref-targets:
  component: [dependsOn]
  resource: [dependsOn]
` + "`" + "`" + "`" + `

A component can now depend on ` + "`" + `database:payments-db` + "`" + `, and gets the usual relations. Where your kind isn't loaded, that ref is a problem, like any ref to a kind that isn't allowed.

You can name fields of any kind. Each must have ` + "`" + `x-kigumi-allowed-kinds` + "`" + `: a field that allows any kind takes yours already.

### Icon and colour

Choose one of kigumi's icons, such as ` + "`" + `x-kigumi-icon: shield` + "`" + `. They are listed in ` + "`" + `spec.Icons` + "`" + ` and drawn in ui-shell's docs/icons. Another name is an error when the schema loads. Without an icon, the entities show a plain dot.

You can't choose the colour. The catalog gives each group one of a few muted colours, never a built-in kind's. A group's kinds share it, and their icons tell them apart.

The operator can set both, by kind or by group, with ` + "`" + `kindStyles` + "`" + ` in the catalog's config.
`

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

// fieldsOf is a table of fields, then what does not fit its cells.
func fieldsOf(t *testing.T, name string) string {
	t.Helper()
	more, err := catalog.FieldDetails(name)
	if err != nil {
		t.Fatal(err)
	}
	return table(t, name) + more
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
		"Schedule":                 "| `timezone` | text | The IANA time zone its times and dates are in. Examples: `Asia/Tokyo`, `Europe/Stockholm`, `UTC`. Required. |",
		"Schedule.intervals":       "| `daysOfMonth` | list of text or integers |",
		"Schedule.intervals.times": "| `start` | text | A time of day, `HH:MM`. Required. |",
		"Schedule.periods":         "| `title` | text | What it is, such as `New Year's Day`. |",
		"entity":                   "| `kind` | text |",
	} {
		if got := table(t, name); !strings.Contains(got, want) {
			t.Errorf("%s: want %q in\n%s", name, want, got)
		}
	}
	// A list or mapping example is left out of the cell, and so is what follows
	// the first paragraph of a description, which FieldDetails has.
	if got := table(t, "Schedule"); strings.Contains(got, "Examples: ``") || strings.Contains(got, "weekdays: ") {
		t.Errorf("an example that is no value:\n%s", got)
	}
	details, err := catalog.FieldDetails("Schedule.intervals")
	if err != nil || !strings.Contains(details, "**`times`**\n\nA range can't cross midnight.") || strings.Contains(table(t, "Schedule.intervals"), "midnight") {
		t.Errorf("details %v:\n%s", err, details)
	}
	for _, name := range []string{"Schedule.owner", "Schedule.intervals.nope", "Nope.x"} {
		if _, err := catalog.FieldTable(name); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}
