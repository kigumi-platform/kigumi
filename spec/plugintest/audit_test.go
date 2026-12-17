package plugintest

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// report posts body to s's Core as the plugin would.
func report(s *Suite, core http.Handler, body string) int {
	req := httptest.NewRequest("POST", auditPath, strings.NewReader(body))
	rec := httptest.NewRecorder()
	core.ServeHTTP(rec, req)
	return rec.Code
}

// An operation whose provider reports its audit event fails the suite when
// served without one; reported events are checked against the types the
// plugin may record, and kept for tests.
func TestAuditReported(t *testing.T) {
	s := New("tok").Provides("token-exchange.v1")
	core := s.Core(http.NotFoundHandler())
	exchange := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"accessToken":"x","issuedTokenType":"urn:ietf:params:oauth:token-type:access_token","tokenType":"Bearer","expiresIn":60,"serviceAccount":"serviceaccount:default/a","expiresAt":"2026-01-01T00:00:00Z"}`))
	}
	serve(s, exchange, "POST", "/_kigumi/cap/token-exchange.v1/exchange", nil)
	if got := strings.Join(s.auditProblems(), "\n"); !strings.Contains(got, "reported no token-exchange.token.exchange audit event") {
		t.Fatalf("unreported: %q", got)
	}
	s.AuditStatus(503)
	if code := report(s, core, `{"events":[{"type":"token-exchange.token.exchange","outcome":"success"}]}`); code != 503 || len(s.AuditEvents()) != 0 {
		t.Fatalf("refused: %d %v", code, s.AuditEvents())
	}
	s.AuditStatus(200)
	if code := report(s, core, `{"events":[{"type":"token-exchange.token.exchange","outcome":"success","data":{"rule":"main"}}]}`); code != 200 {
		t.Fatalf("taken: %d", code)
	}
	if got := s.auditProblems(); len(got) != 0 {
		t.Errorf("reported: %v", got)
	}
	report(s, core, `{"events":[{"type":"workflow.run.start","outcome":"success"},{"type":"token-exchange.token.exchange","outcome":"maybe","data":{"secret":"x"},
		"changes":[{"field":"rule","to":"x"}],"correlationId":"a b"}]}`)
	got := strings.Join(s.auditProblems(), "\n")
	for _, want := range []string{"reported workflow.run.start, which is neither", `outcome "maybe"`, "data:",
		"does not declare field rule among its changes", `correlationId "a b"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	if report(s, core, `{"events":[{"type":"x","outcome":"success","who":"me"}]}`) != 400 || !strings.Contains(errs(s), "not a batch") {
		t.Error("an unknown field passed")
	}
	if n := len(s.AuditEvents()); n != 3 {
		t.Errorf("%d events kept", n)
	}
}

// Without Core, a served operation whose provider reports its event fails.
func TestAuditWithoutCore(t *testing.T) {
	s := New("tok").Provides("cli-login.v1")
	serve(s, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }, "POST", "/_kigumi/cap/cli-login.v1/logout", nil)
	if got := strings.Join(s.auditProblems(), "\n"); !strings.Contains(got, "wrap the fake core") {
		t.Errorf("%q", got)
	}
}

// With Config, the README names every audit type the manifest declares.
func TestAuditTypesDocumented(t *testing.T) {
	readme := t.TempDir() + "/README.md"
	os.WriteFile(readme, []byte("## Audit events\n\n- `app.thing.make`\n"), 0o600)
	s := New("tok").Config(readme)
	s.manifest = []byte(`{"audit":{"types":[{"type":"app.thing.make"},{"type":"app.thing.drop"}]}}`)
	if got := strings.Join(s.auditProblems(), "\n"); !strings.Contains(got, "`app.thing.drop`") || strings.Contains(got, "`app.thing.make`") {
		t.Errorf("%q", got)
	}
}
