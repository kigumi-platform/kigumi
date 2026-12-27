package server

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/store"
)

// With several replicas of core the status is of all of them: each shares
// what it sees through the database, and any of them merges it to the same
// answer. A plugin that core runs has a process beside each replica; one
// that runs elsewhere is seen by each.

const (
	replicaReady    = "ready"
	replicaNotReady = "notReady" // its health check says that it takes no traffic
	replicaMissing  = "missing"  // it stopped answering without shutting down

	// rolloutFor is how long replicas may differ, as while one after the
	// other is replaced, before it is a problem.
	rolloutFor = 10 * time.Minute

	condReplicasCurrent = "ReplicasCurrent"
	condReachable       = "Reachable"
)

// replicaReport is what a replica shares of itself.
type replicaReport struct {
	Ready      bool               `json:"ready"`
	Conditions []plugin.Condition `json:"conditions"`
	Plugins    []pluginStatus     `json:"plugins"`
}

// coreReplica is a replica of core in the status.
type coreReplica struct {
	Name string `json:"name"`
	// Self is the one that answers.
	Self    bool      `json:"self,omitempty"`
	State   string    `json:"state"`
	Version string    `json:"version"`
	Config  string    `json:"config"` // names its config: others with the same have the same
	Started time.Time `json:"started"`
	Seen    time.Time `json:"seen"`
	// Conditions are its own.
	Conditions []plugin.Condition `json:"conditions"`
}

// Report is what h, a handler New made, shares with core's other replicas.
func Report(h http.Handler) func() []byte {
	s := h.(*handler).s
	return func() []byte {
		b, _ := json.Marshal(s.report())
		return b
	}
}

// NotReadyIn says whether report, what a replica shares, has its plugin name
// taking no requests. One that can't be read counts as such; a plugin it does
// not run does not.
func NotReadyIn(report []byte, name string) bool {
	var rep replicaReport
	if json.Unmarshal(report, &rep) != nil {
		return true
	}
	return slices.ContainsFunc(rep.Plugins, func(p pluginStatus) bool { return p.Name == name && !serving(p.Status) })
}

func (s *server) report() replicaReport {
	rec := httptest.NewRecorder()
	s.handleHealth(rec, nil)
	return replicaReport{Ready: rec.Code == http.StatusOK, Conditions: s.coreConditions(), Plugins: s.pluginStatuses()}
}

// replicaView is a replica with its report.
type replicaView struct {
	store.Replica
	self   bool
	report *replicaReport // nil when it did not share one that can be read
}

// everyStatus is the status over all replicas, this one's own without
// others or while the database is away.
func (s *server) everyStatus() (items []pluginStatus, conds []plugin.Condition, replicas []coreReplica) {
	own := s.report()
	if s.replicas == nil {
		return own.Plugins, own.Conditions, nil
	}
	all, now, err := s.replicas.Reports()
	if err != nil {
		s.log.Warn("the status is this replica's only", "error", err)
		return own.Plugins, own.Conditions, nil
	}
	var views []replicaView
	for _, r := range all {
		v := replicaView{Replica: r.Replica, self: r.ID == s.replicas.ID()}
		switch {
		case v.self:
			v.report, v.Alive = &own, true
		case r.Report != nil:
			var rep replicaReport
			if json.Unmarshal(r.Report, &rep) == nil {
				v.report = &rep
			}
		}
		views = append(views, v)
	}
	// One that came back under its name is not missing.
	views = slices.DeleteFunc(views, func(v replicaView) bool {
		return !v.Alive && slices.ContainsFunc(views, func(o replicaView) bool { return o.Alive && o.Name == v.Name })
	})
	if !slices.ContainsFunc(views, func(v replicaView) bool { return v.self }) {
		return own.Plugins, own.Conditions, nil // it has not joined yet
	}
	slices.SortStableFunc(views, func(a, b replicaView) int { return cmp.Compare(a.Name, b.Name) })
	return mergeStatus(views, now)
}

