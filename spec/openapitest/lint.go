package openapitest

import (
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"

	"kigumi.sadman.xyz/kigumi/spec"
)

// Lint returns what makes the document fall short of kigumi's rules, beyond
// being valid:
//
//   - components.schemas.Error is core's error schema (examples aside, so
//     each document can list its own codes);
//   - every 4xx and 5xx response is JSON of that schema, or of an allOf that
//     extends it, unless the response says x-kigumi-not-error: true (it reports a
//     state, such as readiness);
//   - no description or summary has a bare <placeholder>, which Markdown
//     takes for an HTML tag and drops from the rendered docs.
func (d *Doc) Lint() []error {
	var errs []error
	if err := d.CompileAll(); err != nil {
		errs = append(errs, err)
	}
	want, err := coreError()
	if err != nil {
		return append(errs, err)
	}
	if got := stripExamples(d.at("/components/schemas/Error")); !reflect.DeepEqual(got, want) {
		errs = append(errs, fmt.Errorf("components.schemas.Error differs from core's"))
	}
	for _, op := range d.ops {
		ptr := "/paths/" + escape(op.Path) + "/" + strings.ToLower(op.Method) + "/responses"
		responses, _ := d.at(ptr).(map[string]any)
		for _, code := range sortedKeys(responses) {
			if code[0] != '4' && code[0] != '5' {
				continue
			}
			if err := d.isError(ptr + "/" + escape(code)); err != nil {
				errs = append(errs, fmt.Errorf("%s %s %s: %v", op.Method, op.Path, code, err))
			}
		}
	}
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
				bareTag.MatchString(codeSpan.ReplaceAllString(v, "")) {
				errs = append(errs, fmt.Errorf("%s: put <placeholders> in backticks", at))
			}
		}
	}
	walk(d.doc, "")
	return errs
}

var (
	codeSpan = regexp.MustCompile("`[^`]*`")
	bareTag  = regexp.MustCompile(`<[a-zA-Z]`)
)

const errorRef = "#/components/schemas/Error"

func (d *Doc) isError(ptr string) error {
	r, _ := d.deref(ptr)
	if r == nil {
		return fmt.Errorf("unresolved $ref")
	}
	if r["x-kigumi-not-error"] == true {
		return nil
	}
	content, _ := r["content"].(map[string]any)
	media, _ := content["application/json"].(map[string]any)
	want := 1
	if content["text/html"] != nil {
		want = 2 // the same error as a page, for a browser that asks for one
	}
	if len(content) != want || media == nil {
		return fmt.Errorf("must have application/json content, and at most text/html beside it")
	}
	schema, _ := media["schema"].(map[string]any)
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

var coreError = sync.OnceValues(func() (any, error) {
	b, err := spec.FS.ReadFile("core/openapi.yml")
	if err != nil {
		return nil, err
	}
	d, err := Parse(b)
	if err != nil {
		return nil, err
	}
	return stripExamples(d.at("/components/schemas/Error")), nil
})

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

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
