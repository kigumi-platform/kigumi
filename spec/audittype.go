package spec

import (
	"encoding/json"
	"fmt"
	"maps"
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
	if t.Activity != "" && !slices.Contains(audit.Activities, t.Activity) {
		add("activity %q, one of %v", t.Activity, audit.Activities)
	}
	if t.Schema != nil {
		out = append(out, dataSchemaProblems(t.Schema)...)
	}
	for _, f := range slices.Sorted(maps.Keys(t.Changes)) {
		c := t.Changes[f]
		if f != "*" && (!changeField.MatchString(f) || len(f) > 128) {
			add("changes: %q: a field name, dotted for a nested one, at most 128 characters, or *", f)
		}
		if n := utf8.RuneCountInString(c.Description); n < 1 || n > 200 {
			add("changes: %s: description of %d characters, 1 to 200", f, n)
		}
		if secretName.MatchString(lastSegment(f)) && !c.Sensitive {
			add("changes: %s: named like a secret, so it must be sensitive", f)
		}
	}
	return out
}

// changeField is a field an event's changes name, dotted for a nested one.
var changeField = regexp.MustCompile(`^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*$`)

func lastSegment(field string) string { return field[strings.LastIndex(field, ".")+1:] }

// FitChanges checks the changes cs an event of t says were made, and
// returns them as the event holds them: only fields t declares, each once;
// values of a sensitive field, or of one named like a secret, left out and
// the change marked redacted; values longer than audit.MaxChangeValue as
// JSON left out and the change marked truncated. Values are strings,
// integers, booleans, null or arrays of those.
func (t AuditType) FitChanges(cs []audit.Change) ([]audit.Change, error) {
	if len(cs) == 0 {
		return nil, nil
	}
	if len(cs) > audit.MaxChanges {
		return nil, fmt.Errorf("%d changes, at most %d", len(cs), audit.MaxChanges)
	}
	seen := map[string]bool{}
	out := make([]audit.Change, len(cs))
	for i, c := range cs {
		if !changeField.MatchString(c.Field) || len(c.Field) > 128 {
			return nil, fmt.Errorf("changes[%d]: field %q: a field name, dotted for a nested one, at most 128 characters", i, c.Field)
		}
		if seen[c.Field] {
			return nil, fmt.Errorf("changes[%d]: field %s twice", i, c.Field)
		}
		seen[c.Field] = true
		decl, ok := t.Changes[c.Field]
		if !ok {
			decl, ok = t.Changes["*"]
		}
		if !ok {
			return nil, fmt.Errorf("changes[%d]: %s does not declare field %s among its changes", i, t.Type, c.Field)
		}
		from, err := changeValue(c.From)
		if err == nil {
			c.To, err = changeValue(c.To)
		}
		if err != nil {
			return nil, fmt.Errorf("changes[%d]: %s: %w", i, c.Field, err)
		}
		c.From = from
		if decl.Sensitive || secretName.MatchString(lastSegment(c.Field)) {
			c.From, c.To, c.Redacted = nil, nil, true
		}
		for _, v := range []any{c.From, c.To} {
			if raw, _ := json.Marshal(v); len(raw) > audit.MaxChangeValue {
				c.From, c.To, c.Truncated = nil, nil, true
			}
		}
		out[i] = c
	}
	return out, nil
}

// changeValue is v as an event holds it: a string, an integer, a boolean,
// nil, or an array of those; a whole number read as a float is made an
// integer, as events hold no fractions.
func changeValue(v any) (any, error) {
	scalar := func(v any) (any, error) {
		switch v := v.(type) {
		case nil, string, bool, int, int32, int64, uint, uint32, uint64:
			return v, nil
		case float64:
			if v == float64(int64(v)) {
				return int64(v), nil
			}
		case json.Number:
			if n, err := v.Int64(); err == nil {
				return n, nil
			}
		}
		return nil, fmt.Errorf("value %v: a string, an integer, a boolean or null", v)
	}
	switch v := v.(type) {
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			y, err := scalar(x)
			if err != nil {
				return nil, err
			}
			out[i] = y
		}
		return out, nil
	case []string:
		return v, nil
	}
	return scalar(v)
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
