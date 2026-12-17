package spec_test

import (
	"flag"
	"io/fs"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/spec"
	"kigumi.sadman.xyz/kigumi/spec/audit"
)

// Every audit type is named for its owner, says what it records, has a
// class, a severity and, if it holds data, a closed schema of plain fields
// none of which is named like a secret (AuditType.Problems).
func TestContractAuditTypes(t *testing.T) {
	all := spec.ContractAuditTypes()
	if len(all) == 0 {
		t.Fatal("no contract declares an audit type")
	}
	for _, a := range all {
		for _, p := range a.Problems(spec.AuditPrefix(a.Owner)) {
			t.Errorf("%s (%s): %s", a.Type, a.Owner, p)
		}
		if a.Activity == "" {
			t.Errorf("%s (%s): no activity: a contract's type says what its actions do, one of %v", a.Type, a.Owner, audit.Activities)
		}
		if got, ok := spec.ContractAuditType(a.Type); !ok || got.Owner != a.Owner {
			t.Errorf("%s: not found by its type", a.Type)
		}
	}
}

// The rules catch what they are for.
func TestAuditTypeProblems(t *testing.T) {
	good := spec.AuditType{Type: "app.thing.make", Description: "A thing was made.", Class: "entity_management", Severity: "low",
		Schema: map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
			"count": map[string]any{"type": "integer", "description": "How many."}}}}
	if p := good.Problems("app."); len(p) != 0 {
		t.Fatalf("good type: %v", p)
	}
	for name, c := range map[string]struct {
		change func(*spec.AuditType)
		want   string
	}{
		"prefix":      {func(a *spec.AuditType) { a.Type = "other.thing.make" }, "must start with app."},
		"two words":   {func(a *spec.AuditType) { a.Type = "app.thing" }, "not an audit type"},
		"class":       {func(a *spec.AuditType) { a.Class = "nope" }, "class"},
		"open schema": {func(a *spec.AuditType) { a.Schema["additionalProperties"] = true }, "additionalProperties: false"},
		"secret field": {func(a *spec.AuditType) {
			a.Schema["properties"].(map[string]any)["apiToken"] = map[string]any{"type": "string", "description": "x"}
		}, "named like a secret"},
		"fraction": {func(a *spec.AuditType) {
			a.Schema["properties"].(map[string]any)["ratio"] = map[string]any{"type": "number", "description": "x"}
		}, "type number"},
		"activity": {func(a *spec.AuditType) { a.Activity = "frobnicate" }, "activity"},
		"change name": {func(a *spec.AuditType) {
			a.Changes = map[string]spec.AuditChange{"a..b": {Description: "x"}}
		}, "a field name"},
		"change described": {func(a *spec.AuditType) { a.Changes = map[string]spec.AuditChange{"paused": {}} }, "description"},
		"secret change": {func(a *spec.AuditType) {
			a.Changes = map[string]spec.AuditChange{"spec.apiToken": {Description: "x"}}
		}, "must be sensitive"},
		"no value": {func(a *spec.AuditType) {
			a.Schema["properties"].(map[string]any)["n"] = map[string]any{"type": "string", "description": nil}
		}, "no value"},
	} {
		a := good
		a.Schema = map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
			"count": map[string]any{"type": "integer", "description": "How many."}}}
		c.change(&a)
		if p := a.Problems("app."); !slices.ContainsFunc(p, func(s string) bool { return strings.Contains(s, c.want) }) {
			t.Errorf("%s: %v, want one saying %q", name, p, c.want)
		}
	}
}

