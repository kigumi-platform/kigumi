package contractcheck

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
)

const apiDocument = `openapi: 3.1.0
info: { title: t, version: "1" }
paths:
  /things:
    get:
      responses:
        "200":
          description: ok
          content: { application/json: { schema: { type: object, required: [ok] } } }
`

// plugin answers like a plugin would, with the answers the test sets.
func plugin(t *testing.T, answers map[string]string, docFetches *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/mine/openapi.yml" {
			docFetches.Add(1)
			w.Write([]byte(apiDocument))
			return
		}
		a, ok := answers[r.Method+" "+r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		code, body, _ := strings.Cut(a, " ")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(map[string]int{"200": 200, "400": 400, "418": 418}[code])
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func lookup(name string) (Plugin, bool) {
	return Plugin{Mount: "/mine", Provides: []string{"catalog.v1"}, OpenAPI: "/openapi.yml", Version: "1"}, name == "p"
}

func TestCheck(t *testing.T) {
	answers := map[string]string{
		"GET /_kigumi/health":                  `200 {"status":"ok"}`,
		"GET /_kigumi/manifest":                `200 {}`,
		"GET /_kigumi/cap/catalog.v1/entities": `400 {"error":"bad"}`,
		"GET /_kigumi/cap/permission.v1/x":     `200 {}`,
		"GET /api/mine/things":                 `200 {"ok":true}`,
		"GET /api/mine/bad":                    `418 {}`,
		"GET /mine/page":                       `200 {}`,
	}
	tests := []struct {
		path      string
		violation string // the document, "" for none
	}{
		{"/_kigumi/health", ""},
		{"/_kigumi/manifest", "plugin protocol"},
		{"/_kigumi/cap/catalog.v1/entities", "catalog.v1"},
		{"/_kigumi/cap/permission.v1/x", "permission.v1"},
		{"/api/mine/things", ""},
		{"/api/mine/bad", "API /mine"},
		{"/api/mine/missing", ""},
		{"/mine/page", ""},
	}
	for _, enforce := range []bool{false, true} {
		var fetches atomic.Int32
		srv := plugin(t, answers, &fetches)
		k := New(enforce, lookup, slog.New(slog.DiscardHandler))
		client := &http.Client{Transport: k.Wrap("p")(http.DefaultTransport)}
		for _, tt := range tests {
			before := testutil.ToFloat64(k.violations.WithLabelValues("p", tt.violation))
			resp, err := client.Get(srv.URL + tt.path)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			counted := testutil.ToFloat64(k.violations.WithLabelValues("p", tt.violation)) - before
			switch {
			case tt.violation == "" && resp.StatusCode == 502:
				t.Errorf("enforce=%v %s: replaced without a violation: %s", enforce, tt.path, body)
			case tt.violation != "" && counted != 1:
				t.Errorf("enforce=%v %s: counted %v violations of %s", enforce, tt.path, counted, tt.violation)
			case tt.violation != "" && enforce && (resp.StatusCode != 502 || !strings.Contains(string(body), `"contract_violation"`)):
				t.Errorf("enforce %s: %d %s", tt.path, resp.StatusCode, body)
			case tt.violation != "" && !enforce && resp.StatusCode == 502:
				t.Errorf("warn %s: the answer was replaced", tt.path)
			}
		}
		if n := fetches.Load(); n != 1 {
			t.Errorf("enforce=%v: API document fetched %d times", enforce, n)
		}
	}
}

func TestPassesBodiesThrough(t *testing.T) {
	var fetches atomic.Int32
	big := `{"ok":true,"pad":"` + strings.Repeat("x", maxBody) + `"}`
	srv := plugin(t, map[string]string{"GET /api/mine/things": "200 " + big}, &fetches)
	k := New(true, lookup, slog.New(slog.DiscardHandler))
	client := &http.Client{Transport: k.Wrap("p")(http.DefaultTransport)}
	resp, err := client.Get(srv.URL + "/api/mine/things")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != big {
		t.Errorf("a body too large to check: %d, %d bytes", resp.StatusCode, len(body))
	}
}

func TestUnregisteredPluginOnlyProtocol(t *testing.T) {
	var fetches atomic.Int32
	srv := plugin(t, map[string]string{"GET /api/mine/bad": "418 {}"}, &fetches)
	k := New(true, lookup, slog.New(slog.DiscardHandler))
	client := &http.Client{Transport: k.Wrap("other")(http.DefaultTransport)}
	resp, err := client.Get(srv.URL + "/api/mine/bad")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 418 || fetches.Load() != 0 {
		t.Errorf("%d, %d fetches", resp.StatusCode, fetches.Load())
	}
}
