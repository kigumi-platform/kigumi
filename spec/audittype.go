package spec

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"kigumi.sadman.xyz/kigumi/spec/audit"
)

var (
	// auditTypeName is <owner>.<resource>.<action>, and maybe more words.
	auditTypeName = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9_]*){2,}$`)
	resourceType  = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	fieldName     = regexp.MustCompile(`^[a-z][a-zA-Z0-9]*$`)
	// secretName is a data field name that would hold a secret. An id of
	// one, such as tokenId, is not one.
	secretName = regexp.MustCompile(`(?i)(password|secret|token|credential|key|cookie|authorization)s?$`)
)

// Problems are what is wrong with t as an audit type, none for a good one:
// a name of <owner>.<resource>.<action> starting with prefix, a
// description, a class, a severity and, if it holds data, a closed schema
// of plain fields none of which is named like a secret, so an event holds
// only what its type allows. Contracts' types and plugins' (manifest
// audit.types) are held to the same rules.
func (t AuditType) Problems(prefix string) []string {
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	if !auditTypeName.MatchString(t.Type) || len(t.Type) > 128 {
		add("type %q: not an audit type: <owner>.<resource>.<action>, at most 128 characters", t.Type)
	}
	if !strings.HasPrefix(t.Type, prefix) {
		add("type %q: must start with %s", t.Type, prefix)
	}
	if n := utf8.RuneCountInString(t.Description); n < 1 || n > 200 {
		add("description of %d characters, 1 to 200", n)
	}
	if n := utf8.RuneCountInString(t.When); n > 300 {
		add("when of %d characters, at most 300", n)
	}
	if !slices.Contains(audit.Classes, t.Class) {
		add("class %q, one of %v", t.Class, audit.Classes)
	}
	if !slices.Contains(audit.Severities, t.Severity) {
		add("severity %q, one of %v", t.Severity, audit.Severities)
	}
	if t.Resource != "" && !resourceType.MatchString(t.Resource) {
		add("resource %q, a type such as entity or session", t.Resource)
	}
	if t.Schema != nil {
		out = append(out, dataSchemaProblems(t.Schema)...)
	}
	return out
}

func dataSchemaProblems(schema map[string]any) []string {
	var out []string
	add := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	if schema["type"] != "object" || schema["additionalProperties"] != false {
		add("schema must be type: object, additionalProperties: false, so data holds only what it names")
	}
	var fields func(at string, s map[string]any)
	fields = func(at string, s map[string]any) {
		props, _ := s["properties"].(map[string]any)
		for _, k := range slices.Sorted(mapKeys(props)) {
			p, ok := props[k].(map[string]any)
			if !ok || p["type"] == nil {
				add("schema: %s%s is not a schema with a type", at, k)
				continue
			}
			for kw, x := range p {
				if x == nil {
					add("schema: %s%s has %q with no value: quote a description with a comma", at, k, kw)
				}
			}
			if !fieldName.MatchString(k) {
				add("schema: %s%s: field names are lowerCamelCase ASCII", at, k)
			}
			if secretName.MatchString(k) {
				add("schema: %s%s: named like a secret; audit events never hold one", at, k)
			}
			d, _ := p["description"].(string)
			if n := utf8.RuneCountInString(d); n < 1 || n > 200 {
				add("schema: %s%s: description of %d characters, 1 to 200", at, k, n)
			}
			switch p["type"] {
			case "string", "integer", "boolean":
			case "array":
				items, _ := p["items"].(map[string]any)
				if !slices.Contains([]any{"string", "integer", "boolean"}, items["type"]) {
					add("schema: %s%s: an array of strings, integers or booleans", at, k)
				}
			case "object":
				if p["additionalProperties"] != false {
					add("schema: %s%s: an object must say additionalProperties: false", at, k)
				}
				fields(at+k+".", p)
			default:
				// Events hash their canonical JSON, which has no one way to
				// write a fraction.
				add("schema: %s%s: type %v; string, integer, boolean, array or object", at, k, p["type"])
			}
		}
	}
	fields("", schema)
	raw, _ := json.Marshal(schema)
	doc, err := jsonschema.UnmarshalJSON(strings.NewReader(string(raw)))
	if err == nil {
		c := jsonschema.NewCompiler()
		if err = c.AddResource("urn:kigumi:audit-type", doc); err == nil {
			_, err = c.Compile("urn:kigumi:audit-type")
		}
	}
	if err != nil {
		add("schema: %v", err)
	}
	return out
}

func mapKeys(m map[string]any) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// SecretName reports whether a field named name would hold a secret, such
// as apiToken; an id of one, such as tokenId, does not.
func SecretName(name string) bool { return secretName.MatchString(name) }
