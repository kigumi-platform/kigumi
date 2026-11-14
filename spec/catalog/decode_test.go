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

// The kinds and ref fields come from the schemas.
func TestKindsAndRefFields(t *testing.T) {
	if !slices.Equal(catalog.Kinds, kinds) {
		t.Errorf("Kinds %v", catalog.Kinds)
	}
	if len(catalog.RefFields) != 19 {
		t.Errorf("%d ref fields", len(catalog.RefFields))
	}
	want := catalog.RefField{Kind: "Group", Name: "members", List: true, DefaultKind: "user", Allowed: []string{"user"}, Relation: "hasMember", Inverse: "memberOf"}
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
			t.Errorf("%s.%s: x-default-kind %s is not in x-allowed-kinds %v", f.Kind, f.Name, f.DefaultKind, f.Allowed)
		}
		for _, k := range append([]string{f.DefaultKind}, f.Allowed...) {
			if c, ok := catalog.KindOf(k); !ok || strings.ToLower(c) != k {
				t.Errorf("%s.%s: %q is not a built-in kind, lowercase", f.Kind, f.Name, k)
			}
		}
	}
}

func TestDecode(t *testing.T) {
	e, probs := catalog.Decode(node(t, `
apiVersion: kigumi/v1
kind: component
metadata:
  name: Payments
  links: [{url: "ftp://x"}, {url: "https://x", icon: nope}]
spec:
  owner: Dev
  dependsOn: [ledger, resource:db, 7]`), nil)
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
	if e, probs := catalog.Decode(node(t, `{apiVersion: kigumi/v1, kind: Role, metadata: {name: a}}`), nil); e != nil || !slices.Contains(probs, `unknown kind "Role"`) {
		t.Errorf("%v %q", e, probs)
	}
	if e, _ := catalog.Decode(node(t, `{apiVersion: kigumi/v1, kind: role, metadata: {name: a}}`), []catalog.Kind{catalog.NamedKind("Role")}); e == nil || e.Kind != "Role" {
		t.Errorf("%+v", e)
	}
	// A ref to a kind the field does not allow is left out.
	e, probs = catalog.Decode(node(t, `
apiVersion: kigumi/v1
kind: Component
metadata: {name: a}
spec:
  owner: user:alice
  system: component:b
  dependsOn: [resource:db, api:x]
  providesApis: [b]`), nil)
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
	if e, probs := catalog.Decode(node(t, `{apiVersion: kigumi/v1, kind: Documentation, metadata: {name: a}, spec: {documents: [system:s, b]}}`), nil); e == nil || len(probs) > 0 || len(e.Refs) != 2 {
		t.Errorf("%+v %q", e, probs)
	}
	if _, err := catalog.ParseRef("Nope:x", "group"); err == nil {
		t.Error("unknown kind in ref")
	}
}

const queueKind = `
x-kind: Queue
type: object
properties:
  owner:
    $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/ref"
    x-default-kind: group
    x-allowed-kinds: [group, user]
    x-relation: ownedBy
    x-inverse-relation: ownerOf
  feeds:
    $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/refs"
    x-default-kind: queue
    x-allowed-kinds: [queue, ticket]
    x-relation: feeds
    x-inverse-relation: fedBy
`

