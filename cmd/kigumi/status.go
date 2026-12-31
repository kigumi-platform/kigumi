package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const statusUsage = `usage: kigumi plugin status [--server URL] [--json] [PLUGIN]

Prints every plugin's status in a running kigumi, as core's health monitor
sees it: how many of its replicas are ready, since when, the conditions
it reports, its restarts and its circuit breaker, after core's own conditions (its audit log's); with
PLUGIN, a plugin's name as kigumi.yml names it (or core), that plugin's in
full, each condition with its message and severity and its last restart
with why. Needs core.status.read. It exits 1 when a plugin is not ready or
core reports a problem: a condition False, of severity Error or Warning.

` + connectNote

// statusCondition is a condition as core's status answers it.
type statusCondition struct{ Type, Status, Reason, Message, Severity string }

// problem says whether c is one to tell people of: False, not Info.
func (c statusCondition) problem() bool { return c.Status == "False" && c.Severity != "Info" }

// tone is c's color: one that is False is as bad as its severity.
func (c statusCondition) tone() tone {
	switch {
	case c.Status == "True":
		return good
	case !c.problem():
		return noTone
	case c.Severity == "Warning":
		return warn
	}
	return bad
}

// statusReplica is a replica of core, or of a plugin, as core's status
// answers it.
type statusReplica struct {
	Name       string            `json:"name"`
	State      string            `json:"state"`
	Version    string            `json:"version,omitempty"`
	Config     string            `json:"config,omitempty"`
	Reason     string            `json:"reason,omitempty"`
	Message    string            `json:"message,omitempty"`
	Started    time.Time         `json:"started,omitzero"`
	Seen       time.Time         `json:"seen,omitzero"`
	Conditions []statusCondition `json:"conditions,omitempty"`
}

func (r statusReplica) stateWords() string {
	if r.State == "notReady" {
		return "not ready"
	}
	return r.State
}

// statusCoreAnswer is core itself in its status.
type statusCoreAnswer struct {
	Conditions []statusCondition
	Replicas   []statusReplica
}

type statusItem struct {
	Replicas              []statusReplica
	Name, Status, Message string
	Since                 time.Time
	Conditions            []statusCondition
	Restarts              int
	LivenessRestarts      int
	LastRestart           time.Time
	LastRestartReason     string
	Breaker               struct {
		State              string
		Failures, InFlight int
		Streams, Trips     int
	}
}

func statusCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plugin status", flag.ContinueOnError)
	server := serverFlag(fs)
	asJSON := fs.Bool("json", false, "print core's answer as JSON")
	if code, ok := parse(fs, args, statusUsage+"\nflags:\n", stdout, stderr); !ok {
		return code
	} else if fs.NArg() > 1 {
		fmt.Fprint(stderr, statusUsage)
		return 2
	}
	name := fs.Arg(0) // a plugin, as kigumi.yml names it
	base, token, err := connect(*server, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/_kigumi/status", nil)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	var out struct {
		Items []statusItem
		Core  statusCoreAnswer
	}
	var raw json.RawMessage
	if err := doJSON(r, &raw); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if name == "core" {
		return statusCore(out.Core, raw, *asJSON, stdout)
	}
	if name != "" {
		return statusOne(out.Items, raw, name, *asJSON, stdout, stderr)
	}
	code := 0
	for _, c := range out.Core.Conditions {
		if c.problem() {
			code = 1
		}
	}
	for _, it := range out.Items {
		if it.Status != "ready" {
			code = 1
		}
	}
	if *asJSON {
		stdout.Write(append(raw, '\n'))
		return code
	}
	tw := newTable(stdout)
	tw.head("PLUGIN\tSTATUS\tREPLICAS\tSINCE\tRESTARTS\tBREAKER\tCONDITIONS")
	if len(out.Core.Conditions) > 0 {
		fmt.Fprintf(tw, "core\t-\t%s\t-\t-\t-\t%s\n", replicasCell(out.Core.Replicas), conditionsCell(stdout, out.Core.Conditions))
	}
	for _, it := range out.Items {
		since := "-"
		if !it.Since.IsZero() {
			since = ago(time.Since(it.Since))
		}
		restarts := fmt.Sprint(it.Restarts)
		if it.LivenessRestarts > 0 {
			restarts += fmt.Sprintf(" (%d unresponsive)", it.LivenessRestarts)
		}
		br := stateText(stdout, it.Breaker.State)
		if it.Breaker.Failures > 0 {
			br += fmt.Sprintf(" (%d failing)", it.Breaker.Failures)
		}
		conds := conditionsCell(stdout, it.Conditions)
		if it.Message != "" && it.Status != "ready" {
			conds = strings.TrimPrefix(conds+" "+fmt.Sprintf("%q", it.Message), "- ")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", it.Name, stateText(stdout, it.Status), replicasCell(it.Replicas), since, restarts, br, conds)
	}
	tw.Flush()
	return code
}

// replicasCell is how many replicas are ready, "-" when core tells none
// apart.
func replicasCell(rs []statusReplica) string {
	if len(rs) == 0 {
		return "-"
	}
	ready := 0
	for _, r := range rs {
		if r.State == "ready" {
			ready++
		}
	}
	return fmt.Sprintf("%d/%d", ready, len(rs))
}

