package plugintest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func serve(s *Suite, h http.HandlerFunc, method, path string, header http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for k, v := range header {
		req.Header[k] = v
	}
	if req.Header.Get("Authorization") == "" {
		req.Header.Set("Authorization", "Bearer tok")
	}
	rec := httptest.NewRecorder()
	s.Handler(h).ServeHTTP(rec, req)
	return rec
}

func errs(s *Suite) string {
	var out []string
	for e := range s.errs {
		out = append(out, e)
	}
	return strings.Join(out, "\n")
}

func TestChecksProtocolAndContracts(t *testing.T) {
	json := func(code int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			w.Write([]byte(body))
		}
	}
	tests := []struct {
		name    string
		h       http.HandlerFunc
		method  string
		path    string
		header  http.Header
		wantErr string
	}{
		{"protocol ok", json(200, `{"status":"ok"}`), "GET", "/_kigumi/health", nil, ""},
		{"protocol bad body", json(200, `{}`), "GET", "/_kigumi/health", nil, "plugin protocol: GET /_kigumi/health: status 200: body does not match"},
		{"undocumented status", json(418, `{}`), "GET", "/_kigumi/health", nil, "status 418 not documented"},
		{"undocumented path", json(200, `{}`), "GET", "/_kigumi/other", nil, "plugin protocol: GET /_kigumi/other answered 200 but is not documented"},
		{"404 elsewhere is fine", json(404, `{}`), "GET", "/_kigumi/other", nil, ""},
		{"contract error shape", json(400, `{"error":"no"}`), "GET", "/_kigumi/cap/catalog.v1/entities", nil, "catalog.v1: GET /_kigumi/cap/catalog.v1/entities: status 400: body does not match"},
		{"without the token", json(418, `{}`), "GET", "/_kigumi/health", http.Header{"Authorization": {"Bearer other"}}, ""},
		{"traversal probe", json(301, ``), "GET", "/_kigumi/cap/catalog.v1/../x", nil, ""},
		{"own API under the forwarded mount", json(200, `{"ok":true}`), "GET", "/api/elsewhere/things", http.Header{"X-Forwarded-Prefix": {"/elsewhere"}}, ""},
		{"own API bad body", json(200, `{}`), "GET", "/api/mine/things", nil, "API /mine: GET /things: status 200: body does not match"},
		{"undocumented API", json(200, `{}`), "GET", "/api/other/things", nil, "API /other: GET /api/other/things answered 200 but API /other has no document"},
		{"undocumented API 404 is fine", json(404, `{}`), "GET", "/api/other/things", nil, ""},
	}
	api := []byte(`openapi: 3.1.0
info: { title: t, version: "1" }
paths:
  /things:
    get:
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema: { type: object, required: [ok] }
`)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := New("tok").Provides("catalog.v1").API("/mine", api)
			serve(s, tt.h, tt.method, tt.path, tt.header)
			got := errs(s)
			if tt.wantErr == "" && got != "" || !strings.Contains(got, tt.wantErr) {
				t.Errorf("errors = %q, want %q", got, tt.wantErr)
			}
		})
	}
}

func TestHandlerPassesTheResponseThrough(t *testing.T) {
	s := New("tok")
	rec := serve(s, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok"}`))
	}, "GET", "/_kigumi/health", nil)
	if rec.Code != 200 || rec.Body.String() != `{"status":"ok"}` || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("got %d %q %q", rec.Code, rec.Header(), rec.Body)
	}
	if e := errs(s); e != "" {
		t.Fatal(e)
	}
	if u := s.checker.Protocol().Untested(); strings.Contains(strings.Join(u, " "), "GET /_kigumi/health") {
		t.Errorf("health still untested: %q", u)
	}
}

// TestMetricsOwned: a plugin's tests fail on a metric not its to serve,
// and on its own names without a telemetry.metrics.prefix.
func TestMetricsOwned(t *testing.T) {
	text := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; version=0.0.4")
			w.Write([]byte(body))
		}
	}
	manifest := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(body))
		}
	}
	metrics := "# TYPE billing_jobs_total counter\nbilling_jobs_total{kind=\"a\"} 1\nworkqueue_depth 0\ncatalog_entities 3\ngo_goroutines 4\n"
	for _, c := range []struct {
		manifest string
		want     []string
	}{
		{`{"apiVersion": "kigumi/v1", "name": "billing", "version": "1.0.0", "telemetry": {"metrics": {"prefix": "billing"}}}`,
			[]string{"metrics: catalog_entities is not the plugin's to serve (foreign)", "metrics: go_goroutines is not the plugin's to serve (reserved)"}},
		{`{"apiVersion": "kigumi/v1", "name": "billing", "version": "1.0.0", "telemetry": {"metrics": {}}}`,
			[]string{`manifest: telemetry.metrics.prefix: say "billing"`}},
	} {
		s := New("tok")
		serve(s, manifest(c.manifest), "GET", "/_kigumi/manifest", nil)
		serve(s, text(metrics), "GET", "/_kigumi/metrics", nil)
		got := strings.Join(s.metricsOwned(), "\n")
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: lacks %q:\n%s", c.manifest, w, got)
			}
		}
		if strings.Contains(got, "workqueue_depth") || strings.Contains(got, "billing_jobs_total is not") {
			t.Errorf("refused a name the plugin may serve:\n%s", got)
		}
	}
}
