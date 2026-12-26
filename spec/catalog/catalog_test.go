package catalog_test

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/spec/catalog"
)

func compile(t *testing.T) *catalog.Schema {
	t.Helper()
	s, err := core.Compile()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func decode(t *testing.T, src string) any {
	t.Helper()
	var v any
	if err := yaml.Unmarshal([]byte(src), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// Every kind has a schema, and entity.yml uses each.
func TestKinds(t *testing.T) {
	names, err := fs.Glob(catalog.FS, "kinds/*.yml")
	if err != nil || len(names) != 15 {
		t.Fatalf("%v %v", names, err)
	}
	entity, _ := catalog.FS.ReadFile("entity.yml")
	for _, n := range names {
		if !strings.Contains(string(entity), "$ref: "+n+" }") {
			t.Errorf("entity.yml does not use %s", n)
		}
	}
}

// Documents as the catalog's docs write them fit, Backstage's included.
func TestValid(t *testing.T) {
	s := compile(t)
	for _, src := range []string{
		`
apiVersion: kigumi/v1
kind: Component
metadata:
  name: payments
  title: Payments Service
  labels: {env: prod}
  annotations:
    kigumi/created-by: user:default/alice
    kigumi/synced-at.auth-oidc: 2026-11-01T09:00:00Z
  tags: [go]
  links:
    - {url: "https://github.com/acme/payments", title: Source, icon: git-branch, type: repo}
  access:
    - {role: owner-handle, permissions: [catalog.entity.update]}
spec:
  type: service
  lifecycle: production
  owner: dev
  system: billing
  dependsOn: [ledger, resource:payments-db]
  providesApis: [payments-api]
  consumesApis: [ledger-api]
  custom: {kept: as written}`,
		`
apiVersion: backstage.io/v1alpha1
kind: API
metadata: {name: payments-api}
spec:
  type: openapi
  owner: group:default/dev
  definition: {openapi: 3.1.0}`,
		`{apiVersion: kigumi/v1, kind: Resource, metadata: {name: payments-db}, spec: {type: database, owner: dev, dependsOn: [resource:pg-cluster]}}`,
		`{apiVersion: kigumi/v1, kind: System, metadata: {name: billing}, spec: {owner: dev, domain: commerce}}`,
		`{apiVersion: kigumi/v1, kind: Domain, metadata: {name: commerce}, spec: {owner: dev}}`,
		`{apiVersion: kigumi/v1, kind: Group, metadata: {name: dev, annotations: {kigumi/idp-group.auth-oidc: "0a1b,2c3d"}}, spec: {type: team, profile: {displayName: Dev}, parent: engineering, members: [alice]}}`,
		`{apiVersion: kigumi/v1, kind: User, metadata: {name: alice}, spec: {profile: {displayName: Alice, email: alice@example.com}, memberOf: [admins]}}`,
		`
apiVersion: kigumi/v1
kind: Workflow
metadata: {name: restart-service}
spec:
  type: cicd
  owner: dev
  engine: workflow-dagu
  workflow: restart-service
  targets:
    - {kinds: [component], types: [service], not: [{annotations: {"kigumi/managed-by": "*"}}]}
  prefill: {SERVICE: "{name}", ENV: "{labels.env}"}
  labels: {service: "{values.SERVICE}"}
  steps:
    - {title: Service, fields: [SERVICE, ENV]}`,
		`{apiVersion: kigumi/v1, kind: Documentation, metadata: {name: receipts-runbook}, spec: {type: runbook, owner: dev, source: "fs:handbook/receipts", documents: [receipts, system:shop]}}`,
		`{apiVersion: kigumi/v1, kind: Schedule, metadata: {name: business-hours}, spec: {owner: dev, timezone: Asia/Tokyo, intervals: [{weekdays: ["monday:friday"], times: [{start: "09:00", end: "18:00"}]}], periods: [{start: 2027-01-01, title: "New Year's Day"}]}}`,
		`{apiVersion: kigumi/v1, kind: Role, metadata: {name: admin}, spec: {anything: [goes]}}`,
	} {
		if probs := s.Validate(decode(t, src)); len(probs) > 0 {
			t.Errorf("%s\n%v", src, probs)
		}
	}
}

// What does not fit is reported at its place.
func TestInvalid(t *testing.T) {
	s := compile(t)
	for src, want := range map[string]string{
		`{kind: Component, metadata: {name: a}}`:                                                                                                               "missing property 'apiVersion'",
		`{apiVersion: v2, kind: Component, metadata: {name: a}}`:                                                                                               "apiVersion: value must be one of",
		`{apiVersion: kigumi/v1, kind: component, metadata: {name: a}}`:                                                                                        "kind: ",
		`{apiVersion: kigumi/v1, kind: Component, metadata: {name: Payments}}`:                                                                                 "metadata.name: ",
		`{apiVersion: kigumi/v1, kind: Component, metadata: {name: a, namespace: "a b"}}`:                                                                      "metadata.namespace: ",
		`{apiVersion: kigumi/v1, kind: Component, metadata: {name: a, labels: {env: 1}}}`:                                                                      "metadata.labels.env: got number, want string",
		`{apiVersion: kigumi/v1, kind: Component, metadata: {name: a, links: [{url: "ftp://x"}]}}`:                                                             "metadata.links[0].url: ",
		`{apiVersion: kigumi/v1, kind: Component, metadata: {name: a, links: [{url: "https://u:p@x"}]}}`:                                                       "metadata.links[0].url: ",
		`{apiVersion: kigumi/v1, kind: Component, metadata: {name: a, links: [{url: "https://x", icon: rocket2}]}}`:                                            "metadata.links[0].icon: ",
		`{apiVersion: kigumi/v1, kind: Component, metadata: {name: a, annotations: {kigumi/synced-at.auth-oidc: yesterday}}}`:                                  "kigumi/synced-at.auth-oidc: ",
		`{apiVersion: kigumi/v1, kind: Component, metadata: {name: a}, spec: {owner: "Dev Team!"}}`:                                                            "spec.owner: ",
		`{apiVersion: kigumi/v1, kind: Component, metadata: {name: a}, spec: {dependsOn: ledger}}`:                                                             "spec.dependsOn: got string, want array",
		`{apiVersion: kigumi/v1, kind: Component, metadata: {name: a}, spec: [x]}`:                                                                             "spec: got array, want object",
		`{apiVersion: kigumi/v1, kind: User, metadata: {name: a}, spec: {memberOf: [1]}}`:                                                                      "spec.memberOf[0]: got number, want string",
		`{apiVersion: kigumi/v1, kind: Workflow, metadata: {name: a}, spec: {engine: workflow-dagu}}`:                                                          "missing property 'workflow'",
		`{apiVersion: kigumi/v1, kind: Workflow, metadata: {name: a}, spec: {engine: x, workflow: y, steps: [{title: t}]}}`:                                    "spec.steps[0]: missing property 'fields'",
		`{apiVersion: kigumi/v1, kind: Workflow, metadata: {name: a}, spec: {engine: x, workflow: y, targets: [{not: [{kinds: component}]}]}}`:                 "spec.targets[0].not[0].kinds: got string, want array",
		`{apiVersion: kigumi/v1, kind: Workflow, metadata: {name: a}, spec: {engine: x, workflow: y, suspend: true}}`:                                          "spec.suspend: got boolean, want object",
		`{apiVersion: kigumi/v1, kind: Workflow, metadata: {name: a}, spec: {engine: x, workflow: y, suspend: {reason: r}}}`:                                   "missing property 'enabled'",
		`{apiVersion: kigumi/v1, kind: Workflow, metadata: {name: a}, spec: {engine: x, workflow: y, suspend: {enabled: true, until: "2026-12-01T09:00:00"}}}`: "spec.suspend.until: ",
		`{apiVersion: kigumi/v1, kind: Workflow, metadata: {name: a}, spec: {engine: x, workflow: y, suspend: {enabled: true, reason: ""}}}`:                   "spec.suspend.reason: ",
		`{apiVersion: kigumi/v1, kind: Workflow, metadata: {name: a}, spec: {engine: x, workflow: y, suspend: {enabled: true, hold: 1}}}`:                      "additional properties 'hold' not allowed",
		`{apiVersion: kigumi/v1, kind: Documentation, metadata: {name: a}, spec: {source: handbook}}`:                                                          "spec.source: ",
		`{apiVersion: kigumi/v1, kind: Schedule, metadata: {name: a}, spec: {owner: dev}}`:                                                                     "missing property 'timezone'",
		`{apiVersion: kigumi/v1, kind: Schedule, metadata: {name: a}, spec: {timezone: UTC}}`:                                                                  "missing property 'owner'",
		`{apiVersion: kigumi/v1, kind: Schedule, metadata: {name: a}, spec: {owner: dev, timezone: UTC, intervals: [{weekday: [monday]}]}}`:                    "spec.intervals[0]: additional properties 'weekday' not allowed",
	} {
		probs := s.Validate(decode(t, src))
		var got []string
		for _, p := range probs {
			got = append(got, p.String())
		}
		if !strings.Contains(strings.Join(got, "\n"), want) {
			t.Errorf("%s: want %q in\n%s", src, want, strings.Join(got, "\n"))
		}
	}
}

// The bundle is one document: every kind under $defs and no $ref out of it.
func TestBundle(t *testing.T) {
	b, err := core.Bundle("")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		ID   string         `json:"$id"`
		Defs map[string]any `json:"$defs"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.ID != "" {
		t.Errorf("$id %q: an editor reads the bundle from where it is", doc.ID)
	}
	for _, k := range catalog.Kinds {
		if doc.Defs[k] == nil {
			t.Errorf("no $defs.%s", k)
		}
	}
	for _, m := range regexp.MustCompile(`"\$ref": "([^"]*)"`).FindAllStringSubmatch(string(b), -1) {
		if !strings.HasPrefix(m[1], "#/$defs/") {
			t.Errorf("$ref %q leaves the bundle", m[1])
		}
	}
	if !strings.Contains(string(b), `"$ref": "#/$defs/Workflow/$defs/field"`) {
		t.Error("Workflow's own $defs not reached at their place in the bundle")
	}
	if !strings.Contains(string(b), `"$ref": "#/$defs/Selector"`) || !strings.Contains(string(b), `"Selector": {`) {
		t.Error("the entity selector Workflow refers to is not in the bundle")
	}
}

