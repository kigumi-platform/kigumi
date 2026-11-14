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
	if e, _ := catalog.Decode(node(t, `{apiVersion: kigumi/v1, kind: role, metadata: {name: a}}`), []string{"Role"}); e == nil || e.Kind != "Role" {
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
