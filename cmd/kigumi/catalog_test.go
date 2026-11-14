package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	goodEntity = "apiVersion: kigumi/v1\nkind: Component\nmetadata:\n  name: payments\nspec:\n  owner: dev\n  system: billing\n"
	devGroup   = "apiVersion: kigumi/v1\nkind: Group\nmetadata:\n  name: dev\n"
)

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestCatalogValidate(t *testing.T) {
	dir := writeFiles(t, map[string]string{
		"good/catalog-info.yaml": goodEntity,
		"good/.hidden/bad.yaml":  "kind: [",
		"bad.yaml":               "apiVersion: kigumi/v1\nkind: Servce\nmetadata:\n  name: x\n---\napiVersion: kigumi/v1\nkind: Component\nmetadata:\n  name: y\n  links: [{url: 'ftp://x'}]\n",
		"warn.yaml":              "apiVersion: kigumi/v1\nkind: Workflow\nmetadata:\n  name: wf\nspec:\n  engine: workflow-dagu\n",
		"dup.yaml":               goodEntity + "---\n" + goodEntity,
		"role.yaml":              "apiVersion: kigumi/v1\nkind: Role\nmetadata:\n  name: admin\n",
		"rest/org.yaml":          devGroup,
		"syntax.yaml":            "apiVersion: [\n",
		"empty.yaml":             "---\n# nothing\n---\n" + goodEntity,
	})
	at := func(name string) string { return filepath.Join(dir, name) }
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout []string
		wantStderr string
	}{
		{"clean dir, hidden skipped", []string{at("good")}, 0, nil, "1 entity in 1 file: 0 errors, 0 warnings"},
		{"catalog errors", []string{at("bad.yaml")}, 1, []string{
			at("bad.yaml") + `:1: error: unknown kind "Servce"`,
			at("bad.yaml") + ":6: error: metadata.links[0].url must be an http or https URL"}, "2 errors"},
		{"contract warning", []string{at("warn.yaml")}, 0, []string{at("warn.yaml") + ":1: warning: spec: missing property 'workflow'"}, "1 warning"},
		{"warning with --strict", []string{"--strict", at("warn.yaml")}, 1, nil, "1 warning"},
		{"single-dash flags work too", []string{"-strict", at("warn.yaml")}, 1, nil, "1 warning"},
		{"empty documents skipped", []string{at("empty.yaml")}, 0, nil, "1 entity in 1 file: 0 errors"},
		{"several paths", []string{"--extra-kinds", "Role", at("good"), at("role.yaml")}, 0, nil, "2 entities in 2 files"},
		{"no such --catalog dir", []string{"--catalog", at("nope"), at("good")}, 1, nil, "no such file"},
		{"bad flag", []string{"--nope", at("good")}, 2, nil, "flag provided but not defined"},
		{"duplicate", []string{at("dup.yaml")}, 1, []string{at("dup.yaml") + ":9: error: duplicate entity component:default/payments, already defined in " + at("dup.yaml") + ":1"}, ""},
		{"extra kind", []string{"-extra-kinds", "Role, RoleBinding", at("role.yaml")}, 0, nil, "0 errors"},
		{"unknown extra kind", []string{at("role.yaml")}, 1, []string{`unknown kind "Role"`}, ""},
		{"missing target against the catalog", []string{"-catalog", at("rest"), at("good")}, 1, []string{
			"error: spec.system of component:default/payments refers to missing entity system:default/billing"}, ""},
		{"YAML error", []string{at("syntax.yaml")}, 1, []string{at("syntax.yaml") + ":0: error: "}, ""},
		{"no files", nil, 2, nil, "usage: kigumi catalog validate"},
		{"no such file", []string{at("nope.yaml")}, 1, nil, "no such file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(append([]string{"catalog", "validate"}, tt.args...), &stdout, &stderr)
			if code != tt.wantCode {
				t.Errorf("code %d, want %d\nstdout: %s\nstderr: %s", code, tt.wantCode, stdout.String(), stderr.String())
			}
			for _, w := range tt.wantStdout {
				if !strings.Contains(stdout.String(), w) {
					t.Errorf("stdout lacks %q:\n%s", w, stdout.String())
				}
			}
			if !strings.Contains(stderr.String(), tt.wantStderr) {
				t.Errorf("stderr lacks %q:\n%s", tt.wantStderr, stderr.String())
			}
		})
	}
	// Owner dev is found in the rest of the catalog, so only system is missing.
	var stdout, stderr bytes.Buffer
	run([]string{"catalog", "validate", "-catalog", at("rest"), at("good")}, &stdout, &stderr)
	if strings.Contains(stdout.String(), "group:default/dev") {
		t.Errorf("dev reported missing:\n%s", stdout.String())
	}
	if code := run([]string{"catalog"}, &stdout, &stderr); code != 2 {
		t.Errorf("catalog without a subcommand: %d", code)
	}
}