// Every operation that changes something says what the audit trail records
// of it, or why it records nothing; what it says is right by its own
// contract: a type its owner declares, resource and data taken from fields
// the operation has, data the type allows. Every type is recorded by some
// operation, or says when it is written.
func TestOperationAudits(t *testing.T) {
	for _, typ := range spec.AuditNeverRefused {
		if _, ok := spec.ContractAuditType(typ); !ok {
			t.Errorf("AuditNeverRefused names %s, which no contract declares", typ)
		}
	}
	refs := operationFields(t)
	used := map[string]bool{}
	for _, op := range spec.OperationAudits() {
		at := op.Owner + ": " + op.Method + " " + op.Path
		// Core refuses an action it records when its log cannot take the
		// event (audit.onFailure: refuse).
		if op.Emitter == "core" && !slices.Contains(spec.AuditNeverRefused, op.Type) && !slices.Contains(op.Responses, "503") {
			t.Errorf("%s: recorded by core, so it may answer 503 audit_unavailable: document 503", at)
		}
		switch {
		case op.Type != "" && op.Exempt != "":
			t.Errorf("%s: both x-kigumi-audit and x-kigumi-audit-exempt", at)
			continue
		case op.Type == "" && op.Exempt == "":
			if op.Method != "GET" {
				t.Errorf("%s: says nothing of the audit trail: give x-kigumi-audit, or x-kigumi-audit-exempt and why", at)
			}
			continue
		case op.Exempt != "":
			if n := utf8.RuneCountInString(op.Exempt); n < 20 || n > 300 {
				t.Errorf("%s: x-kigumi-audit-exempt of %d characters: say why in 20 to 300", at, n)
			}
			continue
		}
		used[op.Type] = true
		typ, ok := spec.ContractAuditType(op.Type)
		if !ok {
			t.Errorf("%s: audit type %s is declared by no contract", at, op.Type)
			continue
		}
		if typ.Owner != op.Owner {
			t.Errorf("%s: audit type %s is %s's; an operation is audited as its own contract's types", at, op.Type, typ.Owner)
		}
		if !slices.Contains(spec.AuditEmitters, op.Emitter) {
			t.Errorf("%s: emitter %q, one of %v", at, op.Emitter, spec.AuditEmitters)
		}
		if op.Owner == "core" && op.Emitter != "core" {
			t.Errorf("%s: core's own operations are audited by core", at)
		}
		if typ.Resource == "" && op.Resource != nil {
			t.Errorf("%s: %s is about no resource, but the operation names one", at, op.Type)
		}
		if typ.Resource != "" {
			if op.Resource["type"] != typ.Resource {
				t.Errorf("%s: resource.type %q, %s's %q", at, op.Resource["type"], op.Type, typ.Resource)
			}
		}
		for k, v := range op.Resource {
			if !slices.Contains([]string{"type", "kind", "namespace", "name", "id", "owner"}, k) {
				t.Errorf("%s: resource.%s: a resource has type, kind, namespace, name, id and owner", at, k)
			}
			if k == "type" && strings.HasPrefix(v, "$") {
				t.Errorf("%s: resource.type is the type's, not taken from the call", at)
			}
			checkRef(t, at, "resource."+k, v, refs[at])
		}
		if op.Correlation != "" {
			checkRef(t, at, "correlation", op.Correlation, refs[at])
		}
		props, _ := typ.Schema["properties"].(map[string]any)
		for k, v := range op.Data {
			if _, ok := props[k]; !ok {
				t.Errorf("%s: data.%s: %s's schema has no such field", at, k, op.Type)
			}
			checkRef(t, at, "data."+k, v, refs[at])
		}
	}
	for _, a := range spec.ContractAuditTypes() {
		if !used[a.Type] && a.When == "" {
			t.Errorf("%s: no operation is audited as it: say when it is written (when)", a.Type)
		}
		if used[a.Type] && a.When != "" {
			t.Errorf("%s: operations are audited as it; when is for a type none is", a.Type)
		}
	}
}

func checkRef(t *testing.T, at, field, v string, fields map[string]map[string]bool) {
	t.Helper()
	if !strings.HasPrefix(v, "$") {
		if v == "" {
			t.Errorf("%s: %s is empty", at, field)
		}
		return
	}
	where, name, ok := strings.Cut(v[1:], ".")
	if !ok || !slices.Contains([]string{"path", "query", "body", "response"}, where) {
		t.Errorf("%s: %s: %q, a literal or $path., $query., $body. or $response. and a name", at, field, v)
		return
	}
	if !fields[where][name] {
		t.Errorf("%s: %s: %s: the operation has no %s field %s", at, field, v, where, name)
	}
	if spec.SecretName(name) {
		t.Errorf("%s: %s: %s is named like a secret; audit events never hold one", at, field, v)
	}
}

// operationFields lists, by owner, method and path as TestOperationAudits
// names an operation, the fields a reference may take: its path and query
// parameters, the top-level fields of its JSON request body and of its 2xx
// JSON answers.
func operationFields(t *testing.T) map[string]map[string]map[string]bool {
	t.Helper()
	docs, _ := fs.Glob(spec.FS, "capabilities/*/openapi.yml")
	docs = append([]string{"core/openapi.yml", "plugin/openapi.yml"}, docs...)
	out := map[string]map[string]map[string]bool{}
	for _, d := range docs {
		src, _ := fs.ReadFile(spec.FS, d)
		var doc map[string]any
		if err := yaml.Unmarshal(src, &doc); err != nil {
			t.Fatal(err)
		}
		resolve := func(v any) map[string]any {
			m, _ := v.(map[string]any)
			for i := 0; i < 8 && m != nil; i++ {
				ref, ok := m["$ref"].(string)
				if !ok {
					break
				}
				var at any = doc
				for _, p := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
					at = at.(map[string]any)[strings.ReplaceAll(strings.ReplaceAll(p, "~1", "/"), "~0", "~")]
				}
				m, _ = at.(map[string]any)
			}
			return m
		}
		topFields := func(schema map[string]any, into map[string]bool) {
			schema = resolve(schema)
			for _, part := range append([]any{schema}, append(asList(schema["allOf"]), append(asList(schema["oneOf"]), asList(schema["anyOf"])...)...)...) {
				p, _ := resolve(part)["properties"].(map[string]any)
				for k := range p {
					into[k] = true
				}
			}
		}
		owner := strings.Split(d, "/")[0]
		if owner == "capabilities" {
			owner = strings.Split(d, "/")[1]
		}
		paths, _ := doc["paths"].(map[string]any)
		for p, item := range paths {
			item := item.(map[string]any)
			for method, opv := range item {
				op, ok := opv.(map[string]any)
				if !ok || method == "parameters" {
					continue
				}
				f := map[string]map[string]bool{"path": {}, "query": {}, "body": {}, "response": {}}
				for _, params := range []any{item["parameters"], op["parameters"]} {
					for _, pv := range asList(params) {
						pm := resolve(pv)
						if in, _ := pm["in"].(string); in == "path" || in == "query" {
							f[in][asString(pm["name"])] = true
						}
					}
				}
				if body := resolve(op["requestBody"]); body != nil {
					content, _ := body["content"].(map[string]any)
					if js, ok := content["application/json"].(map[string]any); ok {
						topFields(js["schema"].(map[string]any), f["body"])
					}
				}
				responses, _ := op["responses"].(map[string]any)
				for code, rv := range responses {
					if !strings.HasPrefix(code, "2") {
						continue
					}
					content, _ := resolve(rv)["content"].(map[string]any)
					if js, ok := content["application/json"].(map[string]any); ok {
						if s, ok := js["schema"].(map[string]any); ok {
							topFields(s, f["response"])
						}
					}
				}
				out[owner+": "+strings.ToUpper(method)+" "+p] = f
			}
		}
	}
	return out
}

