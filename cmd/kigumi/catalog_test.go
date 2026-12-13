package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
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
		"more/org.yaml":          devGroup,
		"rest/org.yaml":          devGroup,
		"syntax.yaml":            "apiVersion: [\n",
		"empty.yaml":             "---\n# nothing\n---\n" + goodEntity,
		"targets.yaml":           "apiVersion: kigumi/v1\nkind: Workflow\nmetadata:\n  name: wf\nspec:\n  engine: workflow-dagu\n  workflow: wf\n  targets: [{kinds: [component, servce]}]\n",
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
		{"selector kind warning", []string{at("targets.yaml")}, 0, []string{at("targets.yaml") + `:1: warning: spec.targets[0].kinds[1]: unknown kind "servce"; as written it selects nothing`}, "1 warning"},
		{"warning with --strict", []string{"--strict", at("warn.yaml")}, 1, nil, "1 warning"},
		{"single-dash flags work too", []string{"-strict", at("warn.yaml")}, 1, nil, "1 warning"},
		{"empty documents skipped", []string{at("empty.yaml")}, 0, nil, "1 entity in 1 file: 0 errors"},
		{"several paths", []string{at("good"), at("more/org.yaml")}, 0, nil, "2 entities in 2 files"},
		{"no such --catalog dir", []string{"--catalog", at("nope"), at("good")}, 1, nil, "no such file"},
		{"bad flag", []string{"--nope", at("good")}, 2, nil, "flag provided but not defined"},
		{"duplicate", []string{at("dup.yaml")}, 1, []string{at("dup.yaml") + ":9: error: duplicate entity component:default/payments, already defined in " + at("dup.yaml") + ":1"}, ""},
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
	ticket := "apiVersion: tickets.acme.com/v1\nkind: Ticket\nmetadata:\n  name: t\nspec:\n  queue: "
	dir := writeFiles(t, map[string]string{
		"schemas/ticket.yml": "x-kigumi-kind: Ticket\nx-kigumi-api-version: tickets.acme.com/v1\ntype: object\nproperties:\n  queue: {enum: [ops, dev]}\n",
		"schemas/notes.json": `{"x-kigumi-kind": "Note", "x-kigumi-api-version": "notes.acme.com/v1", "type": "object"}`,
		"schemas/README.md":  "not a schema",
		"bad-schema/x.yml":   "type: object\n",
		"twice/a.yml":        "x-kigumi-kind: Ticket\nx-kigumi-api-version: tickets.acme.com/v1\n",
		"twice/b.yml":        "x-kigumi-kind: Ticket\nx-kigumi-api-version: tickets.acme.com/v1\n",
		"ok.yaml":            ticket + "ops\n",
		"wrong.yaml":         ticket + "sales\n",
		"queue/queue.yml":    "x-kigumi-kind: Queue\nx-kigumi-api-version: queues.acme.com/v1\nproperties:\n  feeds:\n    $ref: \"#/$defs/r\"\n    type: array\n    x-kigumi-default-kind: ticket\n    x-kigumi-relation: feeds\n    x-kigumi-inverse-relation: fedBy\n$defs:\n  r: {}\n",
		"queue.yaml":         "apiVersion: queues.acme.com/v1\nkind: Queue\nmetadata:\n  name: q\nspec:\n  feeds: [t, gone]\n",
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
		{"without the schema the kind is unknown", []string{"catalog", "validate", at("ok.yaml")}, 1, `unsupported apiVersion "tickets.acme.com/v1"`, ""},
		{"a schema file", []string{"catalog", "validate", "--extra-kind-schemas", at("schemas/ticket.yml"), at("ok.yaml")}, 0, "", "0 warnings"},
		{"no x-kigumi-kind", []string{"catalog", "validate", "--extra-kind-schemas", at("bad-schema"), at("ok.yaml")}, 1, "", at("bad-schema/x.yml") + ": no x-kigumi-kind"},
		{"two schemas for a kind", []string{"catalog", "validate", "--extra-kind-schemas", at("twice"), at("ok.yaml")}, 1, "", "two schemas for Ticket tickets.acme.com/v1: " + at("twice/a.yml") + " and " + at("twice/b.yml")},
		{"refs of an extra kind", []string{"catalog", "validate", "--extra-kind-schemas", at("queue"), "--extra-kind-schemas", at("schemas/ticket.yml"), "--catalog", at("ok.yaml"), at("queue.yaml")}, 1, "spec.feeds of queue.queues.acme.com:default/q refers to missing entity ticket.tickets.acme.com:default/gone", "1 error"},
		{"refs to a kind not loaded", []string{"catalog", "validate", "--extra-kind-schemas", at("queue"), at("queue.yaml")}, 1, "", `Queue (queues.acme.com/v1) from ` + at("queue/queue.yml") + `: spec.feeds: x-kigumi-default-kind: unknown kind "ticket"`},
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

// --server prints what the files' rules would change of the fields filled
// in on the catalog's other entities as notes, which never fail the check,
// even with --strict.
func TestCatalogValidateServerDefaults(t *testing.T) {
	answer := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, answer)
	}))
	defer srv.Close()
	dir := writeFiles(t, map[string]string{"rules.yaml": goodEntity})
	f := filepath.Join(dir, "rules.yaml")
	t.Setenv("KIGUMI_API_TOKEN", "kgm_test")
	for _, c := range []struct{ defaults, want string }{
		{`[{"rule": "defaultrule.defaults.kigumi:kigumi-system/team", "plugin": "catalog-defaults", "file": "F", "line": 9,
			"entities": 8, "filled": 12, "changed": 1, "unfilled": 3,
			"examples": ["component:default/a", "component:default/b", "component:default/c", "component:default/d"]}]`,
			"F:9: note: defaultrule.defaults.kigumi:kigumi-system/team (catalog-defaults) would fill 12 fields, change 1 and stop filling 3 on 8 entities in the catalog, such as component:default/a, component:default/b, component:default/c and 5 more\n"},
		{`[{"plugin": "env-labels", "entities": 1, "filled": 0, "changed": 0, "unfilled": 1, "examples": ["group:default/dev"]}]`,
			"note: env-labels's own configuration would stop filling 1 field on 1 entity in the catalog, such as group:default/dev\n"},
		{`[{"rule": "r", "plugin": "p", "entities": 2, "filled": 0, "changed": 2, "unfilled": 0, "examples": ["a", "b"]}]`,
			"note: r (p) would change 2 fields on 2 entities in the catalog, such as a, b\n"},
		{`[]`, "note: the files change no field filled in on the catalog's other entities\n"},
		{`null`, ""},
	} {
		answer = strings.ReplaceAll(`{"entities": [], "problems": [], "defaults": `+c.defaults+`}`, `"F"`, strconv.Quote(f))
		var stdout, stderr bytes.Buffer
		code := run([]string{"catalog", "validate", "--server", srv.URL, "--strict", f}, &stdout, &stderr)
		if want := strings.ReplaceAll(c.want, "F:", f+":"); code != 0 || stdout.String() != want {
			t.Errorf("exit %d:\n got %q\nwant %q", code, stdout.String(), want)
		}
	}
}

