package catalog_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/spec/catalog"
)

func node(t *testing.T, src string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(src), &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Content[0]
}

// The ref fields with a containment relation are the hierarchy as
// selector.yml's within describes it; a new one is a change to it.
func TestContainment(t *testing.T) {
	var got []string
	for _, f := range catalog.RefFields {
		if slices.Contains(catalog.Containment, f.Relation) {
			got = append(got, f.Kind+"."+f.Name+" "+f.Relation)
		}
	}
	slices.Sort(got)
	want := []string{"api.system partOf", "component.subcomponentOf partOf", "component.system partOf", "domain.subdomainOf partOf",
		"group.parent childOf", "instance.instanceOf instanceOf", "resource.system partOf", "system.domain partOf", "system.subsystemOf partOf"}
	if !slices.Equal(got, want) {
		t.Errorf("containment ref fields %q, want %q", got, want)
	}
}

// The kinds and ref fields come from the schemas.
func TestKindsAndRefFields(t *testing.T) {
	if !slices.Equal(catalog.Kinds, kinds) {
		t.Errorf("Kinds %v", catalog.Kinds)
	}
	if len(catalog.RefFields) != 52 {
		t.Errorf("%d ref fields", len(catalog.RefFields))
	}
	// A service account is owned by a team, never a person.
	owner := catalog.RefField{Kind: "serviceaccount", Name: "owner", DefaultKind: "group", Allowed: []string{"group"}, Relation: "ownedBy", Inverse: "ownerOf"}
	if !slices.ContainsFunc(catalog.RefFields, func(f catalog.RefField) bool { return reflect.DeepEqual(f, owner) }) {
		t.Errorf("no %+v in %+v", owner, catalog.RefFields)
	}
	// Domains nest as in Backstage: the subdomain names its domain.
	sub := catalog.RefField{Kind: "domain", Name: "subdomainOf", DefaultKind: "domain", Allowed: []string{"domain"}, Relation: "partOf", Inverse: "hasPart"}
	if !slices.ContainsFunc(catalog.RefFields, func(f catalog.RefField) bool { return reflect.DeepEqual(f, sub) }) {
		t.Errorf("no %+v in %+v", sub, catalog.RefFields)
	}
	// So do systems.
	subs := catalog.RefField{Kind: "system", Name: "subsystemOf", DefaultKind: "system", Allowed: []string{"system"}, Relation: "partOf", Inverse: "hasPart"}
	if !slices.ContainsFunc(catalog.RefFields, func(f catalog.RefField) bool { return reflect.DeepEqual(f, subs) }) {
		t.Errorf("no %+v in %+v", subs, catalog.RefFields)
	}
	// So do components.
	subc := catalog.RefField{Kind: "component", Name: "subcomponentOf", DefaultKind: "component", Allowed: []string{"component"}, Relation: "partOf", Inverse: "hasPart"}
	if !slices.ContainsFunc(catalog.RefFields, func(f catalog.RefField) bool { return reflect.DeepEqual(f, subc) }) {
		t.Errorf("no %+v in %+v", subc, catalog.RefFields)
	}
	// A map's values may hold refs, as a Workflow's secrets do.
	secret := catalog.RefField{Kind: "workflow", Name: "secrets{}.store", DefaultKind: "secretstore", Allowed: []string{"secretstore"}, Relation: "usesSecretStore", Inverse: "secretStoreOf"}
	if !slices.ContainsFunc(catalog.RefFields, func(f catalog.RefField) bool { return reflect.DeepEqual(f, secret) }) {
		t.Errorf("no %+v in %+v", secret, catalog.RefFields)
	}
	want := catalog.RefField{Kind: "group", Name: "members", List: true, DefaultKind: "user", Allowed: []string{"user"}, Relation: "hasMember", Inverse: "memberOf"}
	if !slices.ContainsFunc(catalog.RefFields, func(f catalog.RefField) bool { return reflect.DeepEqual(f, want) }) {
		t.Errorf("no %+v in %+v", want, catalog.RefFields)
	}
	for _, f := range catalog.RefFields {
		if f.Relation == "" || f.Inverse == "" || f.DefaultKind == "" {
			t.Errorf("%+v", f)
		}
		// A ref without a kind must be one the field allows, and every
		// kind allowed must be a built-in one.
		if f.Allowed != nil && !slices.Contains(f.Allowed, f.DefaultKind) {
			t.Errorf("%s.%s: x-kigumi-default-kind %s is not in x-kigumi-allowed-kinds %v", f.Kind, f.Name, f.DefaultKind, f.Allowed)
		}
		for _, k := range append([]string{f.DefaultKind}, f.Allowed...) {
			if c, ok := catalog.KindOf(k); !ok || strings.ToLower(c) != k {
				t.Errorf("%s.%s: %q is not a built-in kind, lowercase", f.Kind, f.Name, k)
			}
		}
	}
}

