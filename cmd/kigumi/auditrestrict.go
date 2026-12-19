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

const auditRestrictionUsage = `usage: kigumi audit restriction list|create|lift [flags]

Restrictions in the audit plugin's store (GDPR Art. 18): a restricted
person shows as a pseudonym, in their events and in others' events about
them up to the cutoff, on the Audit page, in searches and in exports.
Nothing is deleted: the signed bundle for auditors, core's audit log and
the sinks keep the originals until their retention ends. Restrictions are
lifted, never deleted.

  list                           the active restrictions; --all with the
                                 lifted
  create USER --reason TEXT      restrict a person's events up to
                                 --cutoff (now when not given); says how
                                 many events it covers first
  lift ID --reason TEXT          lift a restriction

Each needs audit.restriction.manage; create and lift are recorded in the
audit trail, naming the person only by the pseudonym, and refused when the
trail cannot record them. Nobody may restrict their own events. --cutoff
is RFC 3339 or a date, 2026-12-31, the end of which it is.
--json prints the plugin's answer.

` + connectNote

// auditRestrictionItem is a restriction as the audit plugin answers it.
type auditRestrictionItem struct {
	ID         string     `json:"id"`
	Subject    string     `json:"subject"`
	Pseudonym  string     `json:"pseudonym"`
	Cutoff     time.Time  `json:"cutoff"`
	Reason     string     `json:"reason"`
	Created    time.Time  `json:"created"`
	CreatedBy  string     `json:"createdBy"`
	Lifted     *time.Time `json:"lifted,omitempty"`
	LiftedBy   string     `json:"liftedBy,omitempty"`
	LiftReason string     `json:"liftReason,omitempty"`
}

func auditRestriction(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, auditRestrictionUsage)
		return 2
	}
	sub, args := args[0], args[1:]
	if sub == "-h" || sub == "-help" || sub == "--help" || sub == "help" {
		fmt.Fprint(stdout, auditRestrictionUsage)
		return 0
	}
	if sub != "list" && sub != "create" && sub != "lift" {
		fmt.Fprint(stderr, auditRestrictionUsage)
		return 2
	}
	// create takes the person, lift the restriction's id, before flags.
	var arg string
	if sub != "list" {
		if !asksHelp(args) && (len(args) == 0 || strings.HasPrefix(args[0], "-")) {
			what := map[string]string{"create": "the person: kigumi audit restriction create user:default/bob --reason TEXT",
				"lift": "the restriction's id: kigumi audit restriction lift ID --reason TEXT"}[sub]
			fmt.Fprintf(stderr, "error: %s needs %s\n", sub, what)
			return 2
		}
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			arg, args = args[0], args[1:]
		}
	}
	fs := flag.NewFlagSet("audit restriction "+sub, flag.ContinueOnError)
	server := serverFlag(fs)
	mount := fs.String("mount", "/audit", "where the audit plugin is mounted")
	jsonOut := fs.Bool("json", false, "print the plugin's answer")
	all := fs.Bool("all", false, "list: the lifted restrictions too")
	reason := fs.String("reason", "", "why, such as the request's ticket; one line, at most 500 characters")
	cutoff := fs.String("cutoff", "", "create: the person's events up to this time; now when not given")
	if code, ok := parse(fs, args, auditRestrictionUsage+"\nflags:\n", stdout, stderr); !ok {
		return code
	}
	if fs.NArg() > 0 || !strings.HasPrefix(*mount, "/") || (*all && sub != "list") || (*cutoff != "" && sub != "create") ||
		(sub == "list" && *reason != "") {
		fmt.Fprint(stderr, auditRestrictionUsage)
		return 2
	}
	if sub != "list" && *reason == "" {
		fmt.Fprintf(stderr, "error: %s needs --reason\n", sub)
		return 2
	}
	base, token, err := connect(*server, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	c := auditClient{base: base, token: token, mount: *mount}

	switch sub {
	case "list":
		var raw json.RawMessage
		if err := c.get(ctx, "/restrictions", nil, &raw); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		var page struct {
			Items []auditRestrictionItem `json:"items"`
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
		fmt.Fprintln(tw, "ID\tPERSON\tPSEUDONYM\tUP TO\tREASON\tBY\tSTATE")
		for _, x := range page.Items {
			state := "active"
			if x.Lifted != nil {
				if !*all {
					continue
				}
				state = "lifted " + x.Lifted.Local().Format(time.DateOnly) + " by " + x.LiftedBy + ": " + x.LiftReason
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", x.ID, oneLine(x.Subject), x.Pseudonym, x.Cutoff.Local().Format(time.DateTime),
				oneLine(x.Reason), oneLine(x.CreatedBy), oneLine(state))
		}
		tw.Flush()
		return 0
	case "create":
		q := url.Values{"subject": {arg}}
		if *cutoff != "" {
			q.Set("cutoff", *cutoff)
		}
		var preview struct {
			Did, About int64
		}
		if err := c.get(ctx, "/restrictions/preview", q, &preview); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		// The person is named once, here, so the request repeats it.
		body := map[string]string{"subject": arg, "confirm": arg, "reason": *reason}
		if *cutoff != "" {
			body["cutoff"] = *cutoff
		}
		var raw json.RawMessage
		if err := c.do(ctx, "POST", "/restrictions", nil, body, &raw); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		var x auditRestrictionItem
		if err := json.Unmarshal(raw, &x); err != nil {
			fmt.Fprintln(stderr, "error: cannot read the answer:", err)
			return 1
		}
		if *jsonOut {
			fmt.Fprintf(stdout, "%s\n", raw)
			return 0
		}
		fmt.Fprintf(stdout, "restricted %s as %s (%s): %d events they did and %d about them, up to %s\n",
			x.Subject, x.Pseudonym, x.ID, preview.Did, preview.About, x.Cutoff.Local().Format(time.DateTime))
		return 0
	}
	var raw json.RawMessage
	if err := c.do(ctx, "POST", "/restrictions/"+url.PathEscape(arg)+"/lift", nil, map[string]string{"reason": *reason}, &raw); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if *jsonOut {
		fmt.Fprintf(stdout, "%s\n", raw)
		return 0
	}
	fmt.Fprintf(stdout, "lifted %s\n", arg)
	return 0
}