func asList(v any) []any { l, _ := v.([]any); return l }

func asString(v any) string { s, _ := v.(string); return s }

// An event's changes keep only what the type declares, and never the value
// of a sensitive field or an outsized one.
func TestFitChanges(t *testing.T) {
	typ := spec.AuditType{Type: "app.thing.update", Changes: map[string]spec.AuditChange{
		"paused": {Description: "Paused."}, "spec.secretRef": {Description: "The secret.", Sensitive: true}, "labels": {Description: "Labels."}}}
	big := strings.Repeat("x", audit.MaxChangeValue)
	got, err := typ.FitChanges([]audit.Change{
		{Field: "paused", From: false, To: true},
		{Field: "spec.secretRef", From: "a", To: "b"},
		{Field: "labels", From: []any{"a", float64(2)}, To: big},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []audit.Change{
		{Field: "paused", From: false, To: true},
		{Field: "spec.secretRef", Redacted: true},
		{Field: "labels", Truncated: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got, _ := (spec.AuditType{Changes: map[string]spec.AuditChange{"*": {Description: "Any."}}}).FitChanges(
		[]audit.Change{{Field: "server.listen", From: "a", To: "b"}, {Field: "auth.signingKey", From: "a"}}); !reflect.DeepEqual(got, []audit.Change{
		{Field: "server.listen", From: "a", To: "b"}, {Field: "auth.signingKey", Redacted: true}}) {
		t.Errorf("any field: %+v", got)
	}
	for name, cs := range map[string][]audit.Change{
		"undeclared": {{Field: "other", To: 1}},
		"twice":      {{Field: "paused"}, {Field: "paused"}},
		"fraction":   {{Field: "paused", To: 1.5}},
		"object":     {{Field: "paused", To: map[string]any{"a": 1}}},
		"bad name":   {{Field: "a b"}},
		"too many":   slices.Repeat([]audit.Change{{Field: "paused"}}, audit.MaxChanges+1),
	} {
		if _, err := typ.FitChanges(cs); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

var updateTypes = flag.Bool("update-published", false, "write testdata/audit-types.published.txt from the contracts")

// No contract's audit type is removed, renamed, or given another class or
// activity, which SIEM rules match on. New types refresh the snapshot with
// go test -run TestAuditTypesOnlyGrow -update-published.
func TestAuditTypesOnlyGrow(t *testing.T) {
	const snapshot = "testdata/audit-types.published.txt"
	var b strings.Builder
	b.WriteString("# The contracts' audit types as published: type class activity. Made by TestAuditTypesOnlyGrow.\n")
	now := map[string]string{}
	for _, a := range spec.ContractAuditTypes() {
		line := a.Type + " " + a.Class + " " + a.Activity
		now[a.Type] = line
		b.WriteString(line + "\n")
	}
	if *updateTypes {
		if err := os.WriteFile(snapshot, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	old, err := os.ReadFile(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(old)), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		typ, _, _ := strings.Cut(line, " ")
		switch got, ok := now[typ]; {
		case !ok:
			t.Errorf("%s: removed; a type is never removed or renamed, only described as no longer written", typ)
		case got != line:
			t.Errorf("%s: was %q, is %q; a type keeps its class and activity", typ, line, got)
		}
	}
	if string(old) != b.String() {
		t.Errorf("types were added since the snapshot: if that is meant, run go test -run TestAuditTypesOnlyGrow -update-published")
	}
}
