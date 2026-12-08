package spec_test

import (
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/spec"
)

// Every permission a contract declares is named for its capability, as its
// event types are, says what it allows, and implies only permissions the
// same contract declares, without a cycle.
func TestContractPermissions(t *testing.T) {
	nameRE := regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*){2,}$`)
	resourceRE := regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	all := spec.ContractPermissions()
	if len(all) == 0 {
		t.Fatal("no contract declares a permission")
	}
	for _, p := range all {
		if !nameRE.MatchString(p.Name) {
			t.Errorf("%s (%s): not <area>.<resource>.<verb>", p.Name, p.Capability)
		}
		if !strings.HasPrefix(p.Name, spec.EventPrefix(p.Capability)) {
			t.Errorf("%s: must start with %s, its capability %s", p.Name, spec.EventPrefix(p.Capability), p.Capability)
		}
		if verb := p.Name[strings.LastIndex(p.Name, ".")+1:]; !slices.Contains(spec.PermissionVerbs, verb) {
			t.Errorf("%s: verb %s is not one of %v", p.Name, verb, spec.PermissionVerbs)
		}
		if n := utf8.RuneCountInString(p.Description); n < 1 || n > 200 {
			t.Errorf("%s: description of %d characters, 1 to 200", p.Name, n)
		}
		if p.Resource != "" && !resourceRE.MatchString(p.Resource) {
			t.Errorf("%s: resource %q", p.Name, p.Resource)
		}
		for _, i := range p.Implies {
			if q, ok := spec.ContractPermission(i); !ok || q.Capability != p.Capability || q.Resource != p.Resource || i == p.Name {
				t.Errorf("%s: implies %s, which is not another permission of %s on the same resource", p.Name, i, p.Capability)
			}
		}
		if got, ok := spec.ContractPermission(p.Name); !ok || got.Capability != p.Capability {
			t.Errorf("%s: not found by its name", p.Name)
		}
	}
	for _, want := range []string{"workflow.run.start", "catalog.entity.read", "deployment-source.history.read"} {
		if _, ok := spec.ContractPermission(want); !ok {
			t.Errorf("no contract declares %s", want)
		}
	}
	if got := spec.ContractPermissions("deployment-source.v1"); len(got) != 1 || !slices.ContainsFunc(got, func(p spec.Permission) bool { return p.Name == "deployment-source.history.read" }) {
		t.Errorf("deployment-source.v1's: %v", got)
	}
}

// Every operation of a contract that declares permissions says which of
// them a provider checks for the caller before it answers (x-kigumi-
// requires, anyOf, maybe empty), so plugintest can hold every provider to
// it and a new operation cannot leave it out.
func TestContractOperationsRequire(t *testing.T) {
	caps := map[string]bool{}
	for _, p := range spec.ContractPermissions() {
		caps[p.Capability] = true
	}
	for c := range caps {
		src, err := fs.ReadFile(spec.FS, "capabilities/"+c+"/openapi.yml")
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Paths map[string]map[string]any `yaml:"paths"`
		}
		if err := yaml.Unmarshal(src, &doc); err != nil {
			t.Fatal(err)
		}
		owned := spec.ContractPermissions(c)
		for p, item := range doc.Paths {
			for m, v := range item {
				op, _ := v.(map[string]any)
				if !slices.Contains([]string{"get", "put", "post", "delete", "patch"}, m) {
					continue
				}
				req, ok := op["x-kigumi-requires"].(map[string]any)
				if !ok {
					t.Errorf("%s %s %s: no x-kigumi-requires", c, m, p)
					continue
				}
				list, ok := req["anyOf"].([]any)
				if !ok {
					t.Errorf("%s %s %s: x-kigumi-requires.anyOf is not a list", c, m, p)
				}
				for _, v := range list {
					if !slices.ContainsFunc(owned, func(o spec.Permission) bool { return o.Name == v }) {
						t.Errorf("%s %s %s: %v is not one of %s's permissions", c, m, p, v, c)
					}
				}
				if e, ok := req["each"]; ok && e != "item" {
					t.Errorf("%s %s %s: each is %v, only item", c, m, p, e)
				}
			}
		}
	}
}
