package openapitest

import (
	"strings"
	"testing"
)

const doc = `openapi: 3.1.0
info: {title: t, version: "1"}
paths:
  /things/{name}:
    get:
      responses:
        200:
          description: ok
          content:
            application/json:
              schema: {$ref: "#/components/schemas/Thing"}
        4XX: {$ref: "#/components/responses/Error"}
  /files/{file}:
    get:
      responses:
        "200":
          description: a file
          content:
            text/css: {}
components:
  schemas:
    Thing:
      type: object
      required: [name]
      properties: {name: {type: string}}
  responses:
    Error:
      description: error
      content:
        application/json:
          schema:
            type: object
            required: [error]
`

func TestCheckResponse(t *testing.T) {
	d := MustParse([]byte(doc))
	for _, c := range []struct {
		method, path string
		status       int
		ct, body     string
		err          string
	}{
		{"GET", "/things/a", 200, "application/json", `{"name":"a"}`, ""},
		{"HEAD", "/things/a", 200, "application/json", ``, ""},
		{"GET", "/things/a", 200, "application/json; charset=utf-8", `{"name":1}`, "does not match"},
		{"GET", "/things/a", 200, "application/json", `{}`, "does not match /paths/~1things~1{name}/get/responses/200/content/application~1json/schema: at '': missing property 'name'"},
		{"GET", "/things/a", 404, "application/json", `{"error":{}}`, ""},
		{"GET", "/things/a", 404, "application/json", `{}`, "does not match"},
		{"GET", "/things/a", 503, "application/json", `{}`, "status 503 not documented"},
		{"GET", "/things/a", 200, "text/html", `x`, "content type text/html not documented"},
		{"POST", "/things/a", 200, "application/json", `{}`, "no documented operation"},
		{"GET", "/things/a/b", 200, "application/json", `{}`, "no documented operation"},
		{"GET", "/files/kit.css", 200, "text/css", `body{}`, ""},
	} {
		err := d.CheckResponse(c.method, c.path, c.status, c.ct, []byte(c.body))
		if c.err == "" && err != nil || c.err != "" && (err == nil || !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s %s %d: %v, want %q", c.method, c.path, c.status, err, c.err)
		}
	}
	if !d.Covers("/files/x") || d.Covers("/nope") {
		t.Error("Covers")
	}
}

// A mismatch names each failure by its place in the body, and the schema only
// by its pointer in the document: no schema library URLs.
func TestMismatch(t *testing.T) {
	d := MustParse([]byte(doc))
	err := d.CheckResponse("GET", "/things/a", 200, "application/json", []byte(`{"name":1}`))
	if err == nil {
		t.Fatal("no error")
	}
	got := err.Error()
	if want := "at '/name': got number, want string"; !strings.HasSuffix(got, want) {
		t.Errorf("got %q, want it to end in %q", got, want)
	}
	for _, s := range []string{"urn:", "file:", "jsonschema", "\n"} {
		if strings.Contains(got, s) {
			t.Errorf("%q has %q", got, s)
		}
	}
}

func TestUntested(t *testing.T) {
	d, err := Parse([]byte(`openapi: 3.1.0
info: {title: t, version: "1"}
paths:
  /a: {get: {responses: {"204": {description: ok}}}}
  /b: {get: {x-optional: true, responses: {"204": {description: ok}}}}
  /c: {get: {responses: {"204": {description: ok}}}}
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Untested(); strings.Join(got, ",") != "GET /a,GET /c" {
		t.Errorf("before: %v", got)
	}
	d.CheckResponse("GET", "/a", 204, "", nil)
	if got := d.Untested(); strings.Join(got, ",") != "GET /c" {
		t.Errorf("after: %v", got)
	}
}
