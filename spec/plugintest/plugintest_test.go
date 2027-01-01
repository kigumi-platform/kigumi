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
		{"502 of its own", json(502, `{"error":{"code":"down","message":"down"}}`), "GET", "/api/mine/things", nil, "the plugin answered 502"},
		{"504 of its own", json(504, `{"error":{"code":"slow","message":"slow"}}`), "GET", "/_kigumi/cap/catalog.v1/entities", nil, "the plugin answered 504"},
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

// A provider must ask the permission provider what its contract's operation
// requires before answering a caller 2xx: the suite sees it through Core.
func TestRequiresAChecked(t *testing.T) {
	run := `{"id":"r1","workflow":"default/w","engine":"e","status":"succeeded","labels":[]}`
	for _, tt := range []struct {
		name    string
		asks    string // the permission the plugin asks, "" for none
		answer  int    // what the fake permission provider answers
		id      string
		wantErr string
	}{
		{"checked", "workflow.run.read", 200, "alice", ""},
		{"another permission", "workflow.log.read", 200, "alice", "workflow.v1: GET /_kigumi/cap/workflow.v1/runs/{id} answered 200 for a caller without asking permission.v1 any of [workflow.run.read]"},
		{"unchecked", "", 200, "alice", "without asking permission.v1"},
		{"no permission provider", "workflow.run.read", 404, "alice", ""},
		{"no caller", "", 200, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := New("tok").Provides("workflow.v1")
			core := s.Core(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(tt.answer) }))
			h := func(w http.ResponseWriter, r *http.Request) {
				if tt.asks != "" {
					req := httptest.NewRequest("POST", "/_kigumi/cap/permission.v1/authorize", strings.NewReader(`{"checks":[{"permission":"`+tt.asks+`"}]}`))
					req.Header.Set("X-Kigumi-Identity", r.Header.Get("X-Kigumi-Identity"))
					core.ServeHTTP(httptest.NewRecorder(), req)
				}
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(run))
			}
			hdr := http.Header{}
			if tt.id != "" {
				hdr.Set("X-Kigumi-Identity", tt.id)
			}
			if rec := serve(s, h, "GET", "/_kigumi/cap/workflow.v1/runs/r1", hdr); rec.Code != 200 {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			got := errs(s)
			if tt.wantErr == "" && strings.Contains(got, "permission.v1") || !strings.Contains(got, tt.wantErr) {
				t.Errorf("errors = %q, want %q", got, tt.wantErr)
			}
		})
	}
}

// What an earlier request asked does not cover a later one for the same
// caller.
func TestRequiresPerRequest(t *testing.T) {
	s := New("tok").Provides("workflow.v1")
	core := s.Core(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	asks := true
	h := func(w http.ResponseWriter, r *http.Request) {
		if asks {
			req := httptest.NewRequest("POST", "/_kigumi/cap/permission.v1/authorize", strings.NewReader(`{"checks":[{"permission":"workflow.run.read"}]}`))
			req.Header.Set("X-Kigumi-Identity", "alice")
			core.ServeHTTP(httptest.NewRecorder(), req)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"r1","workflow":"default/w","engine":"e","status":"succeeded","labels":[]}`))
	}
	hdr := http.Header{"X-Kigumi-Identity": {"alice"}}
	serve(s, h, "GET", "/_kigumi/cap/workflow.v1/runs/r1", hdr)
	if got := errs(s); strings.Contains(got, "permission.v1") {
		t.Fatalf("first: %s", got)
	}
	asks = false
	serve(s, h, "GET", "/_kigumi/cap/workflow.v1/runs/r1", hdr)
	if got := errs(s); !strings.Contains(got, "without asking permission.v1") {
		t.Errorf("second, unchecked: %q", got)
	}
}

// An answer that needed a check, served without Core, fails Main.
func TestRequiresWithoutCore(t *testing.T) {
	s := New("tok").Provides("workflow.v1")
	serve(s, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{}`)) }, "GET", "/_kigumi/cap/workflow.v1/runs/r1", http.Header{"X-Kigumi-Identity": {"alice"}})
	if !s.unseen["workflow.v1"] {
		t.Error("not noted")
	}
}

func TestBadgesReadAlike(t *testing.T) {
	const badges = "/_kigumi/cap/badge.v1/badges"
	for _, tt := range []struct{ path, badge, wantErr string }{
		{badges + "?entity=component:default/a", `{"text":"Failed","subject":"Deployment","icon":"cloud","label":"x"}`, ""},
		{badges + "?entity=component:default/a", `{"count":2,"icon":"cloud","label":"x"}`, "has no subject"},
		{badges + "?entity=component:default/a", `{"count":2,"subject":"Deployment","icon":"nope","label":"x"}`, "want one of home"},
		{badges + "?entity=component:default/a", `{"count":2,"subject":"Deployment","icon":"cloud","label":"Deployment: x"}`, "starts with its subject"},
		{badges + "?entity=component:default/a", `{"text":"failed","subject":"Deployment","icon":"cloud","label":"x"}`, "start it with a capital"},
		{badges, `{"count":2,"label":"x"}`, ""},
	} {
		s := New("tok").Provides("badge.v1")
		serve(s, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"items":{"a":` + tt.badge + `}}`))
		}, "GET", tt.path, nil)
		if got := errs(s); (tt.wantErr == "") != (got == "") || !strings.Contains(got, tt.wantErr) {
			t.Errorf("%s %s: %q, want %q", tt.path, tt.badge, got, tt.wantErr)
		}
	}
}