func TestCatalogSchema(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"catalog", "schema"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	var doc struct {
		Schema string         `json:"$schema"`
		Defs   map[string]any `json:"$defs"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil || doc.Schema == "" || doc.Defs["Component"] == nil {
		t.Errorf("%v: %.200s", err, stdout.String())
	}
	if code := run([]string{"catalog", "schema", "x"}, &stdout, &stderr); code != 2 {
		t.Errorf("schema with an argument: %d", code)
	}
	stdout.Reset()
	if code := run([]string{"catalog", "schema", "--kind", "api"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), `"const": "API"`) {
		t.Errorf("--kind api: exit %d: %.300s", code, stdout.String())
	}
	stderr.Reset()
	if code := run([]string{"catalog", "schema", "--kind", "Role"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), `unknown kind "Role"`) {
		t.Errorf("--kind Role: exit %d: %s", code, stderr.String())
	}
}

// --extra-kind-schemas brings kinds that are not built in, checked against their schema.
func TestCatalogSchemas(t *testing.T) {
	ticket := "apiVersion: kigumi/v1\nkind: Ticket\nmetadata:\n  name: t\nspec:\n  queue: "
	dir := writeFiles(t, map[string]string{
		"schemas/ticket.yml": "x-kind: Ticket\ntype: object\nproperties:\n  queue: {enum: [ops, dev]}\n",
		"schemas/notes.json": `{"x-kind": "Note", "type": "object"}`,
		"schemas/README.md":  "not a schema",
		"bad-schema/x.yml":   "type: object\n",
		"twice/a.yml":        "x-kind: Ticket\n",
		"twice/b.yml":        "x-kind: Ticket\n",
		"ok.yaml":            ticket + "ops\n",
		"wrong.yaml":         ticket + "sales\n",
	})
	at := func(name string) string { return filepath.Join(dir, name) }
	for _, tt := range []struct {
		name       string
		args       []string
		code       int
		wantStdout string
		wantStderr string
	}{
		{"fits", []string{"catalog", "validate", "--extra-kind-schemas", at("schemas"), at("ok.yaml")}, 0, "", "1 entity in 1 file: 0 errors, 0 warnings"},
		{"does not fit", []string{"catalog", "validate", "--extra-kind-schemas", at("schemas"), at("wrong.yaml")}, 0, at("wrong.yaml") + ":1: warning: spec.queue:", "1 warning"},
		{"without the schema the kind is unknown", []string{"catalog", "validate", at("ok.yaml")}, 1, `unknown kind "Ticket"`, ""},
		{"a schema file", []string{"catalog", "validate", "--extra-kind-schemas", at("schemas/ticket.yml"), at("ok.yaml")}, 0, "", "0 warnings"},
		{"no x-kind", []string{"catalog", "validate", "--extra-kind-schemas", at("bad-schema"), at("ok.yaml")}, 1, "", at("bad-schema/x.yml") + ": no x-kind"},
		{"two schemas for a kind", []string{"catalog", "validate", "--extra-kind-schemas", at("twice"), at("ok.yaml")}, 1, "", "kind Ticket has two schemas"},
		{"schema of the kind", []string{"catalog", "schema", "--extra-kind-schemas", at("schemas"), "--kind", "ticket"}, 0, `"const": "Ticket"`, ""},
		{"JSON schema read", []string{"catalog", "schema", "--extra-kind-schemas", at("schemas"), "--kind", "Note"}, 0, `"const": "Note"`, ""},
		{"no such schema dir", []string{"catalog", "schema", "--extra-kind-schemas", at("nope")}, 1, "", "no such file"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)
			if code != tt.code || !strings.Contains(stdout.String(), tt.wantStdout) || !strings.Contains(stderr.String(), tt.wantStderr) {
				t.Errorf("exit %d, want %d\nstdout: %.300s\nstderr: %s", code, tt.code, stdout.String(), stderr.String())
			}
		})
	}
}
