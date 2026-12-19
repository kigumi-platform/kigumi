package spec_test

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/spec"
	"kigumi.sadman.xyz/kigumi/spec/audit"
)

var updateAudit = flag.Bool("update", false, "write docs/audit-events.md from the audit types and operations")

const auditReference = "../docs/audit-events.md"

// docs/audit-events.md is made from the event's fields, the audit types and
// what each operation says of the audit trail, so a change to any of them
// without it fails here. go test -run TestAuditReference -update writes it.
func TestAuditReference(t *testing.T) {
	var b strings.Builder
	b.WriteString("<!-- Made from spec/audit and the contracts' x-kigumi-audit-types, x-kigumi-audit and x-kigumi-audit-exempt by `go test -run TestAuditReference -update` in spec/. Edit those, not this file. -->\n\n")
	b.WriteString(`# Audit events

kigumi records who did what, to which resource, when, and how it ended, as audit events. This page lists every kind of event and every operation's part in the trail, for the people who review it: security teams, auditors and the owners of a SIEM.

- Each event is one JSON object, the same shape whoever wrote it.
- Each kind of event (its **type**) is declared by a contract: core's own start with ` + "`core.`" + `, a capability's with the capability's name, such as ` + "`workflow.run.start`" + `.
- An event holds only what its type allows. It never holds a secret, a password, a token or a request's body.
- Each writer chains its events by hash, so a removed, reordered or changed event is found.

## An event

`)
	e := &audit.Event{
		SchemaVersion: audit.SchemaVersion, ID: "01JF5Q8Z3XK7M2B9R4T6V8W0YA",
		Time: time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC), Type: "workflow.run.start", Class: "api_activity", Outcome: "success", Severity: "low",
		Activity: "execute", CorrelationID: "deploy-api-20261213-0930",
		Actor: audit.Actor{
			Type: "user", Sub: "user:default/alice", Groups: []string{"group:default/platform"}, Provider: "auth-oidc",
			Session: "9c1f0e7a2b4d6c8e", Credential: &audit.Credential{Type: "session"},
			Via: []audit.Hop{{Plugin: "workflows", Subject: "plugin:default/workflows"}},
		},
		Resource: &audit.Resource{Type: "entity", Kind: "Workflow", Namespace: "default", Name: "deploy-api", Owner: "group:default/platform"},
		Source:   &audit.Source{IP: "192.0.2.0", UserAgent: "Mozilla/5.0"},
		Request: &audit.Request{ID: "b7c2d1", TraceID: "4bf92f3577b34da6a3ce929d0e0e4736", Method: "POST", Route: "/_kigumi/cap/workflow.v1/workflows/{namespace}/{name}/runs",
			Status: 201, DurationMS: 184},
		Emitter: audit.Emitter{Name: "core", Instance: "kigumi-0", Seq: 1842},
		Data:    map[string]any{"runId": "deploy-api-20261213-0930"},
	}
	if _, err := audit.Seal(e, "sha256:"+strings.Repeat("5e", 32)); err != nil {
		t.Fatal(err)
	}
	pretty, _ := json.MarshalIndent(e, "", "  ")
	if err := audit.Validate(pretty); err != nil {
		t.Fatalf("the example is not an event: %v", err)
	}
	fmt.Fprintf(&b, "```json\n%s\n```\n\n", pretty)

	b.WriteString("## Fields\n\nThe JSON Schema of an event is `event.schema.json` in [`spec/audit`](../spec/audit); this table is made from it. A nested field is required when its parent is there. Each field maps to an attribute of the [Open Cybersecurity Schema Framework](https://schema.ocsf.io) (OCSF), so a SIEM can map events one to one.\n\n| Field | Type | Required | What it is | OCSF |\n|---|---|---|---|---|\n")
	var doc map[string]any
	if err := json.Unmarshal(audit.Schema, &doc); err != nil {
		t.Fatal(err)
	}
	for _, f := range schemaFields(doc) {
		req := ""
		if f.required {
			req = "yes"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | `%s` |\n", f.path, f.typ, req, f.what, audit.OCSF[f.path])
	}
	fmt.Fprintf(&b, `
Values:

- **class**: %s.
- **activity**: %s. Each type declares its activity; events written before types did have none.
- **outcome**: %s. Denied means refused before it was tried, such as for want of a permission.
- **severity**: %s. A writer may raise a type's severity for one event, such as for a denial.
- **actor.type**: %s.
- **actor.credential.type**: %s.

`, codes(audit.Classes), codes(audit.Activities), codes(audit.Outcomes), codes(audit.Severities), codes(audit.ActorTypes), codes(audit.CredentialTypes))

	fmt.Fprintf(&b, `## OCSF output

Exports and sinks can write events as [OCSF](https://schema.ocsf.io) %s events instead (format `+"`ocsf`"+`). They are valid in later 1.x versions too. Each event's class is written as:

| class | OCSF class | Activities |
|---|---|---|
`, audit.OCSFVersion)
	for _, class := range audit.Classes {
		uid, name := audit.OCSFClass(class)
		var acts []string
		for _, a := range audit.Activities {
			if id, caption := audit.OCSFActivity(class, a); id != 99 {
				acts = append(acts, fmt.Sprintf("%s: %d %s", a, id, caption))
			}
		}
		acts = append(acts, "others: 99 Other")
		fmt.Fprintf(&b, "| `%s` | %s (%d) | %s |\n", class, name, uid, strings.Join(acts, ", "))
	}
	b.WriteString(`
Permission decisions, entity changes and changes to kigumi's configuration are API Activity. It holds who acted, the operation, what it was done to and how it ended in every OCSF version; the closer OCSF classes have no actor in 1.1. A class kigumi adds later is written as API Activity by sinks and exports that do not know it yet.

- **type_uid** is the OCSF class times 100 plus the activity.
- **severity_id**: info 1, low 2, medium 3, high 4, critical 5.
- **status_id**: success 1, else 2 (Failure); a denial also has ` + "`status_detail`" + ` denied, and ` + "`reason`" + ` is ` + "`status_code`" + `.
- **api.operation** and **metadata.event_code** are the event's ` + "`type`" + `, so searches by type work as they do here.
- **unmapped.kigumi** is the event whole, as it was signed. Its ` + "`hash`" + ` still holds, so a copy in a SIEM can be checked against the log.

`)

	b.WriteString(`## The hash chain

Each writer (` + "`emitter.name`" + ` on one replica, ` + "`emitter.instance`" + `) numbers its events from 1 (` + "`emitter.seq`" + `) and chains them:

1. ` + "`prevHash`" + ` is the ` + "`hash`" + ` of the writer's event before it, or empty for its first.
2. ` + "`hash`" + ` is ` + "`sha256:`" + ` and the hex SHA-256 of the event's canonical JSON ([RFC 8785](https://www.rfc-editor.org/rfc/rfc8785)) without its ` + "`hash`" + ` field.

An edited event no longer matches its hash. A removed or reordered one leaves a gap in ` + "`seq`" + ` and a ` + "`prevHash`" + ` that does not match. Events hold integers only, never fractions, so their canonical JSON is the same everywhere.

`)

	fmt.Fprintf(&b, `## Changes

An event of a type that declares changes may list the fields the action changed, with their values before (`+"`from`"+`) and after (`+"`to`"+`):

`+"```json"+`
"changes": [
  { "field": "paused", "from": false, "to": true },
  { "field": "spec.secretRef", "redacted": true }
]
`+"```"+`

- Only the fields the type declares appear; core refuses an event with others.
- A field the type marks sensitive, or one named like a secret, keeps no values: `+"`redacted`"+` says it changed.
- Values are strings, integers, booleans, null or arrays of them. One longer than %d bytes as JSON is left out, and `+"`truncated`"+` says so.
- An event lists at most %d changes.

## How the shape changes

The event's shape only grows, so a SIEM, a sink or a script written today keeps working:

- New fields are optional. A reader ignores fields it does not know.
- No field is renamed, removed or given another type, and no value of an enum is dropped.
- A type is never removed or renamed; one no longer written says so in its description.
- `+"`schemaVersion`"+` stays 1 for as long as this holds.

Tests hold kigumi to this: the schema and the list of types are compared with snapshots of what was published, and a field or type that disappears, or changes its type, fails them.

`, audit.MaxChangeValue, audit.MaxChanges)
	b.WriteString("## Types\n")
	owners := map[string][]spec.AuditType{}
	for _, a := range spec.ContractAuditTypes() {
		owners[a.Owner] = append(owners[a.Owner], a)
	}
	ops := spec.OperationAudits()
	for _, owner := range slices.Sorted(maps.Keys(owners)) {
		title := "`" + owner + "`"
		if owner == "core" {
			title = "Core"
		}
		fmt.Fprintf(&b, "\n### %s\n", title)
		for _, a := range owners[owner] {
			fmt.Fprintf(&b, "\n#### `%s`\n\n%s\n\n", a.Type, a.Description)
			fmt.Fprintf(&b, "- Class `%s`, activity `%s`, severity `%s`", a.Class, a.Activity, a.Severity)
			if a.Resource != "" {
				fmt.Fprintf(&b, ", resource `%s`", a.Resource)
			}
			b.WriteString(".\n")
			if a.When != "" {
				fmt.Fprintf(&b, "- Written: %s\n", a.When)
			}
			for _, op := range ops {
				if op.Type == a.Type {
					by := "core"
					if op.Emitter == "provider" {
						by = "the capability's provider"
					}
					fmt.Fprintf(&b, "- Written by %s for `%s %s`.\n", by, op.Method, op.Path)
					if op.Correlation != "" {
						fmt.Fprintf(&b, "  Its `correlationId` is `%s`.\n", op.Correlation)
					}
				}
			}
			if props, _ := a.Schema["properties"].(map[string]any); len(props) > 0 {
				b.WriteString("\n| Data | Type | What it is |\n|---|---|---|\n")
				for _, k := range slices.Sorted(maps.Keys(props)) {
					p := props[k].(map[string]any)
					typ := p["type"].(string)
					if items, ok := p["items"].(map[string]any); ok {
						typ = "array of " + items["type"].(string)
					}
					fmt.Fprintf(&b, "| `%s` | %s | %s |\n", k, typ, p["description"])
				}
			}
			if len(a.Changes) > 0 {
				b.WriteString("\n| Changes | Values | What it is |\n|---|---|---|\n")
				for _, k := range slices.Sorted(maps.Keys(a.Changes)) {
					c, vals := a.Changes[k], "kept"
					if c.Sensitive {
						vals = "left out"
					}
					name := "`" + k + "`"
					if k == "*" {
						name = "any field"
					}
					fmt.Fprintf(&b, "| %s | %s | %s |\n", name, vals, c.Description)
				}
			}
		}
	}

	b.WriteString("\n## Operations not audited\n\nEvery operation that changes something is audited, or says here why not.\n\n| Operation | Why not |\n|---|---|\n")
	for _, op := range ops {
		if op.Exempt != "" {
			fmt.Fprintf(&b, "| `%s %s` | %s |\n", op.Method, op.Path, op.Exempt)
		}
	}

	got := b.String()
	if *updateAudit {
		if err := os.WriteFile(auditReference, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if want, err := os.ReadFile(auditReference); err != nil || string(want) != got {
		t.Errorf("docs/audit-events.md is not what spec/audit and the contracts say: run go test -run TestAuditReference -update in spec/ (%v)", err)
	}
}

func codes(l []string) string {
	var out []string
	for _, s := range l {
		out = append(out, "`"+s+"`")
	}
	return strings.Join(out, ", ")
}

// schemaField is one field of the event's schema, as the docs list it.
type schemaField struct {
	path, typ, what string
	required        bool
}

// schemaFields are the event schema's fields, in order of their paths.
func schemaFields(doc map[string]any) []schemaField {
	defs, _ := doc["$defs"].(map[string]any)
	var out []schemaField
	var walk func(at string, node map[string]any)
	walk = func(at string, node map[string]any) {
		props, _ := node["properties"].(map[string]any)
		req, _ := node["required"].([]any)
		for k, v := range props {
			p := v.(map[string]any)
			path := k
			if at != "" {
				path = at + "." + k
			}
			what, _ := p["description"].(string)
			out = append(out, schemaField{path: path, typ: schemaType(p, defs), what: what + schemaLimits(p, defs), required: slices.Contains(req, any(k))})
			walk(path, p)
			if items, ok := p["items"].(map[string]any); ok {
				walk(path, items)
			}
		}
	}
	walk("", doc)
	slices.SortFunc(out, func(a, b schemaField) int { return strings.Compare(a.path, b.path) })
	return out
}

func schemaRef(p, defs map[string]any) map[string]any {
	if ref, ok := p["$ref"].(string); ok {
		d, _ := defs[strings.TrimPrefix(ref, "#/$defs/")].(map[string]any)
		return d
	}
	return p
}

func schemaType(p, defs map[string]any) string {
	p = schemaRef(p, defs)
	switch {
	case p["enum"] != nil:
		return "enum"
	case p["const"] != nil:
		return fmt.Sprintf("`%v`", p["const"])
	case p["anyOf"] != nil:
		var ts []string
		for _, a := range p["anyOf"].([]any) {
			a := schemaRef(a.(map[string]any), defs)
			if a["const"] == "" {
				ts = append(ts, "empty")
				continue
			}
			ts = append(ts, schemaType(a, defs))
		}
		if len(ts) == 2 && ts[1] == "array of "+ts[0] {
			return ts[0] + ", or an array of them"
		}
		return strings.Join(slices.Compact(ts), " or ")
	case p["format"] == "date-time":
		return "RFC 3339 time"
	}
	switch t := p["type"].(type) {
	case []any:
		var ts []string
		for _, x := range t {
			ts = append(ts, x.(string))
		}
		if len(ts) > 1 {
			return strings.Join(ts[:len(ts)-1], ", ") + " or " + ts[len(ts)-1]
		}
		return ts[0]
	case string:
		if t == "array" {
			items := schemaRef(p["items"].(map[string]any), defs)
			it := schemaType(items, defs)
			if items["properties"] != nil {
				it = "object"
			}
			return "array of " + it
		}
		return t
	}
	return "any"
}

// schemaLimits says the limits a field's schema sets.
func schemaLimits(p, defs map[string]any) string {
	p = schemaRef(p, defs)
	var out []string
	if n, ok := p["maxLength"].(float64); ok {
		out = append(out, fmt.Sprintf("at most %d characters", int(n)))
	}
	if n, ok := p["maxItems"].(float64); ok {
		out = append(out, fmt.Sprintf("at most %d", int(n)))
	}
	if pat, ok := p["pattern"].(string); ok && p["maxLength"] == nil && p["format"] == nil {
		out = append(out, "matches `"+strings.ReplaceAll(pat, "|", "\\|")+"`")
	}
	if len(out) == 0 {
		return ""
	}
	s := strings.Join(out, ", ")
	return " " + strings.ToUpper(s[:1]) + s[1:] + "."
}
