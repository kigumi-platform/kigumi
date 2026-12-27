package server

import (
	"slices"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/store"
)

func aReplica(name string, now time.Time, report *replicaReport) replicaView {
	return replicaView{Replica: store.Replica{ID: name, Name: name, Version: "v1", ConfigHash: "sha256:0123456789abcdef", ConfigSince: now.Add(-time.Hour),
		Started: now.Add(-time.Hour), Seen: now, Alive: true}, report: report}
}

func aPlugin(status registry.Status, managed bool, since time.Time, conds ...plugin.Condition) pluginStatus {
	p := pluginStatus{Managed: managed, Breaker: BreakerView{State: breakerClosed, InFlight: 1}}
	p.Name, p.Status, p.Since, p.Conditions, p.Restarts = "one", status, since, conds, 1
	return p
}

func cond(cs []plugin.Condition, typ string) plugin.Condition {
	if i := slices.IndexFunc(cs, func(c plugin.Condition) bool { return c.Type == typ }); i >= 0 {
		return cs[i]
	}
	return plugin.Condition{}
}

// TestMergeStatus: any replica merges the same status, which names the
// replicas that differ.
func TestMergeStatus(t *testing.T) {
	now := time.Unix(100000, 0).UTC()
	early, late := now.Add(-time.Hour), now.Add(-time.Minute)
	full := plugin.Condition{Type: "AuditRecording", Status: "False", Reason: "Full", Message: "The log is full"}
	fine := plugin.Condition{Type: "AuditRecording", Status: "True", Reason: "Writing"}
	restart := plugin.Condition{Type: "ConfigCurrent", Status: "False", Reason: "RestartNeeded", Severity: "Info", Message: "restart core to apply server"}
	rep := func(p pluginStatus, cs ...plugin.Condition) *replicaReport {
		return &replicaReport{Ready: true, Plugins: []pluginStatus{p}, Conditions: cs}
	}
	views := []replicaView{
		aReplica("a", now, rep(aPlugin("ready", true, early), fine, restart)),
		aReplica("b", now, rep(aPlugin("starting", true, late), full, restart)),
		aReplica("c", now, rep(aPlugin("ready", true, early), fine, restart)),
	}
	for self := range views {
		vs := slices.Clone(views)
		vs[self].self = true
		items, conds, replicas := mergeStatus(vs, now)
		if len(replicas) != 3 || !replicas[self].Self || replicas[1].State != replicaReady || replicas[0].Config != "01234567" {
			t.Errorf("replicas %+v", replicas)
		}
		if c := cond(conds, "AuditRecording"); c.Status != "False" || c.Message != "b: The log is full" {
			t.Errorf("one replica's problem: %+v", c)
		}
		if c := cond(conds, "ConfigCurrent"); c.Message != restart.Message {
			t.Errorf("what all report: %+v", c)
		}
		if c := cond(conds, condReplicasCurrent); c.Status != "True" {
			t.Errorf("%+v", c)
		}
		it := items[0]
		if len(items) != 1 || it.Status != "degraded" || !it.Since.Equal(late) || it.Restarts != 3 || it.Breaker.InFlight != 3 || len(it.Replicas) != 3 || it.Replicas[1].State != replicaNotReady {
			t.Errorf("plugin %+v", it)
		}
		if c := cond(it.Conditions, plugin.ConditionReplicas); c.Message != "2 of 3 replicas ready. b: starting" || !c.Problem() {
			t.Errorf("plugin's condition %+v", c)
		}
	}

	// None has it: as bad as the worst. All have it: since the last does.
	views[0].report, views[2].report = rep(aPlugin("unhealthy", true, early)), rep(aPlugin("unhealthy", true, early))
	if items, _, _ := mergeStatus(views, now); items[0].Status != "unhealthy" || len(items[0].Conditions) != 0 {
		t.Errorf("%+v", items[0])
	}
	views[0].report, views[1].report, views[2].report = rep(aPlugin("ready", true, early)), rep(aPlugin("ready", true, late)), rep(aPlugin("ready", true, early))
	if items, _, _ := mergeStatus(views, now); items[0].Status != "ready" || !items[0].Since.Equal(late) {
		t.Errorf("%+v", items[0])
	}

	// One that runs elsewhere, which one replica cannot reach.
	views[0].report, views[1].report, views[2].report = rep(aPlugin("ready", false, early)), rep(aPlugin("unhealthy", false, late)), rep(aPlugin("ready", false, early))
	items, _, _ := mergeStatus(views, now)
	if c := cond(items[0].Conditions, condReachable); items[0].Status != "degraded" || items[0].Replicas != nil || c.Message != "Not every replica of core can use it. b: unhealthy" {
		t.Errorf("%+v", items[0])
	}
}

func TestReplicasCurrent(t *testing.T) {
	now := time.Unix(100000, 0).UTC()
	for _, tc := range []struct {
		what             string
		change           func(b *replicaView)
		reason, severity string
	}{
		{"alike", func(*replicaView) {}, "Current", ""},
		{"gone", func(b *replicaView) { b.Alive = false }, "ReplicaMissing", "Warning"},
		{"another version just now", func(b *replicaView) { b.Version, b.Started = "v2", now.Add(-time.Minute) }, "VersionsDiffer", "Info"},
		{"another version for long", func(b *replicaView) { b.Version = "v2" }, "VersionsDiffer", "Warning"},
		{"another config just now", func(b *replicaView) { b.ConfigHash, b.ConfigSince = "x", now }, "ConfigsDiffer", "Info"},
		{"another config for long", func(b *replicaView) { b.ConfigHash = "x" }, "ConfigsDiffer", "Warning"},
	} {
		vs := []replicaView{aReplica("a", now, nil), aReplica("b", now, nil)}
		tc.change(&vs[1])
		if c := replicasCurrent(vs, now); c.Reason != tc.reason || c.Severity != tc.severity {
			t.Errorf("%s: %+v", tc.what, c)
		}
	}
}
