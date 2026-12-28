package server

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi/internal/audit"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	kspec "kigumi.sadman.xyz/kigumi/spec"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

// auditSetup is eventsSetup recording to an audit log of its own, with
// more making changes to Audit.
func auditSetup(t *testing.T, logOpts audit.Options, more ...func(*Audit)) (*eventsEnv, *audit.Log) {
	t.Helper()
	logOpts.Dir, logOpts.Instance = t.TempDir(), "test"
	l, err := audit.Open(logOpts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	a := &Audit{Log: l, Refuse: true, Source: AuditSourceFull}
	for _, f := range more {
		f(a)
	}
	e := eventsSetup(t, EventsOptions{}, func(o *Options) {
		o.Restart = func(_ context.Context, name, _ string, _ bool) (EveryReplica, error) {
			if name == "quiet" {
				return EveryReplica{}, ErrNotManaged
			}
			return EveryReplica{}, nil
		}
		o.Audit = a
	})
	return e, l
}

// auditEvents are the events l holds of type, checkpoints aside.
func auditEvents(t *testing.T, l *audit.Log, types ...string) []specaudit.Event {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(l.Dir(), "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var out []specaudit.Event
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(nil, 1<<20)
		for sc.Scan() {
			var e specaudit.Event
			if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
				t.Fatal(err)
			}
			if slices.Contains(types, e.Type) {
				out = append(out, e)
			}
		}
		_ = f.Close()
	}
	return out
}

