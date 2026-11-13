package catalog_test

import (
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
	want := catalog.RefField{Kind: "Group", Name: "members", List: true, DefaultKind: "user", Relation: "hasMember", Inverse: "memberOf"}
	if !slices.Contains(catalog.RefFields, want) {
		t.Errorf("no %+v in %+v", want, catalog.RefFields)
	}
	for _, f := range catalog.RefFields {
		if f.Relation == "" || f.Inverse == "" || f.DefaultKind == "" {
			t.Errorf("%+v", f)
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
	if _, err := catalog.ParseRef("Nope:x", "group"); err == nil {
		t.Error("unknown kind in ref")
	}
}
