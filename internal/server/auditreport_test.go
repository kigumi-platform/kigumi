package server

import (
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/audit"
	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	kspec "kigumi.sadman.xyz/kigumi/spec"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

// reportEnv is eventsSetup with plugin app, which provides cli-login.v1
// and declares audit type app.thing.make, recording to log (nil: audit
// off).
type reportEnv struct {
	h      *eventsEnv
	signer *identity.Signer
}

func reportSetup(t *testing.T, log *audit.Log) reportEnv {
	t.Helper()
	app := &manifest.Manifest{Name: "app", Provides: []string{"cli-login.v1"}, Audit: &manifest.Audit{Types: []kspec.AuditType{{
		Type: "app.thing.make", Description: "A thing was made.", Class: "entity_management", Severity: "low", Resource: "thing",
		Schema: map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
			"count": map[string]any{"type": "integer", "description": "How many."}}},
		Changes: map[string]kspec.AuditChange{"paused": {Description: "Paused."}, "spec.secretRef": {Description: "The secret.", Sensitive: true}},
	}}}}
	var env reportEnv
	env.h = eventsSetupWith(t, EventsOptions{}, extraPlugins{
		nodes:     []graph.Node{{Name: "app", Mount: "/app", Provides: []string{"cli-login.v1"}}},
		manifests: map[string]*manifest.Manifest{"app": app},
	}, func(o *Options) {
		env.signer = o.Signer
		if log != nil {
			o.Audit = &Audit{Log: log, Refuse: true, Source: AuditSourceFull}
		}
	})
	return env
}

func (e reportEnv) report(t *testing.T, plugin, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", auditReportPath, strings.NewReader(body))
	if plugin != "" {
		req.Header.Set("Authorization", "Bearer tok-"+plugin)
	}
	rec := httptest.NewRecorder()
	e.h.h.ServeHTTP(rec, req)
	checkSpec("POST", auditReportPath, rec)
	return rec
}