// An audited core operation is recorded once served: who did it, on what,
// how it ended and why, with the request's id and route template.
func TestAuditRecordsCoreAction(t *testing.T) {
	e, l := auditSetup(t, audit.Options{})
	path := func(name string) string { return "/_kigumi/plugins/" + name + "/restart" }
	for _, c := range []struct {
		name string
		hdr  map[string]string
		code int
	}{
		{"sub", as("admin"), 202},
		{"sub", as("alice"), 403},
		{"quiet", as("admin"), 409},
	} {
		if rec := do(e.h, "POST", path(c.name), c.hdr); rec.Code != c.code {
			t.Fatalf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
	}
	// Not audited: nothing recorded.
	do(e.h, "GET", statusPath, as("admin"))

	got := auditEvents(t, l, "core.plugin.restart")
	if len(got) != 3 {
		t.Fatalf("%d events, want 3: %+v", len(got), got)
	}
	want := []struct{ outcome, reason, sub, plugin string }{
		{"success", "", "user:default/admin", "sub"},
		{"denied", "forbidden", "user:default/alice", "sub"},
		{"failure", "not_managed", "user:default/admin", "quiet"},
	}
	for i, w := range want {
		g := got[i]
		if g.Outcome != w.outcome || w.reason != "" && g.Reason != w.reason || g.Actor.Sub != w.sub || g.Actor.Type != "user" {
			t.Errorf("event %d: %s %q by %s %s, want %s %q by %s", i, g.Outcome, g.Reason, g.Actor.Type, g.Actor.Sub, w.outcome, w.reason, w.sub)
		}
		if g.Resource == nil || g.Resource.Type != "plugin" || g.Resource.Name != w.plugin {
			t.Errorf("event %d: resource %+v, want plugin %s", i, g.Resource, w.plugin)
		}
		if g.Request == nil || g.Request.Method != "POST" || g.Request.Route != "/_kigumi/plugins/{name}/restart" || g.Request.ID == "" {
			t.Errorf("event %d: request %+v", i, g.Request)
		} else if g.Request.Status != []int{202, 403, 409}[i] || g.Request.DurationMS < 0 {
			t.Errorf("event %d: status %d, duration %d", i, g.Request.Status, g.Request.DurationMS)
		}
		if g.Activity != "execute" {
			t.Errorf("event %d: activity %q, the type's execute", i, g.Activity)
		}
		if g.Source == nil || g.Source.IP == "" {
			t.Errorf("event %d: source %+v", i, g.Source)
		}
	}
}

// While the log cannot take events, an audited action is refused before
// anything is done (audit.onFailure: refuse), and done unrecorded when
// told to go on; an action not audited goes ahead either way.
func TestAuditRefusesWhenLogCannotWrite(t *testing.T) {
	for _, refuse := range []bool{true, false} {
		// A log already full: its start checkpoint fills it.
		e, _ := auditSetup(t, audit.Options{MaxSize: 1}, func(a *Audit) { a.Refuse = refuse })
		rec := do(e.h, "POST", "/_kigumi/plugins/sub/restart", as("admin"))
		want := 202
		if refuse {
			want = 503
		}
		if rec.Code != want {
			t.Errorf("refuse %v: %d %s, want %d", refuse, rec.Code, rec.Body, want)
		}
		if refuse && !json.Valid(rec.Body.Bytes()) {
			t.Errorf("refusal body %s", rec.Body)
		}
		if rec := do(e.h, "GET", statusPath, as("admin")); rec.Code != 200 {
			t.Errorf("refuse %v: status %d", refuse, rec.Code)
		}
	}
}

// audit.sourceIp says how much of the caller's address is kept.
func TestAuditSource(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"203.0.113.77", "203.0.113.0"},
		{"2001:db8:aa:bb::1", "2001:db8:aa::"},
		{"::ffff:198.51.100.9", "198.51.100.0"},
		{"not an address", ""},
	} {
		if got := truncateIP(c.in); got != c.want {
			t.Errorf("truncateIP(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	for _, mode := range []string{AuditSourceFull, AuditSourceTruncated, AuditSourceOff} {
		e, l := auditSetup(t, audit.Options{}, func(a *Audit) { a.Source = mode })
		do(e.h, "POST", "/_kigumi/plugins/sub/restart", as("admin"))
		got := auditEvents(t, l, "core.plugin.restart")
		if len(got) != 1 {
			t.Fatalf("%s: %d events", mode, len(got))
		}
		switch src := got[0].Source; mode {
		case AuditSourceOff:
			if src != nil {
				t.Errorf("off: source %+v", src)
			}
		default:
			if src == nil || src.IP == "" {
				t.Errorf("%s: source %+v", mode, src)
			}
		}
	}
}

// The same decision is recorded once in the window; another, or the same
// after it, again.
func TestRepeats(t *testing.T) {
	now := time.Unix(1000, 0)
	r := newRepeats()
	r.now = func() time.Time { return now }
	if !r.first("a") || r.first("a") || !r.first("b") {
		t.Fatal("first in window")
	}
	now = now.Add(auditRepeatWindow)
	if !r.first("a") {
		t.Error("after the window: not recorded again")
	}
}

// A reason is made of an error code or status, safe for the event's
// pattern; data keeps only what the type's schema allows, as its types.
func TestAuditReasonAndData(t *testing.T) {
	for in, want := range map[string]string{
		"capability_not_required": "capability_not_required",
		"Not Found":               "not_found",
		"42 x-y":                  "x_y",
		"":                        "",
	} {
		if got := reasonOf(in); got != want {
			t.Errorf("reasonOf(%q) = %q, want %q", in, got, want)
		}
	}
	if got := errorCode([]byte(`{"error":{"code":"not_managed","message":"m"}}`), 409); got != "not_managed" {
		t.Errorf("errorCode = %q", got)
	}
	if got := errorCode([]byte(`oops`), 502); got != "bad_gateway" {
		t.Errorf("errorCode of a plain body = %q", got)
	}
	typ, ok := kspecAuditType("core.session.expire")
	if !ok {
		t.Fatal("core.session.expire not declared")
	}
	got := fitData(typ, map[string]any{"reason": "idle", "extra": 1})
	if len(got) != 1 || got["reason"] != "idle" {
		t.Errorf("fitData = %v", got)
	}
	if got := fitData(typ, map[string]any{"reason": "made up"}); got != nil {
		t.Errorf("fitData kept a value outside the enum: %v", got)
	}
}

// Ending access is never refused for the audit trail: a sign-out goes
// ahead while the log cannot take its event.
func TestAuditNeverRefusesEndingAccess(t *testing.T) {
	_, l := auditSetup(t, audit.Options{MaxSize: 1})
	s := &server{audit: &Audit{Log: l, Refuse: true}, log: slog.New(slog.DiscardHandler)}
	for typ, want := range map[string]bool{"core.session.signout": true, "core.session.end": true, "core.plugin.restart": false} {
		var op kspec.OperationAudit
		op.Type = typ
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/x", nil)
		if !want {
			s.metrics = newMetrics(prometheus.NewRegistry(), nil)
		}
		if got := s.auditGate(w, r, &auditCall{op: op}); got != want {
			t.Errorf("%s: served %v, want %v (%d)", typ, got, want, w.Code)
		}
	}
}

// Every permission denial is recorded, the same one once in the window;
// a grant only of a permission audit.sensitivePermissions names.
func TestAuditRecordsDecisions(t *testing.T) {
	for _, sensitive := range []bool{false, true} {
		e, l := auditSetup(t, audit.Options{}, func(a *Audit) {
			if sensitive {
				a.Sensitive = []string{pluginsRestart}
			}
		})
		for range 2 {
			do(e.h, "POST", "/_kigumi/plugins/sub/restart", as("alice"))
			do(e.h, "POST", "/_kigumi/plugins/sub/restart", as("admin"))
		}
		got := auditEvents(t, l, "core.permission.check")
		want := 1
		if sensitive {
			want = 2
		}
		if len(got) != want {
			t.Fatalf("sensitive %v: %d events, want %d: %+v", sensitive, len(got), want, got)
		}
		d := got[0]
		if d.Outcome != "denied" || d.Actor.Sub != "user:default/alice" || d.Data["permission"] != pluginsRestart || d.Data["provider"] != "perm" || d.Reason == "" {
			t.Errorf("denial %+v", d)
		}
		if d.Request == nil || d.Request.Route != "/_kigumi/plugins/{name}/restart" {
			t.Errorf("denial's request %+v", d.Request)
		}
		if sensitive && (got[1].Outcome != "success" || got[1].Actor.Sub != "user:default/admin") {
			t.Errorf("grant %+v", got[1])
		}
	}
}

// A plugin refused a capability it does not require is recorded, once in
// the window for the same plugin, capability and reason.
func TestAuditRecordsRefusals(t *testing.T) {
	e, l := auditSetup(t, audit.Options{})
	for range 2 {
		if rec := do(e.h, "GET", "/_kigumi/cap/catalog.v1/entities", bearer("sub")); rec.Code != 403 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	got := auditEvents(t, l, "core.plugin.access")
	if len(got) != 1 {
		t.Fatalf("%d events: %+v", len(got), got)
	}
	g := got[0]
	if g.Outcome != "denied" || g.Reason != "capability_not_required" || g.Actor.Type != "plugin" || g.Actor.Sub != "plugin:default/sub" ||
		g.Resource == nil || g.Resource.ID != "catalog.v1" || g.Data["operation"] != "GET /entities" {
		t.Errorf("%+v %+v %v", g, g.Resource, g.Data)
	}
}

// Checks asked together, as a list is filtered, are one event per
// permission and answer, with how many there were; one check names its
// resource. A plugin checked for itself is the plugin.
func TestAuditDecisionBatches(t *testing.T) {
	_, l := auditSetup(t, audit.Options{})
	s := &server{audit: &Audit{Log: l}, decisions: newRepeats(), log: slog.New(slog.DiscardHandler)}
	ctx := t.Context()
	bob := &identity.Identity{Subject: "user:default/bob"}
	entity := func(n string) check {
		return check{Permission: "catalog.entity.read", Resource: &resource{"catalog-entity", "component:default/" + n}}
	}
	s.recordDecisions(ctx, bob, "catalog", []check{entity("a"), entity("b"), entity("c"), entity("d")},
		[]bool{false, false, true, false}, []string{"default-deny", "default-deny", "", "hidden"}, "rbac")
	s.recordDecisions(ctx, bob, "catalog", []check{entity("e")}, []bool{false}, []string{"default-deny"}, "rbac")
	notify := &identity.Identity{Subject: "plugin:default/notifications"}
	s.recordDecisions(ctx, notify, "catalog", []check{entity("a")}, []bool{false}, []string{"default-deny"}, "rbac")

	got := auditEvents(t, l, "core.permission.check")
	if len(got) != 4 {
		t.Fatalf("%d events: %+v", len(got), got)
	}
	if got[0].Reason != "default_deny" || got[0].Data["checks"] != float64(2) || got[0].Resource != nil {
		t.Errorf("batch of two denials: %+v %v", got[0], got[0].Data)
	}
	if got[1].Reason != "hidden" || got[1].Data["checks"] != nil {
		t.Errorf("batch of one denial: %+v %v", got[1], got[1].Data)
	}
	if r := got[2].Resource; r == nil || r.Type != "entity" || r.Kind != "component" || r.Name != "e" {
		t.Errorf("one check: resource %+v", r)
	}
	if a := got[3].Actor; a.Type != "plugin" || a.Sub != "plugin:default/notifications" || len(a.Via) != 1 || a.Via[0].Plugin != "catalog" {
		t.Errorf("plugin for itself: actor %+v", a)
	}
}

// The decisions of one call wait for the disk once, whatever their number:
// a page waits for them. One that is not valid doesn't take the others along.
func TestAuditDecisionsWaitOnce(t *testing.T) {
	_, l := auditSetup(t, audit.Options{})
	s := &server{audit: &Audit{Log: l}, decisions: newRepeats(), log: slog.New(slog.DiscardHandler)}
	reg := prometheus.NewRegistry()
	reg.MustRegister(l.Collector())
	writes := func() uint64 {
		t.Helper()
		fs, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range fs {
			if f.GetName() == "kigumi_audit_write_seconds" {
				return f.GetMetric()[0].GetHistogram().GetSampleCount()
			}
		}
		t.Fatal("no kigumi_audit_write_seconds")
		return 0
	}
	const n = 20
	checks, reasons := make([]check, n), make([]string, n)
	for i := range n {
		checks[i], reasons[i] = check{Permission: "catalog.entity.read"}, fmt.Sprintf("rule-%d", i)
	}
	before := writes()
	s.recordDecisions(t.Context(), &identity.Identity{Subject: "user:default/bob"}, "catalog", checks, make([]bool, n), reasons, "rbac")
	if got := writes() - before; got != 1 {
		t.Errorf("%d decisions: %d writes, want 1", n, got)
	}
	if got := auditEvents(t, l, "core.permission.check"); len(got) != n {
		t.Errorf("%d events, want %d", len(got), n)
	}

	rec := func(typ string) audit.Record {
		return audit.Record{Type: typ, Outcome: "denied", Reason: "permission_denied", Actor: specaudit.Actor{Type: "user", Sub: "user:default/eve"},
			Data: map[string]any{"permission": "catalog.entity.read", "provider": "rbac"}}
	}
	s.writeAudit(t.Context(), rec("core.permission.check"), rec("no.such.type"), rec("core.permission.check"))
	if got := auditEvents(t, l, "core.permission.check"); len(got) != n+2 {
		t.Errorf("with one that is not valid: %d events, want %d", len(got), n+2)
	}
}

// An operation's event takes its correlationId as the contract maps it:
// the run's id (runId) from the answer that started it, or from the path of an
// action on it; an id that cannot be one leaves the event without.
func TestAuditCorrelation(t *testing.T) {
	_, l := auditSetup(t, audit.Options{})
	s := &server{audit: &Audit{Log: l, Source: AuditSourceFull}, log: slog.New(slog.DiscardHandler)}
	call := func(method, path, body string, code int, answer string) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		c := s.auditCallFor(r, pluginCapPrefix+"/")
		if c == nil {
			t.Fatalf("%s %s: not audited", method, path)
		}
		c.body = []byte(body)
		w := &auditWriter{ResponseWriter: httptest.NewRecorder(), code: code}
		w.body.WriteString(answer)
		s.recordCall(r, &accessInfo{audit: c}, w)
	}
	call("POST", "/_kigumi/cap/workflow.v1/workflows/default/deploy/runs", `{"id":"k1","values":{}}`, 201, `{"id":"k1","href":"/x","external":false,"runId":"deploy-7"}`)
	call("POST", "/_kigumi/cap/workflow.v1/runs/deploy-7/actions", `{"action":"cancel"}`, 200, `{}`)
	call("POST", "/_kigumi/cap/workflow.v1/runs/"+strings.Repeat("x", 300)+"/actions", `{"action":"cancel"}`, 200, `{}`)
	got := auditEvents(t, l, "workflow.run.start", "workflow.run.act")
	if len(got) != 3 {
		t.Fatalf("%d events, want 3", len(got))
	}
	for i, want := range []string{"deploy-7", "deploy-7", ""} {
		if got[i].CorrelationID != want {
			t.Errorf("event %d (%s): correlationId %q, want %q", i, got[i].Type, got[i].CorrelationID, want)
		}
	}
	if got[0].Activity != "execute" || got[1].Activity != "update" || got[0].Request.Status != 201 {
		t.Errorf("activities %q %q, status %d", got[0].Activity, got[1].Activity, got[0].Request.Status)
	}
}

// Logs keep a caller's address only as far as audit.sourceIp keeps it in
// the trail.
func TestKeptIP(t *testing.T) {
	for _, c := range []struct {
		audit *Audit
		want  string
	}{
		{nil, "203.0.113.7"},
		{&Audit{Source: AuditSourceFull}, "203.0.113.7"},
		{&Audit{Source: AuditSourceTruncated}, "203.0.113.0"},
		{&Audit{Source: AuditSourceOff}, ""},
	} {
		s := &server{audit: c.audit}
		if got := s.keptIP("203.0.113.7"); got != c.want {
			t.Errorf("%+v: %q, want %q", c.audit, got, c.want)
		}
	}
}

// The access log keeps a caller's address and browser only as far as
// audit.sourceIp keeps them in the trail.
func TestAccessLogKeepsSourceAsAudit(t *testing.T) {
	for _, c := range []struct{ source, ip, ua string }{
		{AuditSourceFull, "192.0.2.1", "Probe/1"},
		{AuditSourceTruncated, "192.0.2.0", "Probe/1"},
		{AuditSourceOff, "", ""},
	} {
		l, err := audit.Open(audit.Options{Dir: t.TempDir(), Instance: "test"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		h, buf := accessSetup(t, "", func(o *Options) { o.Audit = &Audit{Log: l, Source: c.source} })
		req := httptest.NewRequest("GET", "/catalog/x", nil)
		req.RemoteAddr = "192.0.2.1:5000"
		req.Header.Set("User-Agent", "Probe/1")
		h.ServeHTTP(httptest.NewRecorder(), req)
		lines := accessLines(t, buf)
		if len(lines) == 0 {
			t.Fatalf("%s: no access line", c.source)
		}
		if got := lines[0]; got["client.address"] != c.ip || got["user_agent.original"] != c.ua {
			t.Errorf("%s: address %v, browser %v", c.source, got["client.address"], got["user_agent.original"])
		}
	}
}
