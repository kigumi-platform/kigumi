package openapitest

import (
	"fmt"
	"strings"
	"testing"
)

const lintErrorSchema = `
  schemas:
    Error:
      type: object
      required: [error]
      properties:
        error:
          type: object
          required: [code, message]
          properties:
            code: { type: string, examples: [mine] }
            message: { type: string }
`

func lintDoc(t *testing.T, responses, description string) []error {
	t.Helper()
	d, err := Parse([]byte(fmt.Sprintf(`openapi: 3.1.0
info: { title: t, version: "1", description: %q }
paths:
  /x:
    get:
      responses:
%s
components:%s`, description, responses, lintErrorSchema)))
	if err != nil {
		t.Fatal(err)
	}
	return d.Lint()
}

func TestLint(t *testing.T) {
	ok := `        "200": { description: ok }
        "404":
          description: no
          content: { application/json: { schema: { $ref: "#/components/schemas/Error" } } }`
	tests := []struct {
		name, responses, description, want string
	}{
		{"clean", ok, "Under `/api<mount>`.", ""},
		{"bare placeholder", ok, "Under /api<mount>.", "put <placeholders> in backticks"},
		{"free-form error", `        "400": { description: no, content: { application/json: { schema: { type: object } } } }`, "", "GET /x 400: schema must be"},
		{"error without body", `        "400": { description: no }`, "", "GET /x 400: must have application/json content"},
		{"error as a page too", `        "503": { description: no, content: { application/json: { schema: { $ref: "#/components/schemas/Error" } }, text/html: { schema: { type: string } } } }`, "", ""},
		{"error only as a page", `        "503": { description: no, content: { text/html: { schema: { type: string } } } }`, "", "GET /x 503: must have application/json content"},
		{"allOf extending Error", `        "422": { description: no, content: { application/json: { schema: { allOf: [{ $ref: "#/components/schemas/Error" }, { properties: { fields: { type: object } } }] } } } }`, "", ""},
		{"a state, not an error", `        "503": { description: not ready, x-kigumi-not-error: true, content: { application/json: { schema: { type: object } } } }`, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, e := range lintDoc(t, tt.responses, tt.description) {
				got = append(got, e.Error())
			}
			all := strings.Join(got, "\n")
			if tt.want == "" && all != "" || !strings.Contains(all, tt.want) {
				t.Errorf("Lint = %q, want %q", all, tt.want)
			}
		})
	}
}

func TestLintErrorSchemaMustBeCores(t *testing.T) {
	d := MustParse([]byte(`openapi: 3.1.0
info: { title: t, version: "1" }
paths:
  /x:
    get:
      responses:
        "200": { description: ok }
components:
  schemas:
    Error: { type: object }
`))
	errs := d.Lint()
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "differs from core's") {
		t.Errorf("Lint = %v", errs)
	}
}
