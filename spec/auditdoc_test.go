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
		Actor: audit.Actor{
			Type: "user", Sub: "user:default/alice", Groups: []string{"group:default/platform"}, Provider: "auth-oidc",
			Session: "9c1f0e7a2b4d6c8e", Credential: &audit.Credential{Type: "session"},
			Via: []audit.Hop{{Plugin: "workflows", Subject: "plugin:default/workflows"}},
		},
		Resource: &audit.Resource{Type: "entity", Kind: "Workflow", Namespace: "default", Name: "deploy-api"},
		Source:   &audit.Source{IP: "192.0.2.0", UserAgent: "Mozilla/5.0"},
		Request:  &audit.Request{ID: "b7c2d1", TraceID: "4bf92f3577b34da6a3ce929d0e0e4736", Method: "POST", Route: "/_kigumi/cap/workflow.v1/workflows/{namespace}/{name}/runs"},
		Emitter:  audit.Emitter{Name: "core", Instance: "kigumi-0", Seq: 1842},
		Data:     map[string]any{"runId": "deploy-api-20261213-0930"},
	}
	if _, err := audit.Seal(e, "sha256:"+strings.Repeat("5e", 32)); err != nil {
		t.Fatal(err)
	}
	pretty, _ := json.MarshalIndent(e, "", "  ")
	if err := audit.Validate(pretty); err != nil {
		t.Fatalf("the example is not an event: %v", err)
	}
	fmt.Fprintf(&b, "```json\n%s\n```\n\n", pretty)

	b.WriteString("## Fields\n\nEach field maps to an attribute of the [Open Cybersecurity Schema Framework](https://schema.ocsf.io) (OCSF), so a SIEM can map events one to one.\n\n| Field | OCSF |\n|---|---|\n")
	for _, f := range slices.Sorted(maps.Keys(audit.OCSF)) {
		fmt.Fprintf(&b, "| `%s` | `%s` |\n", f, audit.OCSF[f])
	}
	fmt.Fprintf(&b, `
Values:

- **class**: %s.
- **outcome**: %s. Denied means refused before it was tried, such as for want of a permission.
- **severity**: %s. A writer may raise a type's severity for one event, such as for a denial.
- **actor.type**: %s.
- **actor.credential.type**: %s.

`, codes(audit.Classes), codes(audit.Outcomes), codes(audit.Severities), codes(audit.ActorTypes), codes(audit.CredentialTypes))

	b.WriteString(`## The hash chain

Each writer (` + "`emitter.name`" + ` on one replica, ` + "`emitter.instance`" + `) numbers its events from 1 (` + "`emitter.seq`" + `) and chains them:

1. ` + "`prevHash`" + ` is the ` + "`hash`" + ` of the writer's event before it, or empty for its first.
2. ` + "`hash`" + ` is ` + "`sha256:`" + ` and the hex SHA-256 of the event's canonical JSON ([RFC 8785](https://www.rfc-editor.org/rfc/rfc8785)) without its ` + "`hash`" + ` field.

An edited event no longer matches its hash. A removed or reordered one leaves a gap in ` + "`seq`" + ` and a ` + "`prevHash`" + ` that does not match. Events hold integers only, never fractions, so their canonical JSON is the same everywhere.

`)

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
			fmt.Fprintf(&b, "- Class `%s`, severity `%s`", a.Class, a.Severity)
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