func TestDecode(t *testing.T) {
	e, probs := core.Decode(node(t, `
apiVersion: kigumi/v1
kind: component
metadata:
  name: Payments
  links: [{url: "ftp://x"}, {url: "https://x", icon: nope}]
spec:
  owner: Dev
  dependsOn: [ledger, resource:db, 7]`))
	if e == nil {
		t.Fatal(probs)
	}
	if e.Kind != "Component" || e.Metadata.Name != "payments" || e.Metadata.Namespace != "default" || e.Spec["owner"] != "group:default/dev" {
		t.Errorf("%+v", e)
	}
	if got := len(e.Refs); got != 3 || e.Refs[0] != (catalog.Ref{"owner", "ownedBy", "ownerOf", "group:default/dev"}) {
		t.Errorf("%+v", e.Refs)
	}
	for _, want := range []string{`metadata.name "Payments" must be lowercase`, "metadata.links[0].url must be an http or https URL", `metadata.links[1].icon "nope" is not a kigumi icon`, "spec.dependsOn: ref must be a string"} {
		if !slices.ContainsFunc(probs, func(p string) bool { return strings.Contains(p, want) }) {
			t.Errorf("no %q in %q", want, probs)
		}
	}
	if e, probs := core.Decode(node(t, `{apiVersion: kigumi/v1, kind: Role, metadata: {name: a}}`)); e != nil || !slices.Contains(probs, `unknown kind "Role"`) {
		t.Errorf("%v %q", e, probs)
	}
	// A ref to a kind the field does not allow is left out.
	e, probs = core.Decode(node(t, `
apiVersion: kigumi/v1
kind: Component
metadata: {name: a}
spec:
  owner: user:alice
  system: component:b
  dependsOn: [resource:db, api:x]
  providesApis: [b]`))
	if e == nil {
		t.Fatal(probs)
	}
	var targets []string
	for _, r := range e.Refs {
		targets = append(targets, r.Field+"="+r.Target)
	}
	if want := []string{"owner=user:default/alice", "dependsOn=resource:default/db", "providesApis=api:default/b"}; !slices.Equal(targets, want) {
		t.Errorf("refs %v, want %v", targets, want)
	}
	if want := []string{`spec.system: "component:b" refers to a kind component; want system`, `spec.dependsOn: "api:x" refers to a kind api; want component or resource`}; !slices.Equal(probs, want) {
		t.Errorf("problems %q, want %q", probs, want)
	}
	if e.Spec["system"] != "component:b" {
		t.Errorf("spec.system = %v, want it as written", e.Spec["system"])
	}
	// Documentation documents any kind.
	if e, probs := core.Decode(node(t, `{apiVersion: kigumi/v1, kind: Documentation, metadata: {name: a}, spec: {documents: [system:s, b]}}`)); e == nil || len(probs) > 0 || len(e.Refs) != 2 {
		t.Errorf("%+v %q", e, probs)
	}
	if _, err := catalog.ParseRef("Nope:x", "group"); err == nil {
		t.Error("unknown kind in ref")
	}
}

// core is the set of the built-in kinds only.
var core *catalog.KindSet