// --server has the live catalog check the files and reports its answer.
func TestCatalogValidateServer(t *testing.T) {
	var gotAuth, gotBody string
	answer := `{"entities": [
		{"ref": "component:default/payments", "file": "F", "line": 1, "existing": {"source": "git:svc/catalog-info.yaml", "line": 3}},
		{"ref": "component:default/hidden", "file": "F", "line": 6, "existing": {}},
		{"ref": "component:default/ledger", "file": "F", "line": 11}],
		"problems": [{"file": "F", "line": 11, "severity": "error", "message": "spec.dependsOn of component:default/ledger refers to missing entity component:default/ghost"},
		{"file": "F", "line": 6, "severity": "warning", "message": "spec.type: want string"}]}`
	status := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/_cap/catalog.v1/check" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(status)
		if status != 200 {
			fmt.Fprint(w, `{"error": {"code": "unauthorized", "message": "sign in"}}`)
			return
		}
		fmt.Fprint(w, answer)
	}))
	defer srv.Close()
	dir := writeFiles(t, map[string]string{"catalog-info.yaml": goodEntity, "more/x.yaml": devGroup})
	f := filepath.Join(dir, "catalog-info.yaml")
	answer = strings.ReplaceAll(answer, `"F"`, strconv.Quote(f))
	t.Setenv("KIGUMI_API_TOKEN", "kgm_test")

	var stdout, stderr bytes.Buffer
	code := run([]string{"catalog", "validate", "--server", srv.URL + "/", f}, &stdout, &stderr)
	if code != 1 || gotAuth != "Bearer kgm_test" || !strings.Contains(gotBody, `"name":`+strconv.Quote(f)) || !strings.Contains(gotBody, "payments") {
		t.Fatalf("exit %d, auth %q, body %s\n%s", code, gotAuth, gotBody, stderr.String())
	}
	for _, want := range []string{
		f + ":1: note: component:default/payments is already defined in git:svc/catalog-info.yaml:3:",
		f + ":6: note: component:default/hidden is already defined in the catalog:",
		f + ":6: warning: spec.type: want string",
		f + ":11: error: spec.dependsOn of component:default/ledger refers to missing entity component:default/ghost",
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout.String())
		}
	}
	if !strings.Contains(stderr.String(), "3 entities in 1 file: 1 error, 1 warning") {
		t.Errorf("summary: %s", stderr.String())
	}

	stdout.Reset()
	run([]string{"catalog", "validate", "--server", srv.URL, "--new", f}, &stdout, &stderr)
	if !strings.Contains(stdout.String(), f+":1: error: component:default/payments is taken: already defined in git:svc/catalog-info.yaml:3") ||
		!strings.Contains(stdout.String(), "component:default/hidden is taken: already defined in the catalog") {
		t.Errorf("--new:\n%s", stdout.String())
	}

	stderr.Reset()
	if code := run([]string{"catalog", "validate", "--server", srv.URL, dir}, &stdout, &stderr); code != 1 || !strings.Contains(gotBody, "x.yaml") {
		t.Errorf("a directory: exit %d, body %s", code, gotBody)
	}

	status = 401
	stderr.Reset()
	if code := run([]string{"catalog", "validate", "--server", srv.URL, f}, &stdout, &stderr); code != 1 ||
		!strings.Contains(stderr.String(), "401 Unauthorized: unauthorized: sign in (sign in with kigumi auth login --server "+srv.URL+", or set KIGUMI_API_TOKEN") {
		t.Errorf("401: exit %d: %s", code, stderr.String())
	}

	for _, args := range [][]string{
		{"--server", srv.URL, "--catalog", dir, f},
		{"--server", srv.URL, "--extra-kinds", "Role", f},
		{"--server", srv.URL, "--extra-kind-schemas", dir, f},
		{"--new", f},
	} {
		stderr.Reset()
		if code := run(append([]string{"catalog", "validate"}, args...), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "error:") {
			t.Errorf("%v: exit %d: %s", args, code, stderr.String())
		}
	}
}