// A kind's bundle checks that kind's entities and takes no other kind.
func TestBundleKind(t *testing.T) {
	b, err := core.Bundle("workflow")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Title string
		Defs  map[string]any `json:"$defs"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"description": "Must be `+"`Workflow`"+`: this schema is for Workflow entities only."`) {
		t.Error("kind's description does not say it must be Workflow")
	}
	if doc.Title != "kigumi catalog entity: Workflow" || doc.Defs["Workflow"] == nil || doc.Defs["Component"] != nil || doc.Defs["ref"] == nil {
		t.Errorf("title %q, $defs %v", doc.Title, slices.Sorted(maps.Keys(doc.Defs)))
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("workflow.json", inst); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("workflow.json")
	if err != nil {
		t.Fatal(err)
	}
	check := func(src string) error {
		v, err := jsonschema.UnmarshalJSON(strings.NewReader(src))
		if err != nil {
			t.Fatal(err)
		}
		return s.Validate(v)
	}
	if err := check(`{"apiVersion": "kigumi/v1", "kind": "Workflow", "metadata": {"name": "w"}, "spec": {"engine": "dagu", "workflow": "x"}}`); err != nil {
		t.Errorf("a Workflow: %v", err)
	}
	if check(`{"apiVersion": "kigumi/v1", "kind": "Workflow", "metadata": {"name": "w"}, "spec": {}}`) == nil {
		t.Error("a Workflow without its spec's required fields fits")
	}
	if check(`{"apiVersion": "kigumi/v1", "kind": "Component", "metadata": {"name": "c"}}`) == nil {
		t.Error("a Component fits the Workflow schema")
	}
	if _, err := core.Bundle("Role"); err == nil || !strings.Contains(err.Error(), `unknown kind "Role"`) {
		t.Errorf("Role: %v", err)
	}
}

