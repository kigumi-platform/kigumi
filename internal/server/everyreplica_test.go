package server

import (
	"context"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/audit"
)

// A reload or restart answers how each replica did, with the status of the
// one that answers, and its audit event names those that did not do it.
func TestEveryReplicaAnswers(t *testing.T) {
	ch := NoChanges()
	ch.Restarted = []string{"docs"}
	every := EveryReplica{Command: "cmd1", Replicas: []ReplicaResult{
		{Name: "a", Self: true, State: ReplicaDone, Changes: &ch},
		{Name: "b", State: ReplicaRejected, Message: "its kigumi.yml has problems", Problems: []string{"line 3: unknown key"}},
		{Name: "c", State: ReplicaTimeout, Message: "it stopped"}}}
	alone := EveryReplica{ReplicasError: "the database is unavailable"}
	var reload *Reload
	var fail error
	var by []string
	_, l := auditSetup(t, audit.Options{})
	e := eventsSetup(t, EventsOptions{}, func(o *Options) {
		o.Audit = &Audit{Log: l}
		o.Reload = func(_ context.Context, who string) (*Reload, error) { by = append(by, who); return reload, fail }
		o.Restart = func(_ context.Context, _, who string, _ bool) (EveryReplica, error) {
			by = append(by, who)
			return every, fail
		}
	})
	const reloadPath, restartPath = "/_kigumi/config/reload", "/_kigumi/plugins/sub/restart"
	call := func(path string, code int, has ...string) {
		t.Helper()
		rec := do(e.h, "POST", path, as("admin"))
		checkSpec("POST", path, rec)
		for _, h := range has {
			if rec.Code != code || !strings.Contains(rec.Body.String(), h) {
				t.Errorf("%s: %d %s, want %d with %s", path, rec.Code, rec.Body, code, h)
			}
		}
	}
	reload = &Reload{Changes: ch, EveryReplica: every}
	call(reloadPath, 200, `"warnings":[],"replicas":[{"name":"a","self":true,"state":"done","added":[]`, `{"name":"c","state":"timeout","message":"it stopped"}`)
	call(restartPath, 202, `"plugin":"sub","restarting":true,"replicas":[`, `"state":"rejected"`)
	reload = &Reload{Changes: ch, EveryReplica: alone}
	call(reloadPath, 200, `"replicasError":"the database is unavailable"`)
	fail = &RejectedConfig{Problems: []string{"line 1"}, EveryReplica: every}
	call(reloadPath, 422, `"problems":["line 1"]`, `"replicas":[`, `invalid_config`)
	fail = &BusyError{Message: "a reload is still under way"}
	call(reloadPath, 409, `"busy"`)
	call(restartPath, 409, `"busy"`, "still under way")

	if len(by) != 6 || by[0] != "user:default/admin" {
		t.Errorf("asked by %v", by)
	}
	got := auditEvents(t, l, "core.config.reload", "core.plugin.restart")
	if len(got) != 6 {
		t.Fatalf("%d events", len(got))
	}
	for i, want := range []string{"b c", "b c", "", "b c", "", ""} {
		var not []string
		list, _ := got[i].Data["notDone"].([]any)
		for _, n := range list {
			not = append(not, n.(string))
		}
		if strings.Join(not, " ") != want || (got[i].CorrelationID == "cmd1") != (want != "") {
			t.Errorf("event %d: %+v", i, got[i])
		}
	}
	if got[2].Data["othersAsked"] != false {
		t.Errorf("%+v", got[2].Data)
	}
}
