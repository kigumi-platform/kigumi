package spec_test

import (
	"encoding/json"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/spec"
	"kigumi.sadman.xyz/kigumi/spec/audit"
)

// secretName is a data field name that would hold a secret. An id of one,
// such as tokenId, is not one.
var secretName = regexp.MustCompile(`(?i)(password|secret|token|credential|key|cookie|authorization)s?$`)

// Every audit type is named for its owner, says what it records, has a
// class, a severity and, if it holds data, a closed schema of plain fields
// none of which is named like a secret: an event holds only what its type
// allows.
func TestContractAuditTypes(t *testing.T) {
	typeRE := regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9_]*){2,}$`)
	all := spec.ContractAuditTypes()
	if len(all) == 0 {
		t.Fatal("no contract declares an audit type")
	}
	for _, a := range all {
		if !typeRE.MatchString(a.Type) || len(a.Type) > 128 {
			t.Errorf("%s (%s): not an audit type: <owner>.<resource>.<action>", a.Type, a.Owner)
		}
		if !strings.HasPrefix(a.Type, spec.AuditPrefix(a.Owner)) {
			t.Errorf("%s: must start with %s, its owner %s's", a.Type, spec.AuditPrefix(a.Owner), a.Owner)
		}
		if n := utf8.RuneCountInString(a.Description); n < 1 || n > 200 {
			t.Errorf("%s: description of %d characters, 1 to 200", a.Type, n)
		}
		if n := utf8.RuneCountInString(a.When); n > 300 {
			t.Errorf("%s: when of %d characters, at most 300", a.Type, n)
		}
		if !slices.Contains(audit.Classes, a.Class) {
			t.Errorf("%s: class %q, one of %v", a.Type, a.Class, audit.Classes)
		}
		if !slices.Contains(audit.Severities, a.Severity) {
			t.Errorf("%s: severity %q, one of %v", a.Type, a.Severity, audit.Severities)
		}
		if a.Resource != "" && !regexp.MustCompile(`^[a-z][a-z0-9-]*$`).MatchString(a.Resource) {
			t.Errorf("%s: resource %q, a type such as entity or session", a.Type, a.Resource)
		}
		if got, ok := spec.ContractAuditType(a.Type); !ok || got.Owner != a.Owner {
			t.Errorf("%s: not found by its type", a.Type)
		}
		if a.Schema != nil {
			checkDataSchema(t, a)
		}
	}
}

func checkDataSchema(t *testing.T, a spec.AuditType) {
	t.Helper()
	if a.Schema["type"] != "object" || a.Schema["additionalProperties"] != false {
		t.Errorf("%s: schema must be type: object, additionalProperties: false, so data holds only what it names", a.Type)
	}
	var fields func(at string, s map[string]any)
	fields = func(at string, s map[string]any) {
		props, _ := s["properties"].(map[string]any)
		for k, v := range props {
			p, ok := v.(map[string]any)
			if !ok || p["type"] == nil {
				t.Errorf("%s: %s%s is not a schema with a type", a.Type, at, k)
				continue
			}
			for kw, x := range p {
				if x == nil {
					t.Errorf("%s: %s%s has %q with no value: quote a description with a comma", a.Type, at, k, kw)
				}
			}
			if !regexp.MustCompile(`^[a-z][a-zA-Z0-9]*$`).MatchString(k) {
				t.Errorf("%s: %s%s: field names are lowerCamelCase ASCII", a.Type, at, k)
			}
			if secretName.MatchString(k) {
				t.Errorf("%s: %s%s: named like a secret; audit events never hold one", a.Type, at, k)
			}
			if n := utf8.RuneCountInString(asString(p["description"])); n < 1 || n > 200 {
				t.Errorf("%s: %s%s: description of %d characters, 1 to 200", a.Type, at, k, n)
			}
			switch p["type"] {
			case "string", "integer", "boolean":
			case "array":
				items, _ := p["items"].(map[string]any)
				if !slices.Contains([]any{"string", "integer", "boolean"}, items["type"]) {
					t.Errorf("%s: %s%s: an array of strings, integers or booleans", a.Type, at, k)
				}
			case "object":
				if p["additionalProperties"] != false {
					t.Errorf("%s: %s%s: an object must say additionalProperties: false", a.Type, at, k)
				}
				fields(at+k+".", p)
			default:
				// Events hash their canonical JSON, which has no one way to
				// write a fraction.
				t.Errorf("%s: %s%s: type %v; string, integer, boolean, array or object", a.Type, at, k, p["type"])
			}
		}
	}
	fields("", a.Schema)
	raw, _ := json.Marshal(a.Schema)
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(string(raw)))
	if err == nil {
		c := jsonschema.NewCompiler()
		if err = c.AddResource("urn:x", doc); err == nil {
			_, err = c.Compile("urn:x")
		}
	}
	if err != nil {
		t.Errorf("%s: schema: %v", a.Type, err)
	}
}

func asString(v any) string { s, _ := v.(string); return s }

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
			if !slices.Contains([]string{"type", "kind", "namespace", "name", "id"}, k) {
				t.Errorf("%s: resource.%s: a resource has type, kind, namespace, name and id", at, k)
			}
			if k == "type" && strings.HasPrefix(v, "$") {
				t.Errorf("%s: resource.type is the type's, not taken from the call", at)
			}
			checkRef(t, at, "resource."+k, v, refs[at])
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
	if secretName.MatchString(name) {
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
