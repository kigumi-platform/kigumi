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
  /b: {get: {x-kigumi-optional: true, responses: {"204": {description: ok}}}}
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

func TestUndocumentedFields(t *testing.T) {
	d := MustParse([]byte(`openapi: 3.1.0
info: {title: t, version: "1"}
paths:
  /list:
    get:
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema:
                type: object
                properties:
                  items: {type: array, items: {$ref: "#/components/schemas/Item"}}
                  labels: {type: object, additionalProperties: {type: string}}
                  meta: {type: object}
                  either: {anyOf: [{type: object, properties: {a: {type: string}}}, {type: object, properties: {b: {type: string}}}]}
components:
  schemas:
    Item:
      allOf:
        - type: object
          properties: {id: {type: string}}
        - type: object
          properties: {reason: {type: object, properties: {type: {type: string}}}}
`))
	check := func(body string) error {
		return d.CheckResponse("GET", "/list", 200, "application/json", []byte(body))
	}
	for _, ok := range []string{
		`{}`,
		`{"items":[{"id":"1","reason":{"type":"direct"}}]}`,
		`{"labels":{"anything":"goes"},"meta":{"free":"form"}}`,
		`{"either":{"a":"x"}}`, `{"either":{"b":"y"}}`,
	} {
		if err := check(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	err := check(`{"items":[{"id":"1","reason":{"type":"group","ref":"g"}},{"id":"2","via":"g"}],"extra":true,"either":{"c":1}}`)
	if err == nil {
		t.Fatal("undocumented fields accepted")
	}
	for _, want := range []string{"'/extra'", "'/items/0/reason/ref'", "'/items/1/via'", "'/either/c'"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%v lacks %s", err, want)
		}
	}
}

func TestCheckResponseOpen(t *testing.T) {
	d := MustParse([]byte(doc))
	body := []byte(`{"name":"a","added":true}`)
	if err := d.CheckResponse("GET", "/things/a", 200, "application/json", body); err == nil || !strings.Contains(err.Error(), "'/added'") {
		t.Errorf("strict: %v", err)
	}
	if err := d.CheckResponseOpen("GET", "/things/a", 200, "application/json", body); err != nil {
		t.Errorf("open: %v", err)
	}
	if err := d.CheckResponseOpen("GET", "/things/a", 200, "application/json", []byte(`{"added":true}`)); err == nil {
		t.Error("open let a missing required field through")
	}
}

// A document with kigumi's extensions by their old names is refused.
func TestOldExtensionNames(t *testing.T) {
	_, err := Parse([]byte("openapi: 3.1.0\ninfo: {title: t, version: '1'}\npaths:\n  /a:\n    get:\n      x-optional: true\n      responses: {'200': {description: ok}}\n"))
	if err == nil || !strings.Contains(err.Error(), "x-optional is now x-kigumi-optional") {
		t.Errorf("%v", err)
	}
}