const ticketKind = `
x-kigumi-kind: Ticket
x-kigumi-api-version: tickets.acme.com/v1
type: object
required: [queue]
properties:
  queue: { type: string, description: Where tickets go. }
  owner: { $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/ref" }
  priority: { $ref: "#/$defs/priority" }
$defs:
  priority: { enum: [low, high] }
`

// A kind that is not built in brings its schema: its entities are checked
// against it, by its own $defs and entity.yml's.
func TestExtraKind(t *testing.T) {
	k, err := catalog.ParseKind([]byte(ticketKind))
	if err != nil || k.Name != "Ticket" {
		t.Fatalf("%+v %v", k, err)
	}
	set := kindSet(t, ticketKind)
	s, err := set.Compile()
	if err != nil {
		t.Fatal(err)
	}
	ticket := func(spec string) any {
		return decode(t, "apiVersion: tickets.acme.com/v1\nkind: Ticket\nmetadata: {name: t}\nspec: "+spec)
	}
	if p := s.Validate(ticket(`{queue: ops, owner: "group:default/dev", priority: high}`)); len(p) > 0 {
		t.Errorf("a ticket: %v", p)
	}
	for spec, want := range map[string]string{
		`{owner: dev}`:                 "spec: missing property 'queue'",
		`{queue: ops, priority: soon}`: "spec.priority:",
		`{queue: ops, owner: "a b"}`:   "spec.owner:",
	} {
		if p := s.Validate(ticket(spec)); len(p) != 1 || !strings.HasPrefix(p[0].String(), want) {
			t.Errorf("%s: %v, want %s", spec, p, want)
		}
	}
	// Without its schema, its documents are not entities.
	if p := compile(t).Validate(ticket(`{queue: ops}`)); len(p) != 1 || !strings.HasPrefix(p[0].String(), "apiVersion:") {
		t.Errorf("no schema: %v", p)
	}

	b, err := set.Bundle("ticket")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"const": "Ticket"`) || strings.Contains(string(b), `"Component":`) || !strings.Contains(string(b), `"$ref": "#/$defs/Ticket.tickets.acme.com.v1/$defs/priority"`) {
		t.Errorf("Ticket's bundle: %.400s", b)
	}
}

func TestParseKind(t *testing.T) {
	for src, want := range map[string]string{
		"type: object":          "no x-kigumi-kind",
		"x-kigumi-kind: ticket": `x-kigumi-kind "ticket": want a name such as Policy`,
		"x-kigumi-kind: Group2\nx-kigumi-api-version: g.acme.com/v1\nitems: {$ref: other.yml}": "$ref other.yml",
		"[":   "did not find expected node content",
		"- a": "not a mapping",
		"x-kigumi-kind: Hook\nx-kigumi-api-version: g.acme.com/v1\nx-kigumi-icon: rocket-ship":  "x-kigumi-icon: want one of kigumi's icons",
		"x-kind: Hook\nx-api-version: g.acme.com/v1\nproperties: {to: {x-default-kind: group}}": "x-api-version is now x-kigumi-api-version, x-default-kind is now x-kigumi-default-kind, x-kind is now x-kigumi-kind",
	} {
		if _, err := catalog.ParseKind([]byte(src)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", src, err, want)
		}
	}
}

// A kind names its icon with x-kigumi-icon.
func TestParseKindIcon(t *testing.T) {
	k, err := catalog.ParseKind([]byte("x-kigumi-kind: Hook\nx-kigumi-api-version: g.acme.com/v1\nx-kigumi-icon: shield\ntype: object"))
	if err != nil || k.Icon != "shield" {
		t.Fatalf("%+v %v", k, err)
	}
}

// The entity contract lists the link icons LinkIcons allows, so editors
// and the decoder agree.
func TestLinkIconsMatchContract(t *testing.T) {
	var doc struct {
		Defs map[string]struct {
			Properties map[string]struct {
				Enum []string `yaml:"enum"`
			} `yaml:"properties"`
		} `yaml:"$defs"`
	}
	b, err := catalog.FS.ReadFile("entity.yml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	got := doc.Defs["link"].Properties["icon"].Enum
	if !slices.Equal(got, catalog.LinkIcons) {
		t.Errorf("entity.yml link icons %v, LinkIcons %v", got, catalog.LinkIcons)
	}
}

const pickerKind = `
x-kigumi-kind: Picker
x-kigumi-api-version: pickers.acme.com/v1
type: object
properties:
  match:
    $ref: https://kigumi.sadman.xyz/schemas/catalog/selector.yml
    required: [kinds]
`

// A kind's schema may refer to the entity selector for a field: its
// documents are checked against the selector, in the bundle too.
func TestExtraKindSelector(t *testing.T) {
	s, err := kindSet(t, pickerKind).Compile()
	if err != nil {
		t.Fatal(err)
	}
	picker := func(spec string) any {
		return decode(t, "apiVersion: pickers.acme.com/v1\nkind: Picker\nmetadata: {name: p}\nspec: "+spec)
	}
	for _, spec := range []string{`{match: {kinds: [component], tags: [go], not: [{lifecycles: [deprecated]}]}}`} {
		if p := s.Validate(picker(spec)); len(p) > 0 {
			t.Errorf("%s: %v", spec, p)
		}
	}
	for spec, want := range map[string]string{
		`{match: {tags: [go]}}`:                                       "spec.match: missing property 'kinds'",
		`{match: {kinds: [component], tiers: [live]}}`:                "spec.match.tiers[0]:",
		`{match: {kinds: [component], not: [{not: [{kinds: [x]}]}]}}`: "spec.match.not[0]",
		`{match: {kinds: [component], colour: red}}`:                  "spec.match:",
	} {
		if p := s.Validate(picker(spec)); len(p) == 0 || !strings.HasPrefix(p[0].String(), want) {
			t.Errorf("%s: %v, want %s", spec, p, want)
		}
	}
	b, err := kindSet(t, pickerKind).Bundle("picker")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"$ref": "#/$defs/Selector"`) || !strings.Contains(string(b), `"Selector": {`) || strings.Contains(string(b), "selector.yml") {
		t.Errorf("Picker's bundle: %.300s", b)
	}
}

