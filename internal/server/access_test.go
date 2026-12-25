package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/logging"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/tracing"
)

// accessSetup is core with catalog and app, tracing on, writing its access
// lines, debug ones too, as mode says to the returned buffer; core's other
// lines go elsewhere.
func accessSetup(t *testing.T, mode string, more ...func(*Options)) (http.Handler, *bytes.Buffer) {
	t.Helper()
	g, err := graph.Resolve([]graph.Node{
		{Name: "catalog", Provides: []string{"catalog.v1"}, Mount: "/catalog"},
		{Name: "app", Requires: []string{"catalog.v1"}, Mount: "/app"},
	})
	if err != nil {
		t.Fatal(err)
	}
	tr, err := tracing.New(context.Background(), config.Tracing{}, tracing.Options{Exporter: keptSpans{tracetest.NewInMemoryExporter()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tr.Shutdown(context.Background()) })
	reg := registry.New(g)
	for _, n := range []string{"catalog", "app"} {
		c, err := plugin.NewURLClient(n, echoServer(t).URL, "tok-"+n)
		if err != nil {
			t.Fatal(err)
		}
		e := &registry.Entry{Name: n, Mount: "/" + n, Client: c, Token: "tok-" + n}
		if n == "app" {
			e.Requires = []string{"catalog.v1"}
		}
		reg.Add(e)
		reg.SetHealth(n, true, nil)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	access := logging.New(&buf, false, slog.LevelDebug, slog.LevelDebug) // core's, which adds trace_id
	o := Options{Registry: reg, Signer: signer, Auth: withGuest(nil, true), Tracing: tr, AccessLog: access, AccessMode: mode}
	for _, f := range more {
		f(&o)
	}
	return New(o), &buf
}

// accessLines are the access lines in buf, from its start.
func accessLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range strings.Lines(buf.String()) {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		if m["msg"] == "access" {
			out = append(out, m)
		}
	}
	buf.Reset()
	return out
}

// TestAccessLog: one line for each request core takes, its own endpoints
// and plugins' traffic alike, saying who, from where, which route, what
// answer and how long; health checks at debug.
func TestAccessLog(t *testing.T) {
	h, buf := accessSetup(t, "")
	rec := do(h, "GET", "/catalog/things/7?code=secret", map[string]string{"X-Test-Route": "GET /things/{id}", "User-Agent": "curl/8"})
	lines := accessLines(t, buf)
	if len(lines) != 1 {
		t.Fatalf("%d lines: %v", len(lines), lines)
	}
	l := lines[0]
	want := map[string]any{
		"level": "INFO", "http.request.method": "GET", "url.path": "/catalog/things/7", "http.route": "/",
		"kigumi.plugin": "catalog", "kigumi.route": "GET /things/{id}", "user.id": "user:default/guest",
		"client.address": "192.0.2.1", "http.response.status_code": float64(200), "user_agent.original": "curl/8",
		"request_id": rec.Header().Get("X-Request-Id"),
	}
	for k, v := range want {
		if l[k] != v {
			t.Errorf("%s: %v, want %v", k, l[k], v)
		}
	}
	if l["http.response.body.size"].(float64) != float64(rec.Body.Len()) || l["http.server.request.duration"].(float64) <= 0 || l["trace_id"] == nil {
		t.Errorf("size, duration or trace: %v", l)
	}
	if strings.Contains(buf.String(), "secret") {
		t.Error("the query is logged")
	}

	// Core's own endpoint, and its id a plugin's call carried on.
	do(h, "GET", "/_kigumi/me", map[string]string{"X-Request-Id": "abcdef0123456789"})
	if l := accessLines(t, buf); len(l) != 1 || l[0]["http.route"] != "GET /_kigumi/me" || l[0]["request_id"] != "abcdef0123456789" || l[0]["kigumi.plugin"] != nil {
		t.Errorf("core endpoint: %v", l)
	}
	// A plugin's own call is the plugin's, at debug; with a user's
	// identity, the user's.
	do(h, "GET", "/_kigumi/cap/catalog.v1/x", bearer("app"))
	if l := accessLines(t, buf); len(l) != 1 || l[0]["user.id"] != "plugin:default/app" || l[0]["level"] != "DEBUG" || l[0]["kigumi.plugin"] != "catalog" {
		t.Errorf("system call: %v", l)
	}
	do(h, "GET", "/_kigumi/health", nil)
	if l := accessLines(t, buf); len(l) != 1 || l[0]["level"] != "DEBUG" {
		t.Errorf("health: %v", l)
	}
}

// TestAccessModes: errors logs only answers of 400 and up; off, none.
func TestAccessModes(t *testing.T) {
	h, buf := accessSetup(t, "errors")
	do(h, "GET", "/catalog/x", nil)
	do(h, "GET", "/_kigumi/nope", nil)
	if l := accessLines(t, buf); len(l) != 1 || l[0]["http.response.status_code"] != float64(404) {
		t.Errorf("errors: %v", l)
	}
	// A redirect is no error.
	s := h.(*handler).s
	for code, want := range map[int]int{302: 0, 400: 1} {
		s.logAccess(httptest.NewRequest("GET", "/x", nil), "/", "rid", &accessWriter{info: &accessInfo{}, code: code}, time.Now())
		if l := accessLines(t, buf); len(l) != want {
			t.Errorf("%d: %d lines", code, len(l))
		}
	}
	h, buf = accessSetup(t, "off")
	do(h, "GET", "/_kigumi/nope", nil)
	if l := accessLines(t, buf); len(l) != 0 {
		t.Errorf("off: %v", l)
	}
}

// TestLogSchemaDocumented: every field an access line has is in the log
// schema of docs/operations/logs.md, and every field the schema says access
// lines have is there.
func TestLogSchemaDocumented(t *testing.T) {
	h, buf := accessSetup(t, "")
	do(h, "GET", "/catalog/x", map[string]string{"X-Test-Route": "GET /x"}) // with a plugin and its route
	got := map[string]bool{}
	for _, l := range accessLines(t, buf) {
		for k := range l {
			got[k] = true
		}
	}
	doc, err := os.ReadFile("../../docs/operations/logs.md")
	if err != nil {
		t.Fatal(err)
	}
	documented := map[string]bool{}
	for line := range strings.Lines(string(doc)) {
		cells := strings.Split(line, "|")
		if len(cells) == 7 && strings.HasSuffix(strings.TrimSpace(cells[1]), " name") { // the header
			continue
		}
		if len(cells) != 7 || !strings.HasPrefix(strings.TrimSpace(cells[1]), "`") || !strings.HasPrefix(strings.TrimSpace(cells[2]), "`") {
			continue // not a row of the log schema: | field | ECS | type | meaning | in |
		}
		field := strings.Trim(strings.TrimSpace(cells[1]), "`")
		in := strings.TrimSpace(cells[5])
		documented[field] = true
		if (in == "all" || strings.Contains(in, "access")) && !got[field] {
			t.Errorf("the log schema says access lines have %s; they do not", field)
		}
	}
	for k := range got {
		if !documented[k] {
			t.Errorf("access lines have %s, which the log schema does not list", k)
		}
	}
}