// A plugin records events of its own types and its capabilities', all or
// none; the actor is who core signed the identity for it as, never someone
// it names; the plugin is the reporter.
func TestAuditReport(t *testing.T) {
	_, l := auditSetup(t, audit.Options{})
	e := reportSetup(t, l)
	alice, err := e.signer.Sign(identity.Identity{Subject: "user:default/alice", Groups: []string{"group:default/dev"}}, "app", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	forOther, _ := e.signer.Sign(identity.Identity{Subject: "user:default/alice"}, "pub", time.Now())
	stale, _ := e.signer.Sign(identity.Identity{Subject: "user:default/alice"}, "app", time.Now().Add(-identity.TokenTTL-time.Hour))
	made := `{"type":"app.thing.make","outcome":"success","resource":{"type":"thing","id":"t1"},"data":{"count":2},"identity":"` + alice + `","requestId":"r-1"}`
	for _, c := range []struct {
		name, plugin, body string
		code               int
		errCode            string
	}{
		{"no token", "", `{"events":[` + made + `]}`, 401, "unauthenticated"},
		{"empty", "app", `{"events":[]}`, 400, "bad_request"},
		{"core's type", "app", `{"events":[{"type":"core.session.signin","outcome":"success"}]}`, 403, "audit_type_not_declared"},
		{"a capability it does not provide", "app", `{"events":[{"type":"workflow.run.start","outcome":"success"}]}`, 403, "audit_type_not_declared"},
		{"another plugin's type", "pub", `{"events":[` + made + `]}`, 403, "audit_type_not_declared"},
		{"identity for another plugin", "app", `{"events":[{"type":"app.thing.make","outcome":"success","identity":"` + forOther + `"}]}`, 400, "invalid_identity"},
		{"identity long expired", "app", `{"events":[{"type":"app.thing.make","outcome":"success","identity":"` + stale + `"}]}`, 400, "invalid_identity"},
		{"bad data, all or none", "app", `{"events":[` + made + `,{"type":"app.thing.make","outcome":"success","data":{"count":"x"}}]}`, 400, "bad_request"},
		{"bad outcome", "app", `{"events":[{"type":"app.thing.make","outcome":"maybe"}]}`, 400, "bad_request"},
		{"unknown field", "app", `{"events":[{"type":"app.thing.make","outcome":"success","who":"user:default/root"}]}`, 400, "bad_request"},
		{"actor from a plugin not trusted", "app", `{"events":[{"type":"app.thing.make","outcome":"success","actor":{"type":"user","sub":"user:default/root"}}]}`, 403, "actor_not_allowed"},
		{"own and capability's", "app", `{"events":[` + made + `,{"type":"cli-login.token.issue","outcome":"success","resource":{"type":"token","id":"k1"},"data":{"client":"kigumi on laptop","scopes":["*:read"]}}]}`, 200, ""},
	} {
		rec := e.report(t, c.plugin, c.body)
		if rec.Code != c.code || c.errCode != "" && errCode(t, rec) != c.errCode {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
	}
	got := auditEvents(t, l, "app.thing.make", "cli-login.token.issue")
	if len(got) != 2 {
		t.Fatalf("%d events, want 2 (from the last batch only): %+v", len(got), got)
	}
	m := got[0]
	if m.Actor.Type != "user" || m.Actor.Sub != "user:default/alice" || len(m.Actor.Via) != 1 || m.Actor.Via[0].Plugin != "app" ||
		m.Emitter.Reporter != "app" || m.Emitter.Name != "core" || m.Data["count"] != float64(2) || m.Resource.ID != "t1" || m.Request.ID != "r-1" {
		t.Errorf("own type: %+v", m)
	}
	if c := got[1]; c.Actor.Type != "plugin" || c.Actor.Sub != "plugin:default/app" || c.Emitter.Reporter != "app" || c.Class != "authentication" {
		t.Errorf("capability's type without identity: %+v", c)
	}
}

// A plugin's event says what changed, only in fields its type declares and
// never a sensitive one's values, and which action it is part of; its
// activity is the type's, other when the type says none.
func TestAuditReportChanges(t *testing.T) {
	_, l := auditSetup(t, audit.Options{})
	e := reportSetup(t, l)
	for _, c := range []struct {
		name, event string
		code        int
	}{
		{"undeclared field", `{"type":"app.thing.make","outcome":"success","changes":[{"field":"owner","from":"a","to":"b"}]}`, 400},
		{"object value", `{"type":"app.thing.make","outcome":"success","changes":[{"field":"paused","to":{"a":1}}]}`, 400},
		{"bad correlation", `{"type":"app.thing.make","outcome":"success","correlationId":"a b"}`, 400},
		{"bad status", `{"type":"app.thing.make","outcome":"success","status":42}`, 400},
		{"ok", `{"type":"app.thing.make","outcome":"success","correlationId":"run-7","status":201,"durationMs":12,
			"changes":[{"field":"paused","from":false,"to":true},{"field":"spec.secretRef","from":"vault:a","to":"vault:b"}]}`, 200},
	} {
		if rec := e.report(t, "app", `{"events":[`+c.event+`]}`); rec.Code != c.code {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
	}
	got := auditEvents(t, l, "app.thing.make")
	if len(got) != 1 {
		t.Fatalf("%d events, want 1", len(got))
	}
	g := got[0]
	want := []specaudit.Change{{Field: "paused", From: false, To: true}, {Field: "spec.secretRef", Redacted: true}}
	if !reflect.DeepEqual(g.Changes, want) || g.CorrelationID != "run-7" || g.Activity != "other" ||
		g.Request == nil || g.Request.Status != 201 || g.Request.DurationMS != 12 {
		t.Errorf("event: %+v %+v", g, g.Request)
	}
}

// With audit off core takes the events and records nothing; with its log
// full it answers 503; past the rate 429.
func TestAuditReportLimits(t *testing.T) {
	one := `{"events":[{"type":"app.thing.make","outcome":"success"}]}`
	if rec := reportSetup(t, nil).report(t, "app", one); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"recorded":0`) {
		t.Errorf("audit off: %d %s", rec.Code, rec.Body)
	}
	_, full := auditSetup(t, audit.Options{MaxSize: 1})
	if rec := reportSetup(t, full).report(t, "app", one); rec.Code != 503 || errCode(t, rec) != "audit_unavailable" {
		t.Errorf("log full: %d %s", rec.Code, rec.Body)
	}
	_, l := auditSetup(t, audit.Options{})
	e := reportSetup(t, l)
	batch := `{"events":[` + strings.Repeat(`{"type":"app.thing.make","outcome":"success"},`, 99) + `{"type":"app.thing.make","outcome":"success"}]}`
	for i := range 6 {
		if rec := e.report(t, "app", batch); rec.Code != 200 {
			t.Fatalf("batch %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	rec := e.report(t, "app", batch)
	if rec.Code != 429 || rec.Header().Get("Retry-After") == "" {
		t.Errorf("over the rate: %d %s", rec.Code, rec.Body)
	}
	if n := len(auditEvents(t, l, "app.thing.make")); n != 600 {
		t.Errorf("%d events recorded, want 600", n)
	}
}

// A trust-root plugin names the actor of what no request of theirs
// carried, such as a CI job's token exchanged.
func TestAuditReportTrustRootActor(t *testing.T) {
	_, l := auditSetup(t, audit.Options{})
	app := &manifest.Manifest{Name: "app", Provides: []string{"auth.v1", "token-exchange.v1"}, Auth: &manifest.Auth{Label: "Tokens"}}
	var signer *identity.Signer
	e := &reportEnv{h: eventsSetupWith(t, EventsOptions{}, extraPlugins{
		nodes:     []graph.Node{{Name: "app", Mount: "/app", Provides: []string{"auth.v1", "token-exchange.v1"}}},
		manifests: map[string]*manifest.Manifest{"app": app},
	}, func(o *Options) { signer = o.Signer; o.Audit = &Audit{Log: l, Refuse: true} })}
	e.signer = signer
	body := `{"events":[{"type":"token-exchange.token.exchange","outcome":"success","resource":{"type":"serviceaccount","id":"serviceaccount:default/deploy-bot"},
		"actor":{"type":"serviceaccount","sub":"serviceaccount:default/deploy-bot","credential":{"type":"federation"},"federation":{"issuer":"https://ci.example","subject":"repo:x:ref:main","jti":"j1"}},
		"data":{"rule":"main"}}]}`
	if rec := e.report(t, "app", body); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	alice, _ := signer.Sign(identity.Identity{Subject: "user:default/alice"}, "app", time.Now())
	both := `{"events":[{"type":"token-exchange.token.exchange","outcome":"success","identity":"` + alice + `","actor":{"type":"user","sub":"user:default/bob"}}]}`
	if rec := e.report(t, "app", both); rec.Code != 400 {
		t.Errorf("identity and actor: %d %s", rec.Code, rec.Body)
	}
	got := auditEvents(t, l, "token-exchange.token.exchange")
	if len(got) != 1 {
		t.Fatalf("%d events", len(got))
	}
	a := got[0].Actor
	if a.Type != "serviceaccount" || a.Sub != "serviceaccount:default/deploy-bot" || a.Federation == nil || a.Federation.JTI != "j1" ||
		len(a.Via) != 1 || a.Via[0].Plugin != "app" || got[0].Emitter.Reporter != "app" {
		t.Errorf("actor %+v", a)
	}
}
