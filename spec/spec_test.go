package spec_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/spec"
	"kigumi.sadman.xyz/kigumi/spec/openapitest"
)

func documents(t *testing.T) []string {
	t.Helper()
	caps, err := fs.Glob(spec.FS, "capabilities/*/openapi.yml")
	if err != nil {
		t.Fatal(err)
	}
	if len(caps) == 0 {
		t.Fatal("no capability contracts")
	}
	return append([]string{"core/openapi.yml", "plugin/openapi.yml"}, caps...)
}

// Every document parses, and every response schema in it compiles, so a
// broken document fails here rather than in a plugin's tests or api-docs.
func TestDocumentsAreValid(t *testing.T) {
	for _, name := range documents(t) {
		b, err := spec.FS.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		d, err := openapitest.Parse(b)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(d.Ops()) == 0 {
			t.Errorf("%s: no operations", name)
		}
		if err := d.CompileAll(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Every error everywhere has one shape: each document defines
// components.schemas.Error as core's (examples aside, so each can list its
// own codes), and every 4xx and 5xx response is JSON of that schema, or of
// an allOf that extends it.
func TestErrorsHaveOneShape(t *testing.T) {
	want := errorSchema(t, read(t, "core/openapi.yml"))
	for _, name := range documents(t) {
		doc := read(t, name)
		if got := errorSchema(t, doc); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: components.schemas.Error differs from core's", name)
		}
		paths, _ := doc["paths"].(map[string]any)
		for _, p := range sortedKeys(paths) {
			item, _ := paths[p].(map[string]any)
			for _, m := range sortedKeys(item) {
				op, ok := item[m].(map[string]any)
				if !ok {
					continue
				}
				responses, _ := op["responses"].(map[string]any)
				for _, code := range sortedKeys(responses) {
					if code[0] != '4' && code[0] != '5' || notErrors[strings.ToUpper(m)+" "+p+" "+code] {
						continue
					}
					if err := isError(doc, responses[code]); err != nil {
						t.Errorf("%s: %s %s %s: %v", name, strings.ToUpper(m), p, code, err)
					}
				}
			}
		}
	}
}

// Descriptions are Markdown, so a placeholder such as <mount> outside a code
// span is taken for an HTML tag and disappears from the rendered docs.
func TestDescriptionsHaveNoBareTags(t *testing.T) {
	code := regexp.MustCompile("`[^`]*`")
	tag := regexp.MustCompile(`<[a-zA-Z]`)
	for _, name := range documents(t) {
		var walk func(v any, at string)
		walk = func(v any, at string) {
			switch v := v.(type) {
			case map[string]any:
				for _, k := range sortedKeys(v) {
					walk(v[k], at+"/"+k)
				}
			case []any:
				for i, x := range v {
					walk(x, fmt.Sprintf("%s/%d", at, i))
				}
			case string:
				if (strings.HasSuffix(at, "/description") || strings.HasSuffix(at, "/summary")) &&
					tag.MatchString(code.ReplaceAllString(v, "")) {
					t.Errorf("%s: %s: put <placeholders> in backticks", name, at)
				}
			}
		}
		walk(read(t, name), "")
	}
}

const errorRef = "#/components/schemas/Error"

// notErrors are 5xx responses that report a state, not an error.
var notErrors = map[string]bool{
	"GET /_kigumi/health 503": true, // readiness: the plugins' statuses
}

func isError(doc map[string]any, resp any) error {
	r, _ := resp.(map[string]any)
	if ref, ok := r["$ref"].(string); ok {
		r, _ = pointer(doc, ref).(map[string]any)
	}
	content, _ := r["content"].(map[string]any)
	if len(content) != 1 || content["application/json"] == nil {
		return fmt.Errorf("must have application/json content only")
	}
	schema, _ := content["application/json"].(map[string]any)["schema"].(map[string]any)
	if schema["$ref"] == errorRef {
		return nil
	}
	if all, ok := schema["allOf"].([]any); ok {
		for _, s := range all {
			if s, ok := s.(map[string]any); ok && s["$ref"] == errorRef {
				return nil
			}
		}
	}
	return fmt.Errorf("schema must be %s or an allOf with it", errorRef)
}

func errorSchema(t *testing.T, doc map[string]any) any {
	t.Helper()
	s := pointer(doc, "#/components/schemas/Error")
	return stripExamples(s)
}

func stripExamples(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, x := range v {
			if k != "examples" {
				out[k] = stripExamples(x)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = stripExamples(x)
		}
		return out
	}
	return v
}

func pointer(doc map[string]any, ref string) any {
	var v any = doc
	for _, tok := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		m, _ := v.(map[string]any)
		v = m[strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")]
	}
	return v
}

// read decodes a document to plain JSON values (string keys).
func read(t *testing.T, name string) map[string]any {
	t.Helper()
	b, err := spec.FS.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var y any
	if err := yaml.Unmarshal(b, &y); err != nil {
		t.Fatal(err)
	}
	j, err := json.Marshal(y)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(j, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