func TestCatalogValidateServerLimits(t *testing.T) {
	files := map[string]string{}
	for i := range 101 {
		files[fmt.Sprintf("many/%03d.yaml", i)] = goodEntity
	}
	files["big/a.yaml"] = strings.Repeat("# x\n", 300_000)
	dir := writeFiles(t, files)
	for name, want := range map[string]string{"many": "101 files; the server checks at most 100", "big": "larger than 1 MiB"} {
		var stdout, stderr bytes.Buffer
		if code := run([]string{"catalog", "validate", "--server", "http://127.0.0.1:1", filepath.Join(dir, name)}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), want) {
			t.Errorf("%s: exit %d: %s", name, code, stderr.String())
		}
	}
}

// schema --server prints the contract as the live catalog applies it.
func TestCatalogSchemaServer(t *testing.T) {
	var gotAuth, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/_cap/catalog.v1/schema" {
			http.NotFound(w, r)
			return
		}
		gotAuth, gotQuery = r.Header.Get("Authorization"), r.URL.RawQuery
		if r.URL.Query().Get("kind") == "Widget" {
			w.WriteHeader(404)
			fmt.Fprint(w, `{"error": {"code": "unknown_kind", "message": "the catalog loads no kind \"Widget\""}}`)
			return
		}
		fmt.Fprint(w, `{"title": "live"}`)
	}))
	defer srv.Close()
	t.Setenv("KIGUMI_API_TOKEN", "kgm_test")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"catalog", "schema", "--server", srv.URL, "--kind", "Policy"}, &stdout, &stderr); code != 0 || stdout.String() != "{\"title\": \"live\"}\n" || gotAuth != "Bearer kgm_test" || gotQuery != "kind=Policy" {
		t.Errorf("exit %d, auth %q, query %q: %q %s", code, gotAuth, gotQuery, stdout.String(), stderr.String())
	}
	stderr.Reset()
	if code := run([]string{"catalog", "schema", "--server", srv.URL, "--kind", "Widget"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "404 Not Found: unknown_kind") {
		t.Errorf("Widget: exit %d: %s", code, stderr.String())
	}
	stderr.Reset()
	if code := run([]string{"catalog", "schema", "--server", srv.URL, "--extra-kind-schemas", "x"}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "leave out --extra-kind-schemas") {
		t.Errorf("with schemas: exit %d: %s", code, stderr.String())
	}
}
