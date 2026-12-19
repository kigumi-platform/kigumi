package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"
)

const auditHoldUsage = `usage: kigumi audit hold list|create|release [flags]

Legal holds on core's audit trail: a hold keeps the events it covers, in
core's audit log and in the audit sinks, whatever their retention says,
until it is released, such as while a lawsuit or an investigation needs
them. Holds are released, never deleted.

  list                       the active holds; --all with the released
  create --reason TEXT       place a hold on the events of --actor, on
                             --resource (or what it owned), of --type
                             (core.session.* for a prefix), of one action
                             (--correlation) and from --from to --to, each
                             when given; with none, every event.
                             --review-by marks when to look at it again
  release ID --reason TEXT   release a hold

list needs core.audit.hold.read or core.audit.hold.manage; create and
release need core.audit.hold.manage and a token with core:write, are
recorded in the audit trail, and are refused when the trail cannot record
them. Times are RFC 3339 or a date, 2026-12-31.
--json prints the plugin's answer.

` + connectNote

// auditHoldItem is a hold as the audit plugin answers it.
type auditHoldItem struct {
	ID            string     `json:"id"`
	Created       time.Time  `json:"created"`
	CreatedBy     string     `json:"createdBy"`
	Reason        string     `json:"reason"`
	Actor         string     `json:"actor,omitempty"`
	Resource      string     `json:"resource,omitempty"`
	Type          string     `json:"type,omitempty"`
	CorrelationID string     `json:"correlationId,omitempty"`
	From          *time.Time `json:"from,omitempty"`
	To            *time.Time `json:"to,omitempty"`
	ReviewBy      *time.Time `json:"reviewBy,omitempty"`
	Released      *time.Time `json:"released,omitempty"`
	ReleasedBy    string     `json:"releasedBy,omitempty"`
	ReleaseReason string     `json:"releaseReason,omitempty"`
}

// covers says which events a hold keeps, in one cell.
func (h auditHoldItem) covers() string {
	var parts []string
	for _, p := range [][2]string{{"actor", h.Actor}, {"resource", h.Resource}, {"type", h.Type}, {"correlation", h.CorrelationID}} {
		if p[1] != "" {
			parts = append(parts, p[0]+"="+p[1])
		}
	}
	if h.From != nil {
		parts = append(parts, "from="+h.From.Local().Format(time.DateOnly))
	}
	if h.To != nil {
		parts = append(parts, "to="+h.To.Local().Format(time.DateOnly))
	}
	if len(parts) == 0 {
		return "every event"
	}
	return strings.Join(parts, " ")
}

func auditHold(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, auditHoldUsage)
		return 2
	}
	sub, args := args[0], args[1:]
	if sub == "-h" || sub == "-help" || sub == "--help" || sub == "help" {
		fmt.Fprint(stdout, auditHoldUsage)
		return 0
	}
	if sub != "list" && sub != "create" && sub != "release" {
		fmt.Fprint(stderr, auditHoldUsage)
		return 2
	}
	// release takes the hold's id before its flags.
	var id string
	if sub == "release" {
		if !asksHelp(args) && (len(args) == 0 || strings.HasPrefix(args[0], "-")) {
			fmt.Fprintln(stderr, "error: release needs the hold's id: kigumi audit hold release ID --reason TEXT")
			return 2
		}
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			id, args = args[0], args[1:]
		}
	}
	fs := flag.NewFlagSet("audit hold "+sub, flag.ContinueOnError)
	server := serverFlag(fs)
	jsonOut := fs.Bool("json", false, "print the plugin's answer")
	all := fs.Bool("all", false, "list: the released holds too")
	body := map[string]string{}
	field := func(name, key, usage string) {
		fs.Func(name, usage, func(v string) error { body[key] = v; return nil })
	}
	field("reason", "reason", "why, such as a case number; one line, at most 500 characters")
	if sub == "create" {
		field("actor", "actor", "the events of this actor, such as user:default/bob")
		field("resource", "resource", "the events on this resource or what it owned, such as component:default/payments")
		field("type", "type", "the events of this type, or a prefix ending in *")
		field("correlation", "correlationId", "the events of this action, such as a run's id")
		field("from", "from", "the events from this time")
		field("to", "to", "the events before this time")
		field("review-by", "reviewBy", "when to review whether it is still needed")
	}
	if code, ok := parse(fs, args, auditHoldUsage+"\nflags:\n", stdout, stderr); !ok {
		return code
	}
	if fs.NArg() > 0 || (*all && sub != "list") || (sub == "list" && len(body) > 0) {
		fmt.Fprint(stderr, auditHoldUsage)
		return 2
	}
	if sub != "list" && body["reason"] == "" {
		fmt.Fprintf(stderr, "error: %s needs --reason\n", sub)
		return 2
	}
	base, token, err := connect(*server, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	// The holds are core's: the calls go to core, not to a plugin.
	c := auditClient{base: base, token: token, core: true}

	if sub == "list" {
		var raw json.RawMessage
		if err := c.get(ctx, "/holds", nil, &raw); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		var page struct {
			Items []auditHoldItem `json:"items"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			fmt.Fprintln(stderr, "error: cannot read the answer:", err)
			return 1
		}
		if *jsonOut {
			fmt.Fprintf(stdout, "%s\n", raw)
			return 0
		}
		tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tPLACED\tBY\tREASON\tCOVERS\tREVIEW BY\tSTATE")
		for _, h := range page.Items {
			state, review := "active", "-"
			if h.ReviewBy != nil {
				review = h.ReviewBy.Local().Format(time.DateOnly)
				if h.Released == nil && h.ReviewBy.Before(time.Now()) {
					state = "active, review overdue"
				}
			}
			if h.Released != nil {
				if !*all {
					continue
				}
				state = "released " + h.Released.Local().Format(time.DateOnly) + " by " + h.ReleasedBy + ": " + h.ReleaseReason
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", h.ID, h.Created.Local().Format(time.DateTime), oneLine(h.CreatedBy),
				oneLine(h.Reason), oneLine(h.covers()), review, oneLine(state))
		}
		tw.Flush()
		return 0
	}

	path := "/holds"
	if sub == "release" {
		path = "/holds/" + url.PathEscape(id) + "/release"
	}
	var raw json.RawMessage
	if err := c.do(ctx, "POST", path, nil, body, &raw); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	var h auditHoldItem
	if err := json.Unmarshal(raw, &h); err != nil {
		fmt.Fprintln(stderr, "error: cannot read the answer:", err)
		return 1
	}
	if *jsonOut {
		fmt.Fprintf(stdout, "%s\n", raw)
		return 0
	}
	if sub == "create" {
		fmt.Fprintf(stdout, "placed %s: keeps %s\n", h.ID, h.covers())
	} else {
		fmt.Fprintf(stdout, "released %s\n", h.ID)
	}
	return 0
}