// kindSet makes a set of the built-in kinds and the kinds of the schemas.
func kindSet(t *testing.T, schemas ...string) *catalog.KindSet {
	t.Helper()
	var kinds []catalog.Kind
	for _, src := range schemas {
		k, err := catalog.ParseKind([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, k)
	}
	s, err := catalog.NewKindSet(kinds...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

const queueKind = `
x-kigumi-kind: Queue
x-kigumi-api-version: queues.acme.com/v1
type: object
properties:
  owner:
    $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/ref"
    x-kigumi-default-kind: group
    x-kigumi-allowed-kinds: [group, user]
    x-kigumi-relation: ownedBy
    x-kigumi-inverse-relation: ownerOf
  feeds:
    $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/refs"
    x-kigumi-default-kind: queue
    x-kigumi-allowed-kinds: [queue, ticket]
    x-kigumi-relation: feeds
    x-kigumi-inverse-relation: fedBy
`

const ticketKind2 = "x-kigumi-kind: Ticket\nx-kigumi-api-version: tickets.acme.com/v1\ntype: object\n"

// An extra kind is its group's: its documents say so in their apiVersion,
// its refs name it with the group, and its ref fields work as a built-in
// kind's.
func TestDecodeExtraKind(t *testing.T) {
	q, err := catalog.ParseKind([]byte(queueKind))
	if err != nil {
		t.Fatal(err)
	}
	if q.Name != "Queue" || q.Group != "queues.acme.com" || q.Version != "v1" || q.Ref() != "queue.queues.acme.com" {
		t.Errorf("%+v", q)
	}
	s := kindSet(t, queueKind, ticketKind2)
	if want := []catalog.RefField{
		{Kind: "queue.queues.acme.com", Name: "owner", DefaultKind: "group", Allowed: []string{"group", "user"}, Relation: "ownedBy", Inverse: "ownerOf"},
		{Kind: "queue.queues.acme.com", Name: "feeds", List: true, DefaultKind: "queue.queues.acme.com", Allowed: []string{"queue.queues.acme.com", "ticket.tickets.acme.com"}, Relation: "feeds", Inverse: "fedBy"},
	}; !reflect.DeepEqual(s.Fields("queues.acme.com/v1", "Queue"), want) {
		t.Errorf("fields %+v, want %+v", s.Fields("queues.acme.com/v1", "Queue"), want)
	}
	e, probs := s.Decode(node(t, `
apiVersion: queues.acme.com/v1
kind: queue
metadata: {name: a}
spec:
  owner: dev
  feeds: [b, ticket:ops/t, component:c, ticket.tickets.acme.com:u]`))
	if e == nil {
		t.Fatal(probs)
	}
	if e.Group != "queues.acme.com" || e.Kind != "Queue" || e.Ref() != "queue.queues.acme.com:default/a" {
		t.Errorf("%s %s %s", e.Group, e.Kind, e.Ref())
	}
	var got []string
	for _, r := range e.Refs {
		got = append(got, r.Relation+"="+r.Target)
	}
	if want := []string{"ownedBy=group:default/dev", "feeds=queue.queues.acme.com:default/b", "feeds=ticket.tickets.acme.com:ops/t", "feeds=ticket.tickets.acme.com:default/u"}; !slices.Equal(got, want) {
		t.Errorf("refs %v, want %v", got, want)
	}
	if want := []string{`spec.feeds: "component:c" refers to a kind component; want queue.queues.acme.com or ticket.tickets.acme.com`}; !slices.Equal(probs, want) {
		t.Errorf("problems %q, want %q", probs, want)
	}
	// A built-in kind's refs may name an extra kind where the field allows any.
	e, probs = s.Decode(node(t, `{apiVersion: kigumi/v1, kind: Documentation, metadata: {name: d}, spec: {documents: [queue:a]}}`))
	if e == nil || len(probs) > 0 || len(e.Refs) != 1 || e.Refs[0].Target != "queue.queues.acme.com:default/a" {
		t.Errorf("%+v %q", e, probs)
	}
	for doc, want := range map[string]string{
		// Without the kind loaded, the ref is not one.
		`{apiVersion: kigumi/v1, kind: Documentation, metadata: {name: d}, spec: {documents: [queue:a]}}`: `unknown kind "queue"`,
		`{apiVersion: kigumi/v1, kind: Queue, metadata: {name: a}}`:                                       `unknown kind "Queue"`,
		`{apiVersion: queues.acme.com/v1, kind: Queue, metadata: {name: a}}`:                              `unsupported apiVersion "queues.acme.com/v1"`,
	} {
		if _, probs := core.Decode(node(t, doc)); len(probs) != 1 || !strings.Contains(probs[0], want) {
			t.Errorf("core %s: %q, want %q", doc, probs, want)
		}
	}
	for doc, want := range map[string]string{
		`{apiVersion: kigumi/v1, kind: Queue, metadata: {name: a}}`:          `unknown kind "Queue" in kigumi/v1: Queue is queues.acme.com's, so its documents say apiVersion: queues.acme.com/v1`,
		`{apiVersion: queues.acme.com/v2, kind: Queue, metadata: {name: a}}`: `unsupported apiVersion "queues.acme.com/v2" for Queue: want queues.acme.com/v1`,
		`{apiVersion: queues.acme.com/v1, kind: Tap, metadata: {name: a}}`:   `unknown kind "Tap" in queues.acme.com`,
		`{apiVersion: other.acme.com/v1, kind: Queue, metadata: {name: a}}`:  `unsupported apiVersion "other.acme.com/v1"`,
	} {
		if _, probs := s.Decode(node(t, doc)); len(probs) != 1 || probs[0] != want {
			t.Errorf("%s: %q, want %q", doc, probs, want)
		}
	}
}

func TestKindRefOf(t *testing.T) {
	for in, want := range map[[2]string]string{
		{"kigumi/v1", "Component"}:             "component",
		{"backstage.io/v1alpha1", "API"}:       "api",
		{"rbac.kigumi/v1", "Policy"}:           "policy.rbac.kigumi",
		{"tickets.acme.com/v2beta1", "Ticket"}: "ticket.tickets.acme.com",
	} {
		if got := catalog.KindRefOf(in[0], in[1]); got != want {
			t.Errorf("%v: %s, want %s", in, got, want)
		}
	}
}

// Two groups may have a kind of the same name: both load, and a ref names
// one of them with its group, or without while only one is loaded. A
// built-in kind's name always means the built-in kind.
func TestKindGroups(t *testing.T) {
	other := "x-kigumi-kind: Queue\nx-kigumi-api-version: queues.example.org/v1\ntype: object\n"
	comp := "x-kigumi-kind: Component\nx-kigumi-api-version: acme.com/v1\ntype: object\n"
	s := kindSet(t, queueKind, other, ticketKind2, comp)
	for doc, ref := range map[string]string{
		`{apiVersion: queues.acme.com/v1, kind: Queue, metadata: {name: a}}`:    "queue.queues.acme.com:default/a",
		`{apiVersion: queues.example.org/v1, kind: Queue, metadata: {name: a}}`: "queue.queues.example.org:default/a",
		`{apiVersion: acme.com/v1, kind: Component, metadata: {name: a}}`:       "component.acme.com:default/a",
		`{apiVersion: kigumi/v1, kind: Component, metadata: {name: a}}`:         "component:default/a",
	} {
		if e, probs := s.Decode(node(t, doc)); e == nil || len(probs) > 0 || e.Ref() != ref {
			t.Errorf("%s: %v %q, want %s", doc, e, probs, ref)
		}
	}
	for in, want := range map[string]string{
		"queue.queues.example.org:x": "queue.queues.example.org:default/x",
		"Queue.Queues.Acme.Com:x":    "queue.queues.acme.com:default/x",
		"component:x":                "component:default/x",
		"component.kigumi:x":         "component:default/x",
		"component.acme.com:x":       "component.acme.com:default/x",
		"ticket:x":                   "ticket.tickets.acme.com:default/x",
	} {
		if got, err := s.ParseRef(in, "group"); err != nil || got != want {
			t.Errorf("%s: %s %v, want %s", in, got, err, want)
		}
	}
	for in, want := range map[string]string{
		"queue:x":          `invalid ref "queue:x": kind "queue" is in 2 groups: write queue.queues.acme.com or queue.queues.example.org`,
		"queue.nope.com:x": `invalid ref "queue.nope.com:x": unknown kind "queue.nope.com"`,
		"policy.kigumi:x":  `invalid ref "policy.kigumi:x": unknown kind "policy.kigumi": kigumi has no kind policy`,
	} {
		if _, err := s.ParseRef(in, "group"); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %s", in, err, want)
		}
	}
	// Within a group, its own kind comes first: acme's Queue documents
	// mean acme's queues.
	e, probs := s.Decode(node(t, `{apiVersion: queues.acme.com/v1, kind: Queue, metadata: {name: a}, spec: {feeds: [b, "queue:c"]}}`))
	if e == nil || len(probs) > 0 || e.Refs[0].Target != "queue.queues.acme.com:default/b" || e.Refs[1].Target != "queue.queues.acme.com:default/c" {
		t.Errorf("%+v %q", e, probs)
	}
	// The bundle checks each group's Queue by its own schema.
	strict := "x-kigumi-kind: Queue\nx-kigumi-api-version: queues.example.org/v1\ntype: object\nrequired: [size]\n"
	sch, err := kindSet(t, queueKind, strict, ticketKind2).Compile()
	if err != nil {
		t.Fatal(err)
	}
	if p := sch.Validate(decode(t, `{apiVersion: queues.acme.com/v1, kind: Queue, metadata: {name: a}, spec: {}}`)); len(p) > 0 {
		t.Errorf("acme's queue: %v", p)
	}
	if p := sch.Validate(decode(t, `{apiVersion: queues.example.org/v1, kind: Queue, metadata: {name: a}, spec: {}}`)); len(p) != 1 {
		t.Errorf("example.org's queue: %v", p)
	}
	// An extra kind named as a built-in one does not get its schema.
	sch, err = kindSet(t, comp).Compile()
	if err != nil {
		t.Fatal(err)
	}
	if p := sch.Validate(decode(t, `{apiVersion: acme.com/v1, kind: Component, metadata: {name: a}, spec: {type: 5}}`)); len(p) > 0 {
		t.Errorf("acme's Component: %v", p)
	}
}

// A ref field may hold literals, values that are not refs, kept as
// written and making no relation, such as "*" for everyone.
func TestRefLiterals(t *testing.T) {
	s := kindSet(t, `
x-kigumi-kind: Grant
x-kigumi-api-version: grants.acme.com/v1
properties:
  subjects:
    type: array
    x-kigumi-default-kind: group
    x-kigumi-allowed-kinds: [group, user]
    x-kigumi-ref-literals: ["*"]
    x-kigumi-relation: grantsTo
    x-kigumi-inverse-relation: grantedBy
`)
	if f := s.Fields("grants.acme.com/v1", "Grant"); len(f) != 1 || !slices.Equal(f[0].Literals, []string{"*"}) {
		t.Fatalf("%+v", f)
	}
	e, probs := s.Decode(node(t, `{apiVersion: grants.acme.com/v1, kind: Grant, metadata: {name: g}, spec: {subjects: ["*", dev, "user:alice"]}}`))
	if e == nil || len(probs) > 0 {
		t.Fatal(probs)
	}
	if want := []any{"*", "group:default/dev", "user:default/alice"}; !reflect.DeepEqual(e.Spec["subjects"], want) {
		t.Errorf("subjects %v, want %v", e.Spec["subjects"], want)
	}
	if len(e.Refs) != 2 {
		t.Errorf("refs %+v, want dev and alice only", e.Refs)
	}
	// Elsewhere "*" is no ref.
	if _, probs := core.Decode(node(t, `{apiVersion: kigumi/v1, kind: Component, metadata: {name: c}, spec: {owner: "*"}}`)); len(probs) != 1 {
		t.Errorf("owner *: %q", probs)
	}
	for _, lit := range []string{"everyone", "group:x", `""`} {
		src := "x-kigumi-kind: Q\nx-kigumi-api-version: q.acme.com/v1\nproperties: {s: {x-kigumi-default-kind: group, x-kigumi-relation: r, x-kigumi-inverse-relation: i, x-kigumi-ref-literals: [" + lit + "]}}"
		if _, err := catalog.ParseKind([]byte(src)); err == nil || !strings.Contains(err.Error(), "reads as a ref") {
			t.Errorf("literal %s: %v", lit, err)
		}
	}
}

func TestNewKindSet(t *testing.T) {
	q, err := catalog.ParseKind([]byte(queueKind))
	if err != nil {
		t.Fatal(err)
	}
	q.Source = "queue.yml"
	ticketA := "x-kigumi-kind: Ticket\nx-kigumi-api-version: a.acme.com/v1\n"
	ticketB := "x-kigumi-kind: Ticket\nx-kigumi-api-version: b.acme.com/v1\n"
	parse := func(src string) catalog.Kind {
		k, err := catalog.ParseKind([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	for name, c := range map[string]struct {
		kinds []catalog.Kind
		want  string
	}{
		"missing kind":   {[]catalog.Kind{q}, `Queue (queues.acme.com/v1) from queue.yml: spec.feeds: x-kigumi-allowed-kinds: unknown kind "ticket"`},
		"two schemas":    {[]catalog.Kind{q, parse(ticketKind2), q}, "two schemas for Queue queues.acme.com/v1: queue.yml and queue.yml"},
		"ambiguous kind": {[]catalog.Kind{q, parse(ticketA), parse(ticketB)}, `x-kigumi-allowed-kinds: kind "ticket" is in 2 groups: write ticket.a.acme.com or ticket.b.acme.com`},
	} {
		if _, err := catalog.NewKindSet(c.kinds...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// Two versions of a kind load side by side.
	v2 := strings.Replace(queueKind, "/v1", "/v2", 1)
	s := kindSet(t, queueKind, v2, ticketKind2)
	for _, av := range []string{"queues.acme.com/v1", "queues.acme.com/v2"} {
		if e, probs := s.Decode(node(t, `{apiVersion: `+av+`, kind: Queue, metadata: {name: a}, spec: {feeds: [b]}}`)); e == nil || len(probs) > 0 || e.Refs[0].Target != "queue.queues.acme.com:default/b" {
			t.Errorf("%s: %+v %q", av, e, probs)
		}
	}
	b, err := s.Bundle("queue")
	if err != nil || !strings.Contains(string(b), `"queues.acme.com/v2"`) || !strings.Contains(string(b), `Queue (queues.acme.com) entities only`) || strings.Contains(string(b), `"Ticket.tickets.acme.com.v1"`) {
		t.Errorf("%v: %.400s", err, b)
	}
	for src, want := range map[string]string{
		"x-kigumi-kind: Q\nproperties: {o: {x-kigumi-default-kind: group, x-kigumi-relation: r, x-kigumi-inverse-relation: i}}": "no x-kigumi-api-version",
		"x-kigumi-kind: Q\nx-kigumi-api-version: kigumi/v1":                                                                     "is the built-in kinds'",
		"x-kigumi-kind: Q\nx-kigumi-api-version: kigumi/v2":                                                                     "is the built-in kinds'",
		"x-kigumi-kind: Q\nx-kigumi-api-version: backstage.io/v1alpha1":                                                         "is the built-in kinds'",
		"x-kigumi-kind: Q\nx-kigumi-api-version: acme/v1":                                                                       "want a group as a lowercase DNS name",
		"x-kigumi-kind: Q\nx-kigumi-api-version: Acme.com/v1":                                                                   "want a group as a lowercase DNS name",
		"x-kigumi-kind: Q\nx-kigumi-api-version: acme.com/1":                                                                    "want a version such as v1",
		"x-kigumi-kind: Q\nx-kigumi-api-version: acme.com":                                                                      "want a version such as v1",
		"x-kigumi-kind: Q\nx-kigumi-api-version: q.acme.com/v1\nproperties: {o: {x-kigumi-default-kind: group}}":                "o: a ref field needs x-kigumi-relation",
		"x-kigumi-kind: Q\nx-kigumi-api-version: q.acme.com/v1\nproperties: {o: {x-kigumi-default-kind: group, x-kigumi-relation: r, x-kigumi-inverse-relation: i, x-kigumi-allowed-kinds: user}}": "x-kigumi-allowed-kinds:",
	} {
		if _, err := catalog.ParseKind([]byte(src)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", src, err, want)
		}
	}
	if _, err := catalog.NewKindSet(parse("x-kigumi-kind: Q\nx-kigumi-api-version: q.acme.com/v1\nproperties: {o: {x-kigumi-default-kind: group, x-kigumi-relation: r, x-kigumi-inverse-relation: i, x-kigumi-allowed-kinds: [user]}}")); err == nil || !strings.Contains(err.Error(), "x-kigumi-default-kind group is not in x-kigumi-allowed-kinds") {
		t.Errorf("default not allowed: %v", err)
	}
}

// TestDecodeTimestamps checks that what YAML reads as a timestamp is kept
// as written, in the entity and in the document after Decode, which a
// schema check reads.
func TestDecodeTimestamps(t *testing.T) {
	doc := node(t, `{apiVersion: kigumi/v1, kind: Component, metadata: {name: a, labels: {since: 2027-01-01}}, spec: {launched: 2027-01-01, at: [2027-01-01T10:00:00+09:00], tagged: !!timestamp 2027-01-01}}`)
	e, probs := core.Decode(doc)
	if e == nil || len(probs) > 0 {
		t.Fatal(probs)
	}
	if e.Spec["launched"] != "2027-01-01" || e.Spec["at"].([]any)[0] != "2027-01-01T10:00:00+09:00" || e.Metadata.Labels["since"] != "2027-01-01" {
		t.Errorf("spec %#v, labels %v", e.Spec, e.Metadata.Labels)
	}
	var v map[string]any
	if err := doc.Decode(&v); err != nil {
		t.Fatal(err)
	}
	if got := v["spec"].(map[string]any)["launched"]; got != "2027-01-01" {
		t.Errorf("document after Decode: %#v", got)
	}
	// A timestamp asked for is the author's to have.
	if _, ok := e.Spec["tagged"].(string); ok {
		t.Errorf("an explicit !!timestamp became text: %#v", e.Spec["tagged"])
	}
}

// TestDecodeSchedule checks that a schedule its readers will not use is a
// problem, with the field, and loads all the same.
func TestDecodeSchedule(t *testing.T) {
	e, probs := core.Decode(node(t, `{apiVersion: kigumi/v1, kind: Schedule, metadata: {name: s}, spec: {owner: dev, timezone: Asia/Tokyo, periods: [{start: 2027-01-01}]}}`))
	if e == nil || len(probs) > 0 || e.Spec["owner"] != "group:default/dev" {
		t.Fatalf("%v %v", e, probs)
	}
	e, probs = core.Decode(node(t, `{apiVersion: kigumi/v1, kind: Schedule, metadata: {name: s}, spec: {owner: dev, timezone: Mars/Olympus, intervals: [{weekdays: [funday]}]}}`))
	want := []string{
		`spec.timezone: "Mars/Olympus" is not an IANA time zone, such as Asia/Tokyo or UTC; the schedule is not used until it is fixed`,
		`spec.intervals[0].weekdays[0]: "funday" is not a weekday, such as monday; the schedule is not used until it is fixed`,
	}
	if e == nil || !slices.Equal(probs, want) {
		t.Errorf("%v\n%q", e, probs)
	}
	// Only the built-in kind: another group's Schedule is its own.
	other, err := catalog.ParseKind([]byte("x-kigumi-kind: Schedule\nx-kigumi-api-version: acme.com/v1\ntype: object\n"))
	if err != nil {
		t.Fatal(err)
	}
	set, err := catalog.NewKindSet(other)
	if err != nil {
		t.Fatal(err)
	}
	if _, probs := set.Decode(node(t, `{apiVersion: acme.com/v1, kind: Schedule, metadata: {name: s}, spec: {timezone: Mars/Olympus}}`)); len(probs) > 0 {
		t.Errorf("another group's Schedule: %v", probs)
	}
}

// pagerKind has ref fields at depth: in each item of a list of mappings,
// in a mapping, through its own $defs, one of which refers to itself.
const pagerKind = `x-kigumi-kind: Pager
x-kigumi-api-version: pagers.acme.com/v1
type: object
properties:
  owner:
    $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/ref"
    x-kigumi-default-kind: group
    x-kigumi-relation: ownedBy
    x-kigumi-inverse-relation: ownerOf
  rotations:
    type: array
    items:
      type: object
      properties:
        during:
          $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/refs"
          x-kigumi-default-kind: schedule
          x-kigumi-allowed-kinds: [schedule]
          x-kigumi-relation: usesSchedule
          x-kigumi-inverse-relation: scheduleOf
        escalate: { $ref: "#/$defs/step" }
  backup:
    type: object
    properties:
      who:
        $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/ref"
        x-kigumi-default-kind: user
        x-kigumi-relation: backedUpBy
        x-kigumi-inverse-relation: backsUp
  rule: { $ref: "#/$defs/rule" }
$defs:
  step:
    type: object
    properties:
      to:
        $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/ref"
        x-kigumi-default-kind: group
        x-kigumi-relation: escalatesTo
        x-kigumi-inverse-relation: escalatedFrom
  rule:
    type: object
    properties:
      group:
        $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/ref"
        x-kigumi-default-kind: group
        x-kigumi-relation: ruledBy
        x-kigumi-inverse-relation: rules
      not:
        type: array
        items: { $ref: "#/$defs/rule" }
`

// TestNestedRefFields checks ref fields at any depth: read from the
// schema with their paths, expanded where each item has them, with the
// place in problems and refs, and redacted where they are.
func TestNestedRefFields(t *testing.T) {
	s := kindSet(t, pagerKind)
	var names []string
	for _, f := range s.Fields("pagers.acme.com/v1", "Pager") {
		names = append(names, f.Name)
	}
	if want := []string{"owner", "rotations[].during", "rotations[].escalate.to", "backup.who", "rule.group"}; !slices.Equal(names, want) {
		t.Errorf("fields %v, want %v", names, want)
	}
	e, probs := s.Decode(node(t, `
apiVersion: pagers.acme.com/v1
kind: Pager
metadata: {name: p}
spec:
  owner: dev
  rotations:
    - {during: [business-hours, ops/nights], escalate: {to: leads}}
    - {during: [group:dev]}
    - not a mapping
    - {during: holidays}
  backup: {who: bob}
  rule: {group: qa, not: [{group: x}]}`))
	if e == nil {
		t.Fatal(probs)
	}
	var got []string
	for _, r := range e.Refs {
		got = append(got, r.Field+" "+r.Relation+"="+r.Target)
	}
	if want := []string{
		"owner ownedBy=group:default/dev",
		"rotations[0].during usesSchedule=schedule:default/business-hours",
		"rotations[0].during usesSchedule=schedule:ops/nights",
		"rotations[0].escalate.to escalatesTo=group:default/leads",
		"backup.who backedUpBy=user:default/bob",
		"rule.group ruledBy=group:default/qa",
	}; !slices.Equal(got, want) {
		t.Errorf("refs\n%q\nwant\n%q", got, want)
	}
	if want := []string{
		`spec.rotations[1].during: "group:dev" refers to a kind group; want schedule`,
		"spec.rotations[3].during must be a list of refs",
	}; !slices.Equal(probs, want) {
		t.Errorf("problems %q, want %q", probs, want)
	}
	rot := e.Spec["rotations"].([]any)
	if d := rot[0].(map[string]any)["during"].([]any); d[1] != "schedule:ops/nights" {
		t.Errorf("not expanded in place: %v", d)
	}
	if d := rot[1].(map[string]any)["during"].([]any); d[0] != "group:dev" {
		t.Errorf("a field with no usable ref is left as written: %v", d)
	}
	// Redacted at depth, in a copy.
	hidden := func(ref string) bool { return ref == "schedule:ops/nights" || ref == "user:default/bob" }
	red := catalog.RedactRefs(e.Spec, s.Fields("pagers.acme.com/v1", "Pager"), hidden)
	if red == nil {
		t.Fatal("nothing redacted")
	}
	if d := red["rotations"].([]any)[0].(map[string]any)["during"].([]any); !slices.Equal(d, []any{"schedule:default/business-hours"}) {
		t.Errorf("redacted list %v", d)
	}
	if b := red["backup"].(map[string]any); len(b) != 0 {
		t.Errorf("redacted ref %v", b)
	}
	if e.Spec["backup"].(map[string]any)["who"] != "user:default/bob" || len(rot[0].(map[string]any)["during"].([]any)) != 2 {
		t.Error("RedactRefs changed the spec it was given")
	}
	if catalog.RedactRefs(e.Spec, s.Fields("pagers.acme.com/v1", "Pager"), func(string) bool { return false }) != nil {
		t.Error("a copy when nothing is hidden")
	}
	// A list emptied stays a list.
	red = catalog.RedactRefs(map[string]any{"rotations": []any{map[string]any{"during": []any{"schedule:ops/nights"}}}}, s.Fields("pagers.acme.com/v1", "Pager"), hidden)
	if d, ok := red["rotations"].([]any)[0].(map[string]any)["during"].([]any); !ok || d == nil || len(d) != 0 {
		t.Errorf("emptied list %#v", red)
	}
}

const databaseKind = `
x-kigumi-kind: Database
x-kigumi-api-version: data.acme.com/v1
x-kigumi-ref-targets:
  component: [dependsOn, dependsOn]
  Resource: [dependsOn]
  queue: [feeds]
type: object
`

// A kind may be named by other kinds' ref fields that do not list it, as
// its x-kigumi-ref-targets say, in every version of them; the fields it does not
// name, and a set without it, are as they were.
func TestRefTargets(t *testing.T) {
	v2 := strings.Replace(queueKind, "/v1", "/v2", 1)
	s := kindSet(t, queueKind, v2, ticketKind2, databaseKind)
	allowed := func(s *catalog.KindSet, apiVersion, kind, name string) []string {
		for _, f := range s.Fields(apiVersion, kind) {
			if f.Name == name {
				return f.Allowed
			}
		}
		t.Fatalf("%s has no field %s", kind, name)
		return nil
	}
	for _, c := range []struct {
		apiVersion, kind, field string
		want                    []string
	}{
		{"kigumi/v1", "Component", "dependsOn", []string{"component", "resource", "database.data.acme.com"}},
		{"kigumi/v1", "Resource", "dependsOn", []string{"component", "resource", "database.data.acme.com"}},
		{"queues.acme.com/v1", "Queue", "feeds", []string{"queue.queues.acme.com", "ticket.tickets.acme.com", "database.data.acme.com"}},
		{"queues.acme.com/v2", "Queue", "feeds", []string{"queue.queues.acme.com", "ticket.tickets.acme.com", "database.data.acme.com"}},
		{"kigumi/v1", "Component", "owner", []string{"group", "user"}},
		{"queues.acme.com/v1", "Queue", "owner", []string{"group", "user"}},
	} {
		if got := allowed(s, c.apiVersion, c.kind, c.field); !slices.Equal(got, c.want) {
			t.Errorf("%s %s.%s: %v, want %v", c.apiVersion, c.kind, c.field, got, c.want)
		}
	}
	if got := allowed(core, "kigumi/v1", "Component", "dependsOn"); !slices.Equal(got, []string{"component", "resource"}) {
		t.Errorf("without the kind: %v", got)
	}
	if got := allowed(kindSet(t, queueKind, ticketKind2), "queues.acme.com/v1", "Queue", "feeds"); len(got) != 2 {
		t.Errorf("queue without the kind: %v", got)
	}
	e, probs := s.Decode(node(t, `{apiVersion: kigumi/v1, kind: Component, metadata: {name: c}, spec: {type: service, lifecycle: production, owner: g, dependsOn: [database:pg, resource:r]}}`))
	if e == nil || len(probs) > 0 || len(e.Refs) != 3 || e.Refs[1] != (catalog.Ref{Field: "dependsOn", Relation: "dependsOn", Inverse: "dependencyOf", Target: "database.data.acme.com:default/pg"}) {
		t.Errorf("%+v %q", e, probs)
	}
	if _, probs := core.Decode(node(t, `{apiVersion: kigumi/v1, kind: Component, metadata: {name: c}, spec: {type: service, lifecycle: production, owner: g, dependsOn: [api:a]}}`)); len(probs) != 1 || !strings.Contains(probs[0], "want component or resource") {
		t.Errorf("api: %q", probs)
	}
	db := func(targets string) catalog.Kind {
		k, err := catalog.ParseKind([]byte("x-kigumi-kind: Database\nx-kigumi-api-version: data.acme.com/v1\nx-kigumi-ref-targets: " + targets + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	for targets, want := range map[string]string{
		"{nosuch: [dependsOn]}":        `x-kigumi-ref-targets: unknown kind "nosuch"`,
		"{component: [owner.x]}":       "x-kigumi-ref-targets: component has no ref field spec.owner.x",
		"{documentation: [documents]}": "x-kigumi-ref-targets: documentation's spec.documents may name any kind already",
	} {
		if _, err := catalog.NewKindSet(db(targets)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", targets, err, want)
		}
	}
	for _, targets := range []string{"[component]", "{component: dependsOn}", "{component: [[dependsOn]]}"} {
		if _, err := catalog.ParseKind([]byte("x-kigumi-kind: Database\nx-kigumi-api-version: data.acme.com/v1\nx-kigumi-ref-targets: " + targets + "\n")); err == nil || !strings.Contains(err.Error(), "x-kigumi-ref-targets: want") {
			t.Errorf("%s: %v", targets, err)
		}
	}
}

func TestDecodeEnvironment(t *testing.T) {
	if !slices.Equal(catalog.Tiers, []string{"production", "staging", "testing", "development", "other"}) {
		t.Errorf("Tiers %v", catalog.Tiers)
	}
	e, probs := core.Decode(node(t, `{apiVersion: kigumi/v1, kind: Environment, metadata: {name: prod-eu}, spec: {owner: dev, tier: production}}`))
	if e == nil || len(probs) > 0 || e.Spec["owner"] != "group:default/dev" {
		t.Fatalf("%v %v", e, probs)
	}
	for spec, want := range map[string]string{
		`{owner: dev, tier: prod}`: `spec.tier: "prod" is not a tier, one of production, staging, testing, development, other; the environment has no tier until it is fixed`,
		`{owner: dev}`:             `spec.tier: required, one of production, staging, testing, development, other; the environment has no tier until it is fixed`,
	} {
		e, probs := core.Decode(node(t, `{apiVersion: kigumi/v1, kind: Environment, metadata: {name: e}, spec: `+spec+`}`))
		if e == nil || !slices.Equal(probs, []string{want}) {
			t.Errorf("%s: %v %q", spec, e, probs)
		}
	}
	// A component names its environment, which makes a relation.
	e, probs = core.Decode(node(t, `{apiVersion: kigumi/v1, kind: Component, metadata: {name: c}, spec: {owner: dev, environment: prod-eu}}`))
	if e == nil || len(probs) > 0 || e.Spec["environment"] != "environment:default/prod-eu" {
		t.Errorf("%v %v", e, probs)
	}
}

// A User's or Group's profile timezone is an IANA zone; another value
// loads the entity with a problem, and kigumi.yml's zone stands in.
func TestDecodeProfileTimezone(t *testing.T) {
	for _, kind := range []string{"User", "Group"} {
		e, probs := core.Decode(node(t, `{apiVersion: kigumi/v1, kind: `+kind+`, metadata: {name: x}, spec: {profile: {timezone: Europe/Berlin}}}`))
		if e == nil || len(probs) > 0 {
			t.Errorf("%s good: %v %v", kind, e, probs)
		}
		for _, bad := range []string{"+01:00", "Local", "Mars/Olympus", "7"} {
			e, probs := core.Decode(node(t, `{apiVersion: kigumi/v1, kind: `+kind+`, metadata: {name: x}, spec: {profile: {timezone: "`+bad+`"}}}`))
			if e == nil || len(probs) != 1 || !strings.Contains(probs[0], "spec.profile.timezone: ") || !strings.Contains(probs[0], "is not an IANA time zone") {
				t.Errorf("%s %q: %v %q", kind, bad, e, probs)
			}
		}
	}
}

// TestCheckSecretPath is what a SecretStore's path, a key or a folder may
// be: always inside the one it is added to, and read by every backend as
// written.
func TestCheckSecretPath(t *testing.T) {
	for _, ok := range []string{"teams/payments", "a", "a b/c", "a.b/..c", "odd?#%/é"} {
		if msg := catalog.CheckSecretPath(ok); msg != "" {
			t.Errorf("%q: %s", ok, msg)
		}
	}
	for _, bad := range []any{nil, "", " ", "/a", "a/", "a//b", "a/../b", "a/ .. /b", ".", `a\b`, "a\nb", "a /b", "a/ b", "a "} {
		if catalog.CheckSecretPath(bad) == "" {
			t.Errorf("%q was taken", bad)
		}
	}
}