// printReplicas prints replicas as a table, under Replicas:; those of core
// with what names their config.
func printReplicas(stdout io.Writer, rs []statusReplica, core bool) {
	if len(rs) == 0 {
		return
	}
	fmt.Fprintln(stdout, paint(stdout, strong, "Replicas:"))
	tw := newTable(stdout)
	last := "MESSAGE"
	if core {
		last = "SEEN\tCONFIG\tMESSAGE"
	}
	tw.head("  NAME\tSTATE\tVERSION\tSTARTED\t" + last)
	age := func(t time.Time) string {
		if t.IsZero() {
			return "-"
		}
		return ago(max(0, time.Since(t)))
	}
	for _, r := range rs {
		msg := strings.TrimPrefix(r.Reason+": "+r.Message, ": ")
		if r.Message == "" {
			msg = r.Reason
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t", r.Name, stateText(stdout, r.stateWords()), or(r.Version, "-"), age(r.Started))
		if core {
			var ps []string
			for _, c := range r.Conditions {
				if c.Status == "False" {
					ps = append(ps, or(c.Message, c.Type))
				}
			}
			msg = strings.Join(ps, "; ")
			fmt.Fprintf(tw, "%s\t%s\t", age(r.Seen), or(r.Config, "-"))
		}
		fmt.Fprintln(tw, or(msg, "-"))
	}
	tw.Flush()
}

// conditionsCell is conditions in one cell: Type=Status/Reason each.
func conditionsCell(w io.Writer, cs []statusCondition) string {
	var out []string
	for _, c := range cs {
		s := c.Type + "=" + c.Status
		if c.Reason != "" {
			s += "/" + c.Reason
		}
		if c.problem() {
			s = paint(w, c.tone(), s)
		}
		out = append(out, s)
	}
	return or(strings.Join(out, " "), "-")
}

// statusCore prints core's replicas and its own conditions in full; 1 when one is a
// problem.
func statusCore(core statusCoreAnswer, raw json.RawMessage, asJSON bool, stdout io.Writer) int {
	code, cs := 0, core.Conditions
	for _, c := range cs {
		if c.problem() {
			code = 1
		}
	}
	if asJSON {
		var all struct{ Core json.RawMessage }
		json.Unmarshal(raw, &all)
		stdout.Write(append(all.Core, '\n'))
		return code
	}
	if len(cs) == 0 {
		fmt.Fprintln(stdout, "Core reports no conditions: it keeps no audit log.")
		return code
	}
	printReplicas(stdout, core.Replicas, true)
	printConditions(stdout, cs)
	return code
}

// printConditions prints conditions as a table, under Conditions:.
func printConditions(stdout io.Writer, cs []statusCondition) {
	fmt.Fprintln(stdout, paint(stdout, strong, "Conditions:"))
	tw := newTable(stdout)
	tw.head("  TYPE\tSTATUS\tREASON\tSEVERITY\tMESSAGE")
	for _, c := range cs {
		sev := "-"
		if c.Status == "False" {
			sev = or(c.Severity, "Error")
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\n", c.Type, paint(stdout, c.tone(), c.Status), or(c.Reason, "-"), sev, or(c.Message, "-"))
	}
	tw.Flush()
}

// statusOne prints one plugin's status in full, as kubectl describe does;
// 1 when it is not ready or there is none.
func statusOne(items []statusItem, raw json.RawMessage, name string, asJSON bool, stdout, stderr io.Writer) int {
	i := -1
	for j, it := range items {
		if it.Name == name {
			i = j
		}
	}
	if i < 0 {
		fmt.Fprintf(stderr, "error: no plugin %s\n", name)
		return 1
	}
	it := items[i]
	code := 0
	if it.Status != "ready" {
		code = 1
	}
	if asJSON {
		var all struct{ Items []json.RawMessage }
		json.Unmarshal(raw, &all)
		stdout.Write(append(all.Items[i], '\n'))
		return code
	}
	tw := newTable(stdout)
	since := "-"
	if !it.Since.IsZero() {
		since = ago(time.Since(it.Since)) + " ago"
	}
	fmt.Fprintf(tw, "Plugin:\t%s\n", it.Name)
	fmt.Fprintf(tw, "Status:\t%s, since %s\n", stateText(stdout, it.Status), since)
	if it.Message != "" {
		fmt.Fprintf(tw, "Message:\t%s\n", it.Message)
	}
	restarts := fmt.Sprint(it.Restarts)
	if !it.LastRestart.IsZero() {
		restarts += fmt.Sprintf(", last %s ago (%s)", ago(time.Since(it.LastRestart)), it.LastRestartReason)
	}
	fmt.Fprintf(tw, "Restarts:\t%s\n", restarts)
	fmt.Fprintf(tw, "Breaker:\t%s, %d failing, %d in flight, %d streams, %d trips\n", stateText(stdout, it.Breaker.State), it.Breaker.Failures, it.Breaker.InFlight, it.Breaker.Streams, it.Breaker.Trips)
	tw.Flush()
	printReplicas(stdout, it.Replicas, false)
	if len(it.Conditions) > 0 {
		printConditions(stdout, it.Conditions)
	}
	return code
}

// ago is d as kubectl prints ages: 45s, 12m, 3h, 2d.
func ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}