// An extra kind declares ref fields as a built-in kind does, and refs may
// name extra kinds.
func TestDecodeExtraKindRefs(t *testing.T) {
	q, err := catalog.ParseKind([]byte(queueKind))
	if err != nil {
		t.Fatal(err)
	}
	if want := []catalog.RefField{
		{Kind: "Queue", Name: "owner", DefaultKind: "group", Allowed: []string{"group", "user"}, Relation: "ownedBy", Inverse: "ownerOf"},
		{Kind: "Queue", Name: "feeds", List: true, DefaultKind: "queue", Allowed: []string{"queue", "ticket"}, Relation: "feeds", Inverse: "fedBy"},
	}; !reflect.DeepEqual(q.Fields, want) {
		t.Errorf("fields %+v, want %+v", q.Fields, want)
	}
	kinds := []catalog.Kind{q, catalog.NamedKind("Ticket")}
	if err := catalog.CheckKinds(kinds); err != nil {
		t.Fatal(err)
	}
	e, probs := catalog.Decode(node(t, `
apiVersion: kigumi/v1
kind: Queue
metadata: {name: a}
spec:
  owner: dev
  feeds: [b, ticket:ops/t, component:c]`), kinds)
	if e == nil {
		t.Fatal(probs)
	}
	var got []string
	for _, r := range e.Refs {
		got = append(got, r.Relation+"="+r.Target)
	}
	if want := []string{"ownedBy=group:default/dev", "feeds=queue:default/b", "feeds=ticket:ops/t"}; !slices.Equal(got, want) {
		t.Errorf("refs %v, want %v", got, want)
	}
	if want := []string{`spec.feeds: "component:c" refers to a kind component; want queue or ticket`}; !slices.Equal(probs, want) {
		t.Errorf("problems %q, want %q", probs, want)
	}
	// A built-in kind's refs may name an extra kind where the field allows any.
	e, probs = catalog.Decode(node(t, `{apiVersion: kigumi/v1, kind: Documentation, metadata: {name: d}, spec: {documents: [queue:a]}}`), kinds)
	if e == nil || len(probs) > 0 || len(e.Refs) != 1 || e.Refs[0].Target != "queue:default/a" {
		t.Errorf("%+v %q", e, probs)
	}
	// Without the kind loaded, the ref is not one.
	if _, probs := catalog.Decode(node(t, `{apiVersion: kigumi/v1, kind: Documentation, metadata: {name: d}, spec: {documents: [queue:a]}}`), nil); len(probs) != 1 {
		t.Errorf("queue not loaded: %q", probs)
	}
}

// A ref field may hold literals, values that are not refs, kept as
// written and making no relation, such as "*" for everyone.
func TestRefLiterals(t *testing.T) {
	k, err := catalog.ParseKind([]byte(`
x-kind: Grant
properties:
  subjects:
    type: array
    x-default-kind: group
    x-allowed-kinds: [group, user]
    x-ref-literals: ["*"]
    x-relation: grantsTo
    x-inverse-relation: grantedBy
`))
	if err != nil || !slices.Equal(k.Fields[0].Literals, []string{"*"}) {
		t.Fatalf("%+v %v", k, err)
	}
	e, probs := catalog.Decode(node(t, `{apiVersion: kigumi/v1, kind: Grant, metadata: {name: g}, spec: {subjects: ["*", dev, "user:alice"]}}`), []catalog.Kind{k})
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
	if _, probs := catalog.Decode(node(t, `{apiVersion: kigumi/v1, kind: Component, metadata: {name: c}, spec: {owner: "*"}}`), nil); len(probs) != 1 {
		t.Errorf("owner *: %q", probs)
	}
	for _, lit := range []string{"everyone", "group:x", `""`} {
		src := "x-kind: Q\nproperties: {s: {x-default-kind: group, x-relation: r, x-inverse-relation: i, x-ref-literals: [" + lit + "]}}"
		if _, err := catalog.ParseKind([]byte(src)); err == nil || !strings.Contains(err.Error(), "reads as a ref") {
			t.Errorf("literal %s: %v", lit, err)
		}
	}
}

func TestCheckKinds(t *testing.T) {
	q, err := catalog.ParseKind([]byte(queueKind))
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		kinds []catalog.Kind
		want  string
	}{
		"missing kind": {[]catalog.Kind{q}, `spec.feeds names kind "ticket"`},
		"twice":        {[]catalog.Kind{q, catalog.NamedKind("queue")}, "kind queue is given twice"},
	} {
		if err := catalog.CheckKinds(c.kinds); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	for src, want := range map[string]string{
		"x-kind: Q\nproperties: {o: {x-default-kind: group}}":                                                                "o: a ref field needs x-relation",
		"x-kind: Q\nproperties: {o: {x-default-kind: group, x-relation: r, x-inverse-relation: i, x-allowed-kinds: [user]}}": "x-default-kind group is not in x-allowed-kinds",
		"x-kind: Q\nproperties: {o: {x-default-kind: group, x-relation: r, x-inverse-relation: i, x-allowed-kinds: user}}":   "x-allowed-kinds:",
	} {
		if _, err := catalog.ParseKind([]byte(src)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", src, err, want)
		}
	}
	// A kind loaded by name only has what every kind shares.
	b, err := catalog.Bundle("ticket", q, catalog.NamedKind("Ticket"))
	if err != nil || !strings.Contains(string(b), `"const": "Ticket"`) || strings.Contains(string(b), `"Queue":`) || strings.Contains(string(b), `"Component":`) {
		t.Errorf("%v: %.300s", err, b)
	}
	// A kind loaded by name only adds no schema; ref keywords compile.
	if _, err := catalog.Compile(q, catalog.NamedKind("Ticket")); err != nil {
		t.Error(err)
	}
}
