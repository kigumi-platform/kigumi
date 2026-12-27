package catalog_test

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec/catalog"
)

// relationDiagrams show how the main kinds connect. Boxes are kind refs, so
// TestRelationDiagrams can hold each arrow to the schemas. They leave out
// what would tangle them; the table after them has everything.
const relationDiagrams = `An arrow goes from the entity whose file has the field to the one it names. Software, and where it belongs:

` + "```mermaid" + `
flowchart TB
    documentation("<b>Documentation</b>"):::docs
    instance("<b>Instance</b><br/>as it runs"):::plugin
    component("<b>Component</b><br/>software"):::plugin
    environment("<b>Environment</b>"):::data
    api("<b>API</b>"):::plugin
    resource("<b>Resource</b><br/>such as a database"):::data
    repository("<b>Repository</b>"):::ext
    system("<b>System</b>"):::core
    domain("<b>Domain</b>"):::core

    documentation -- "documents" --> component
    instance -- "instanceOf" --> component
    instance -- "inEnvironment" --> environment
    component -- "usesRepository" --> repository
    component -- "providesApi<br/>consumesApi" --> api
    component -- "dependsOn" --> resource
    component -- "partOf" --> system
    api -- "partOf" --> system
    resource -- "partOf" --> system
    system -- "partOf" --> domain

    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef docs fill:#0d94881f,stroke:#0d9488,stroke-width:1.5px
    classDef data fill:#64748b1f,stroke:#64748b,stroke-width:1.5px
    classDef ext fill:#64748b14,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3
` + "```" + `

People, and what runs for them. A group can own any entity except users and other groups:

` + "```mermaid" + `
flowchart TB
    workflow("<b>Workflow</b>"):::workflow
    user(["<b>User</b>"]):::user
    serviceaccount("<b>ServiceAccount</b><br/>such as CI"):::signin
    secretstore("<b>SecretStore</b>"):::data
    group("<b>Group</b><br/>a team"):::core

    workflow -- "runsAs" --> serviceaccount
    workflow -- "usesSecretStore" --> secretstore
    user -- "memberOf" --> group
    serviceaccount -- "ownedBy<br/>memberOf" --> group
    secretstore -- "ownedBy<br/>sharedWith" --> group

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef signin fill:#db27771f,stroke:#db2777,stroke-width:1.5px
    classDef workflow fill:#16a34a1f,stroke:#16a34a,stroke-width:1.5px
    classDef data fill:#64748b1f,stroke:#64748b,stroke-width:1.5px
` + "```" + `

`

const relationsLead = `Every relation the built-in kinds make. Fill in the field on one side, and the catalog shows the relation on both. The last column is its name on the other entity.

`

// builtinFields are the ref fields of every built-in kind, by kind.
func builtinFields(t *testing.T) map[string][]catalog.RefField {
	t.Helper()
	s, err := catalog.NewKindSet()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]catalog.RefField{}
	for _, k := range kinds {
		out[k] = s.Fields("kigumi/v1", k)
	}
	return out
}

// relationsSection is how kinds connect: the diagrams, then a row for each
// relation, in the order the kinds first have them.
func relationsSection(t *testing.T) string {
	t.Helper()
	type row struct {
		fields, in, to []string
		inverse        string
		any            bool
	}
	rows, order := map[string]*row{}, []string(nil)
	add := func(list *[]string, s string) {
		if !slices.Contains(*list, s) {
			*list = append(*list, s)
		}
	}
	byKind := builtinFields(t)
	for _, k := range kinds {
		for _, f := range byKind[k] {
			r := rows[f.Relation]
			if r == nil {
				r = &row{inverse: f.Inverse}
				rows[f.Relation] = r
				order = append(order, f.Relation)
			}
			add(&r.fields, "`"+f.Name+"`")
			add(&r.in, k)
			r.any = r.any || f.Allowed == nil
			for _, name := range kinds {
				if slices.Contains(f.Allowed, strings.ToLower(name)) {
					add(&r.to, name)
				}
			}
		}
	}
	var b strings.Builder
	b.WriteString("\n### How kinds connect\n\n" + relationDiagrams + relationsLead)
	b.WriteString("| Relation | From | Field | To | On the other side |\n|---|---|---|---|---|\n")
	for _, name := range order {
		r := rows[name]
		in, to := strings.Join(r.in, ", "), strings.Join(r.to, ", ")
		if len(r.in) > len(kinds)/2 {
			var not []string
			for _, k := range kinds {
				if !slices.Contains(r.in, k) {
					not = append(not, k)
				}
			}
			in = "All except " + strings.Join(not, ", ")
		}
		if r.any {
			to = "Any kind"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | `%s` |\n", name, in, strings.Join(r.fields, ", "), to, r.inverse)
	}
	return b.String()
}

// Every arrow of the diagrams is a relation the schemas make, and every box
// a built-in kind.
func TestRelationDiagrams(t *testing.T) {
	byKind := builtinFields(t)
	kindOf := map[string]string{}
	for _, k := range kinds {
		kindOf[strings.ToLower(k)] = k
	}
	for _, m := range regexp.MustCompile(`(?m)^    (\w+)[(\[]+"<b>(\w+)</b>`).FindAllStringSubmatch(relationDiagrams, -1) {
		if kindOf[m[1]] != m[2] {
			t.Errorf("box %s is named %s", m[1], m[2])
		}
	}
	arrows := regexp.MustCompile(`(?m)^    (\w+) -- "([^"]+)" --> (\w+)$`).FindAllStringSubmatch(relationDiagrams, -1)
	if n := strings.Count(relationDiagrams, "-->"); len(arrows) != n || n == 0 {
		t.Fatalf("read %d arrows of %d", len(arrows), n)
	}
	for _, a := range arrows {
		for _, rel := range strings.Split(a[2], "<br/>") {
			if !slices.ContainsFunc(byKind[kindOf[a[1]]], func(f catalog.RefField) bool {
				return f.Relation == rel && (f.Allowed == nil || slices.Contains(f.Allowed, a[3]))
			}) {
				t.Errorf("the schemas have no %s from %s to %s", rel, a[1], a[3])
			}
		}
	}
}
