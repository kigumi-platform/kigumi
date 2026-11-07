package contract

import (
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec/openapitest"
)

func TestCheck(t *testing.T) {
	c := New()
	doc := openapitest.MustParse([]byte(`openapi: 3.1.0
info: { title: t, version: "1" }
paths:
  /things:
    get:
      responses:
        "200":
          description: ok
          content: { application/json: { schema: { type: object, required: [ok] } } }
`))
	api := &API{Mount: "/mine", Doc: doc, Skip: []string{"/openapi.yml"}}
	tests := []struct {
		name     string
		x        Exchange
		document string
		wantErr  string
	}{
		{"protocol", Exchange{Method: "GET", Path: "/_kigumi/health", Status: 200, ContentType: "application/json", Body: []byte(`{"status":"ok"}`)}, "plugin protocol", ""},
		{"protocol bad body", Exchange{Method: "GET", Path: "/_kigumi/health", Status: 200, ContentType: "application/json", Body: []byte(`{}`)}, "plugin protocol", "body does not match"},
		{"protocol undocumented", Exchange{Method: "GET", Path: "/_kigumi/other", Status: 200}, "plugin protocol", "not documented"},
		{"protocol 404", Exchange{Method: "GET", Path: "/_kigumi/other", Status: 404}, "plugin protocol", ""},
		{"contract", Exchange{Method: "GET", Path: "/_kigumi/cap/catalog.v1/entities", Provides: []string{"catalog.v1"}, Status: 400, ContentType: "application/json", Body: []byte(`{"error":"x"}`)}, "catalog.v1", "body does not match"},
		{"capability not provided", Exchange{Method: "GET", Path: "/_kigumi/cap/catalog.v1/entities", Status: 200}, "catalog.v1", "does not provide catalog.v1"},
		{"capability not provided 404", Exchange{Method: "GET", Path: "/_kigumi/cap/catalog.v1/entities", Status: 404}, "catalog.v1", ""},
		{"capability spec does not define", Exchange{Method: "GET", Path: "/_kigumi/cap/acme.v1/x", Status: 200}, "", ""},
		{"own API", Exchange{Method: "GET", Path: "/api/mine/things", API: api, Status: 200, ContentType: "application/json", Body: []byte(`{"ok":true}`)}, "API /mine", ""},
		{"own API undocumented", Exchange{Method: "POST", Path: "/api/mine/things", API: api, Status: 200}, "API /mine", "not documented"},
		{"own API skipped path", Exchange{Method: "GET", Path: "/api/mine/openapi.yml", API: api, Status: 200}, "API /mine", ""},
		{"API without a document", Exchange{Method: "GET", Path: "/api/mine/x", API: &API{Mount: "/mine"}, Status: 200}, "API /mine", "has no document"},
		{"API without a document 404", Exchange{Method: "GET", Path: "/api/mine/x", API: &API{Mount: "/mine"}, Status: 404}, "API /mine", ""},
		{"page", Exchange{Method: "GET", Path: "/mine/", API: api, Status: 200, ContentType: "text/html"}, "", ""},
		{"mount prefix is not a path prefix", Exchange{Method: "GET", Path: "/api/minex/things", API: api, Status: 200}, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			document, err := c.Check(tt.x)
			got := ""
			if err != nil {
				got = err.Error()
			}
			if document != tt.document || tt.wantErr == "" && got != "" || !strings.Contains(got, tt.wantErr) {
				t.Errorf("Check = %q, %q; want %q, %q", document, got, tt.document, tt.wantErr)
			}
		})
	}
}

func TestNeedsBody(t *testing.T) {
	for ct, want := range map[string]bool{
		"application/json": true, "application/json; charset=utf-8": true, "application/problem+json": true,
		"text/html": false, "text/event-stream": false, "": false,
	} {
		if NeedsBody(ct) != want {
			t.Errorf("NeedsBody(%q) = %v", ct, !want)
		}
	}
}