// A Workflow's targets and entity fields are entity selectors, in the
// bundle and in the Workflow's own bundle; a field's also has kinds.
func TestWorkflowSelectors(t *testing.T) {
	workflow := func(spec string) any {
		return decode(t, "apiVersion: kigumi/v1\nkind: Workflow\nmetadata: {name: w}\nspec: {engine: dagu, workflow: x, "+spec+"}")
	}
	s := compile(t)
	for _, spec := range []string{
		`targets: [{kinds: [component], tiers: [production], owners: [my-groups], not: [{lifecycles: [deprecated]}]}]`,
		`fields: {TEAM: {entity: {kinds: [group], relations: [{type: hasMember, targets: [me]}], groupDepth: 1}}}`,
		`fields: {SVC: {entity: {kinds: [component], problems: no-errors, fields: {spec.region: "eu-*"}}, multiple: true, maxItems: 3}}`,
		`fields: {ENV: {entity: {kinds: [environment]}, requires: workflows.field.use}}`,
		`fields: {SVC: {entity: {kinds: [component]}, where: {owners: ["{values.TEAM}"], systems: ["{spec.system}"], relations: [{type: dependsOn, targets: ["{values.DB}"]}], labels: {env: "{values.ENV}"}}}}`,
		`fields: {REGION: {picker: {source: picker-static/regions, params: {cloud: "{spec.cloud}", tier: [a, b]}, depends: [ENV]}, multiple: true, maxItems: 3}}`,
		`fields: {WINDOW: {picker: {name: maintenance-window}}}`,
		`triggers: [{name: t, serviceAccount: ci, event: {types: [service.deployed], entities: {kinds: [component]}}}]`,
	} {
		if p := s.Validate(workflow(spec)); len(p) > 0 {
			t.Errorf("%s: %v", spec, p)
		}
	}
	for spec, want := range map[string]string{
		`targets: [{tiers: [live]}]`:                                                                   "spec.targets[0].tiers[0]:",
		`targets: [{colour: red}]`:                                                                     "spec.targets[0]:",
		`targets: [{not: [{not: [{kinds: [x]}]}]}]`:                                                    "spec.targets[0].not[0]",
		`fields: {A: {entity: {types: [service]}}}`:                                                    "spec.fields.A.entity: missing property 'kinds'",
		`fields: {A: {entity: {kinds: [user], problems: some}}}`:                                       "spec.fields.A.entity.problems:",
		`fields: {A: {entity: {kinds: [user], owners: [[]]}}}`:                                         "spec.fields.A.entity.owners[0]:",
		`fields: {A: {entity: {kinds: [user]}, match: {kinds: [x]}}}`:                                  "spec.fields.A:",
		`fields: {A: {entity: {kinds: [user]}, requires: Use}}`:                                        "spec.fields.A.requires:",
		`fields: {A: {entity: {kinds: [user]}, requires: use}}`:                                        "spec.fields.A.requires:",
		`fields: {A: {entity: {kinds: [user]}, where: {kinds: [x]}}}`:                                  "spec.fields.A.where:",
		`fields: {A: {entity: {kinds: [user]}, where: {not: [{}]}}}`:                                   "spec.fields.A.where:",
		`fields: {A: {entity: {kinds: [user]}, where: {owners: [[]]}}}`:                                "spec.fields.A.where.owners[0]:",
		`fields: {A: {entity: {kinds: [user]}, where: {relations: [{type: dependsOn, targets: []}]}}}`: "spec.fields.A.where.relations[0].targets:",
		`fields: {A: {}}`: "spec.fields.A:",
		`fields: {A: {entity: {kinds: [user]}, picker: {name: user}}}`:                                                  "spec.fields.A:",
		`fields: {A: {picker: {name: region}, requires: workflows.field.use}}`:                                          "spec.fields.A:",
		`fields: {A: {picker: {name: region}, where: {owners: [x]}}}`:                                                   "spec.fields.A:",
		`fields: {A: {picker: {name: region, params: {cloud: aws}}}}`:                                                   "spec.fields.A.picker:",
		`fields: {A: {picker: {name: region, source: x/y}}}`:                                                            "spec.fields.A.picker:",
		`fields: {A: {picker: {}}}`:                                                                                     "spec.fields.A.picker:",
		`fields: {A: {picker: {source: regions}}}`:                                                                      "spec.fields.A.picker.source:",
		`fields: {A: {picker: {source: x/y, params: {Cloud: a}}}}`:                                                      "'Cloud' does not match",
		`fields: {A: {picker: {source: x/y, params: {cloud: []}}}}`:                                                     "spec.fields.A.picker.params.cloud:",
		`fields: {A: {picker: {source: x/y, depends: [a b]}}}`:                                                          "spec.fields.A.picker.depends[0]:",
		`triggers: [{name: t, serviceAccount: ci, event: {types: [service.exploded]}}]`:                                 "spec.triggers[0].event.types[0]:",
		`triggers: [{name: t, serviceAccount: ci, event: {types: [service.deployed], entities: {colour: red}}}]`:        "spec.triggers[0].event.entities:",
		`triggers: [{name: t, serviceAccount: ci, event: {types: [service.deployed]}, workflowRun: {workflow: w}}]`:     "spec.triggers[0]:",
		`triggers: [{name: t, serviceAccount: ci, event: {types: [service.deployed]}, repository: {ref: r, push: {}}}]`: "spec.triggers[0]:",
	} {
		if p := s.Validate(workflow(spec)); len(p) == 0 || !strings.HasPrefix(p[0].String(), want) {
			t.Errorf("%s: %v, want %s", spec, p, want)
		}
	}
	b, err := core.Bundle("workflow")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"Selector": {`) {
		t.Error("Workflow's bundle has no selector")
	}
	b, err = core.Bundle("component")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"Selector"`) {
		t.Error("Component's bundle holds the selector, which it does not use")
	}
}

// A Workflow field's where selector is an entity selector whose strings are templates:
// it names only fields the selector has, and leaves out exactly the ones that
// make no sense for a template or per run.
func TestWorkflowWhereFields(t *testing.T) {
	props := func(file string, path ...string) []string {
		t.Helper()
		b, err := catalog.FS.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var v any
		if err := yaml.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		for _, k := range path {
			v = v.(map[string]any)[k]
		}
		return slices.Sorted(maps.Keys(v.(map[string]any)))
	}
	where := props("kinds/workflow.yml", "$defs", "field", "properties", "where", "properties")
	selector := props("selector.yml", "properties")
	for _, k := range where {
		if !slices.Contains(selector, k) {
			t.Errorf("where has %s, which an entity selector does not", k)
		}
	}
	var left []string
	for _, k := range selector {
		if !slices.Contains(where, k) {
			left = append(left, k)
		}
	}
	want := []string{"filter", "groupDepth", "kinds", "not", "problems", "tiers"} // within is a where field too
	if !slices.Equal(left, want) {
		t.Errorf("where leaves out %v of the selector's fields, want %v", left, want)
	}
}