func mergeStatus(views []replicaView, now time.Time) (items []pluginStatus, conds []plugin.Condition, replicas []coreReplica) {
	var alive []replicaView
	for _, v := range views {
		r := coreReplica{Name: v.Name, Self: v.self, State: replicaMissing, Version: v.Version, Config: shortHash(v.ConfigHash),
			Started: v.Started.UTC(), Seen: v.Seen.UTC(), Conditions: []plugin.Condition{}}
		if v.Alive {
			r.State = replicaNotReady
			if v.report != nil {
				if r.Conditions = append(r.Conditions, v.report.Conditions...); v.report.Ready {
					r.State = replicaReady
				}
				alive = append(alive, v)
			}
		}
		replicas = append(replicas, r)
	}

	var each []said[[]plugin.Condition]
	for _, v := range alive {
		each = append(each, said[[]plugin.Condition]{v.Name, v.report.Conditions})
	}
	conds = append(mergeConditions(each), replicasCurrent(views, now))

	// The plugins in the order of the replica that answers, then those only
	// others have, as while a config rolls out.
	slices.SortStableFunc(alive, func(a, b replicaView) int {
		switch {
		case a.self == b.self:
			return 0
		case a.self:
			return -1
		}
		return 1
	})
	var names []string
	by := map[string][]said[pluginStatus]{}
	for _, v := range alive {
		for _, p := range v.report.Plugins {
			if by[p.Name] == nil {
				names = append(names, p.Name)
			}
			by[p.Name] = append(by[p.Name], said[pluginStatus]{v.Name, p})
		}
	}
	items = make([]pluginStatus, 0, len(names))
	for _, n := range names {
		items = append(items, mergePlugin(by[n]))
	}
	return items, conds, replicas
}

// said is what one replica says of something.
type said[T any] struct {
	replica string
	v       T
}

// replicasCurrent says whether the replicas are all there and alike.
func replicasCurrent(views []replicaView, now time.Time) plugin.Condition {
	c := plugin.Condition{Type: condReplicasCurrent, Status: "True", Reason: "Current"}
	var missing []string
	versions, configs := map[string][]string{}, map[string][]string{}
	var started, configured time.Time // the last change
	running := 0
	for _, v := range views {
		if !v.Alive {
			missing = append(missing, v.Name)
			continue
		}
		running++
		versions[v.Version] = append(versions[v.Version], v.Name)
		configs[v.ConfigHash] = append(configs[v.ConfigHash], v.Name)
		started, configured = later(started, v.Started), later(configured, v.ConfigSince)
	}
	differ := func(reason, what string, since time.Time) {
		c.Status, c.Reason, c.Severity = "False", reason, plugin.SeverityInfo
		c.Message = "Replicas run different " + what + ", as during a rollout"
		if now.Sub(since) > rolloutFor {
			c.Severity = plugin.SeverityWarning
			c.Message = fmt.Sprintf("Replicas have run different %s for over %d minutes", what, int(rolloutFor.Minutes()))
		}
	}
	switch {
	case len(missing) > 0:
		c.Status, c.Reason, c.Severity = "False", "ReplicaMissing", plugin.SeverityWarning
		c.Message = strings.Join(missing, ", ") + " stopped responding without shutting down"
	case len(versions) > 1:
		differ("VersionsDiffer", "versions", started)
		var parts []string
		for v, names := range versions {
			parts = append(parts, strings.Join(names, ", ")+": "+cmp.Or(v, "unknown"))
		}
		slices.Sort(parts)
		c.Message += ". " + strings.Join(parts, "; ")
	case len(configs) > 1:
		differ("ConfigsDiffer", "configs", configured)
		c.Message += ". Give each the same kigumi.yml and environment, then run kigumi reload"
	default:
		if running > 1 {
			c.Message = fmt.Sprintf("%d replicas run, with one version and config", running)
		}
	}
	return c
}

// shortHash is enough of a hash to tell a few apart.
func shortHash(h string) string {
	h = strings.TrimPrefix(h, "sha256:")
	return h[:min(8, len(h))]
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// condRank orders conditions by how much they matter.
func condRank(c plugin.Condition) int {
	switch {
	case c.Problem() && c.Severity != plugin.SeverityWarning:
		return 4
	case c.Problem():
		return 3
	case c.Status == "Unknown":
		return 2
	case c.Status == "False":
		return 1
	}
	return 0
}

// mergeConditions is, for each type, the worst any replica reports, with
// which replicas when not all report the same.
func mergeConditions(each []said[[]plugin.Condition]) []plugin.Condition {
	var types []string
	by := map[string][]said[plugin.Condition]{}
	for _, e := range each {
		for _, c := range e.v {
			if by[c.Type] == nil {
				types = append(types, c.Type)
			}
			by[c.Type] = append(by[c.Type], said[plugin.Condition]{e.replica, c})
		}
	}
	out := make([]plugin.Condition, 0, len(types))
	for _, t := range types {
		cs := by[t]
		worst := cs[0].v
		alike := len(cs) == len(each)
		for _, c := range cs[1:] {
			alike = alike && c.v.Status == worst.Status && c.v.Reason == worst.Reason && c.v.Message == worst.Message
			if condRank(c.v) > condRank(worst) {
				worst = c.v
			}
		}
		rank := condRank(worst)
		var parts []string
		for _, c := range cs {
			if condRank(c.v) != rank {
				continue
			}
			parts = append(parts, c.replica+": "+cmp.Or(c.v.Message, c.v.Reason, c.v.Status))
			if at := c.v.LastTransitionTime; at != nil && (worst.LastTransitionTime == nil || at.Before(*worst.LastTransitionTime)) {
				worst.LastTransitionTime = at
			}
		}
		if !alike && rank > 0 {
			worst.Message = strings.Join(parts, "; ")
		}
		out = append(out, worst)
	}
	return out
}

// serving says whether a plugin of status st takes traffic.
func serving(st registry.Status) bool {
	return st == registry.StatusReady || st == registry.StatusDegraded
}

// statusRank orders the statuses from good to bad.
var statusRank = map[registry.Status]int{registry.StatusReady: 0, registry.StatusDegraded: 1, registry.StatusStarting: 2, registry.StatusStopped: 3, registry.StatusUnhealthy: 4}

// mergePlugin is a plugin as each replica sees it, in one. It is ready when
// it is for all, and degraded when it takes traffic from some only.
func mergePlugin(each []said[pluginStatus]) pluginStatus {
	out := each[0].v
	if len(each) == 1 {
		return out
	}
	slices.SortStableFunc(each, func(a, b said[pluginStatus]) int { return cmp.Compare(a.replica, b.replica) })
	var conds []said[[]plugin.Condition]
	var not []string
	worst, managed := each[0].v, false
	out.Restarts, out.LivenessRestarts, out.LastRestart, out.LastRestartReason = 0, 0, time.Time{}, ""
	out.Breaker = BreakerView{State: breakerClosed}
	for _, e := range each {
		p := e.v
		managed = managed || p.Managed
		conds = append(conds, said[[]plugin.Condition]{e.replica, p.Conditions})
		if !serving(p.Status) {
			why := string(p.Status)
			if p.Message != "" {
				why += " (" + p.Message + ")"
			}
			not = append(not, e.replica+": "+why)
		}
		if statusRank[p.Status] > statusRank[worst.Status] {
			worst = p
		}
		out.Restarts += p.Restarts
		out.LivenessRestarts += p.LivenessRestarts
		if p.LastRestart.After(out.LastRestart) {
			out.LastRestart, out.LastRestartReason = p.LastRestart, p.LastRestartReason
		}
		out.Breaker = mergeBreaker(out.Breaker, p.Breaker)
	}
	out.Status, out.Message, out.Managed = worst.Status, worst.Message, managed
	out.Conditions = mergeConditions(conds)
	if len(not) > 0 && len(not) < len(each) {
		out.Status, out.Message = registry.StatusDegraded, ""
		c := plugin.Condition{Type: plugin.ConditionReplicas, Status: "False", Reason: "SomeNotReady", Severity: plugin.SeverityWarning,
			Message: fmt.Sprintf("%d of %d replicas ready. %s", len(each)-len(not), len(each), strings.Join(not, "; "))}
		if !managed {
			c.Type, c.Reason = condReachable, "NotFromEveryReplica"
			c.Message = "Not every replica of core can use it. " + strings.Join(not, "; ")
		}
		out.Conditions = append(slices.DeleteFunc(out.Conditions, func(x plugin.Condition) bool { return x.Type == c.Type && !x.Problem() }), c)
	}
	// All ready: since the last of them is. Else since the first is not.
	out.Since = time.Time{}
	for _, e := range each {
		at := e.v.Since
		switch {
		case serving(out.Status) && len(not) == 0:
			out.Since = later(out.Since, at)
		case !serving(e.v.Status) && !at.IsZero() && (out.Since.IsZero() || at.Before(out.Since)):
			out.Since = at
		}
	}
	if managed {
		out.Replicas = nil
		for _, e := range each {
			p := e.v
			v := plugin.ReplicaView{Name: e.replica, State: replicaNotReady, Version: p.Version, Since: p.Since, Message: p.Message, Conditions: p.Conditions}
			if serving(p.Status) {
				v.State = replicaReady
			} else {
				v.Message = cmp.Or(v.Message, "It is "+string(p.Status))
			}
			out.Replicas = append(out.Replicas, v)
		}
	}
	return out
}

func mergeBreaker(a, b BreakerView) BreakerView {
	rank := map[string]int{breakerClosed: 0, breakerHalfOpen: 1, breakerOpen: 2}
	if rank[b.State] > rank[a.State] {
		a.State, a.Until = b.State, b.Until
	} else if b.State == a.State {
		a.Until = later(a.Until, b.Until)
	}
	a.Failures = max(a.Failures, b.Failures)
	a.InFlight, a.Streams, a.Trips = a.InFlight+b.InFlight, a.Streams+b.Streams, a.Trips+b.Trips
	return a
}
