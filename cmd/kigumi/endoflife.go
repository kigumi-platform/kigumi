package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
)

const endOfLifeUsage = `usage: kigumi end-of-life show <entity> [--json]
       kigumi end-of-life list [--entities] [--owner REF] [--within REF] [--environment REF]
                               [--state STATE] [--software NAME] [--json]

show lists the software an entity runs that has a support date: until when
it is supported, and which version to move to.

list does so for everything you can read in the catalog, by software, or by
entity with --entities. What ends first comes first.

  kigumi end-of-life show checkout
  kigumi end-of-life list --state ended --owner group:default/shop
  kigumi end-of-life list --entities --software php

An entity is a ref such as component:default/checkout. Without a kind it is
a component (for --owner a group, for --environment an environment), and
without a namespace in default. STATE is ended, endingSoon, securityOnly,
supported, noEndAnnounced or unknown.

` + connectNote

// endOfLifeAPI is the end-of-life plugin's own API, at its usual mount.
const endOfLifeAPI = "/api/end-of-life"

// endOfLifePage is how many rows are asked for at a time.
const endOfLifePage = 200

// cliSoftware and cliEndOfLife are the parts of its answers the CLI prints.
type cliSoftware struct {
	Title        string   `json:"title"`
	Version      string   `json:"version"`
	Release      string   `json:"release"`
	State        string   `json:"state"`
	Until        string   `json:"until"`
	Days         *int     `json:"days"`
	MoveTo       string   `json:"moveTo"`
	LeftOut      string   `json:"leftOut"`
	Environments []string `json:"environments"`
	Company      *struct {
		Reason string `json:"reason"`
	} `json:"company"`

	Entities int `json:"entities"` // of a row by software
	Owners   []struct {
		Ref string `json:"ref"`
	} `json:"owners"`
	Teams int `json:"teams"`
}

type cliEndOfLife struct {
	Ref   string `json:"ref"`
	Owner *struct {
		Ref string `json:"ref"`
	} `json:"owner"`
	State   string        `json:"state"`
	Known   bool          `json:"known"`
	Message string        `json:"message"`
	Items   []cliSoftware `json:"items"`
}

// supportWords are the states as the plugin's page has them.
var supportWords = map[string]string{
	"ended": "Out of support", "endingSoon": "Ends soon", "securityOnly": "Security fixes only", "supported": "Supported",
	"noEndAnnounced": "No end announced", "unknown": "Not known",
}

func supportWord(state string) string { return cmpOr(supportWords[state], state) }

func (s *cliSoftware) name() string {
	return strings.TrimSpace(s.Title + " " + cmpOr(s.Version, s.Release))
}

// until is the last day with the days left, "-" without one.
func (s *cliSoftware) until() string {
	switch {
	case s.Until == "":
		return "-"
	case s.Days == nil:
		return s.Until
	case *s.Days < 0:
		return fmt.Sprintf("%s (%s ago)", s.Until, dayCount(-*s.Days))
	case *s.Days == 0:
		return s.Until + " (today)"
	}
	return fmt.Sprintf("%s (in %s)", s.Until, dayCount(*s.Days))
}

func dayCount(n int) string {
	if n == 1 {
		return "1 day"
	}
	return strconv.Itoa(n) + " days"
}

// endOfLifeCmd runs kigumi end-of-life <show|list>.
func endOfLifeCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "show":
			return endOfLifeShow(ctx, args[1:], stdout, stderr)
		case "list":
			return endOfLifeList(ctx, args[1:], stdout, stderr)
		case "help", "-h", "-help", "--help":
			fmt.Fprint(stdout, endOfLifeUsage)
			return 0
		}
	}
	fmt.Fprint(stderr, endOfLifeUsage)
	return 2
}

func endOfLifeShow(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("end-of-life show", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "print the answer as JSON")
	server := serverFlag(fs)
	var entity string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		entity, args = args[0], args[1:]
	}
	if code, done := parse(fs, args, endOfLifeUsage+"\nflags:\n", stdout, stderr); !done {
		return code
	}
	if entity == "" || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "error: give one entity, such as component:default/checkout")
		return 2
	}
	ref, err := entityref.Parse(entity, "component")
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 2
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	base, token, err := connect(*server, stderr)
	if err != nil {
		return fail(err)
	}
	var raw json.RawMessage
	if err := getJSON(ctx, base+endOfLifeAPI+"/entity?"+url.Values{"ref": {ref.String()}}.Encode(), token, &raw); err != nil {
		return fail(err)
	}
	if *jsonOut {
		return printJSON(stdout, stderr, raw)
	}
	var got cliEndOfLife
	if err := json.Unmarshal(raw, &got); err != nil {
		return fail(err)
	}
	fmt.Fprintf(stdout, "%s: %s\n", ref, supportWord(got.State))
	if !got.Known && got.Message != "" {
		fmt.Fprintln(stdout, plain(got.Message))
	}
	if len(got.Items) == 0 {
		return 0
	}
	fmt.Fprintln(stdout)
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SOFTWARE\tSUPPORT\tUNTIL\tMOVE TO\tNOTE")
	for _, i := range got.Items {
		note := ""
		if i.LeftOut != "" {
			note = "doesn't count"
		} else if i.Company != nil {
			note = "your company's date: " + i.Company.Reason
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", plain(i.name()), supportWord(i.State), i.until(), plain(orDash(i.MoveTo)), plain(orDash(note)))
	}
	tw.Flush()
	return 0
}

func endOfLifeList(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("end-of-life list", flag.ContinueOnError)
	entities := fs.Bool("entities", false, "list entities, not software")
	refs := []struct {
		name, kind string
		value      *string
	}{
		{"owner", "group", fs.String("owner", "", "only what this `group` or user owns")},
		{"within", "system", fs.String("within", "", "only what is inside this `system`, domain or other entity")},
		{"environment", "environment", fs.String("environment", "", "only what runs in this `environment`")},
	}
	state := fs.String("state", "", "only this `state`, such as ended")
	name := fs.String("software", "", "only this software, by its short `name` such as php")
	jsonOut := fs.Bool("json", false, "print the rows as JSON")
	server := serverFlag(fs)
	if code, done := parse(fs, args, endOfLifeUsage+"\nflags:\n", stdout, stderr); !done {
		return code
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "error: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	q := url.Values{"show": {"software"}, "limit": {strconv.Itoa(endOfLifePage)}}
	if *entities {
		q.Set("show", "entities")
	}
	for _, r := range refs {
		if *r.value == "" {
			continue
		}
		ref, err := entityref.Parse(*r.value, r.kind)
		if err != nil {
			fmt.Fprintf(stderr, "error: --%s: %v\n", r.name, err)
			return 2
		}
		q.Set(r.name, ref.String())
	}
	if *state != "" {
		if supportWords[*state] == "" {
			fmt.Fprintf(stderr, "error: --state is ended, endingSoon, securityOnly, supported, noEndAnnounced or unknown\n")
			return 2
		}
		q.Set("state", *state)
	}
	if *name != "" {
		q.Set("software", *name)
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	base, token, err := connect(*server, stderr)
	if err != nil {
		return fail(err)
	}
	rows := []json.RawMessage{}
	for page := 1; ; page++ {
		q.Set("page", strconv.Itoa(page))
		var got struct {
			Complete bool `json:"complete"`
			List     struct {
				Items []json.RawMessage `json:"items"`
				Total int               `json:"total"`
			} `json:"list"`
		}
		if err := getJSON(ctx, base+endOfLifeAPI+"/overview?"+q.Encode(), token, &got); err != nil {
			return fail(err)
		}
		if page == 1 && !got.Complete {
			fmt.Fprintln(stderr, "Some of the software is still being looked up, so rows may be missing.")
		}
		rows = append(rows, got.List.Items...)
		if len(got.List.Items) < endOfLifePage || len(rows) >= got.List.Total {
			break
		}
	}
	if *jsonOut {
		return printJSON(stdout, stderr, rows)
	}
	if len(rows) == 0 {
		fmt.Fprintln(stdout, "Nothing found.")
		return 0
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	if *entities {
		fmt.Fprintln(tw, "ENTITY\tOWNER\tSUPPORT\tENDS FIRST\tUNTIL")
		for _, b := range rows {
			var e cliEndOfLife
			if err := json.Unmarshal(b, &e); err != nil {
				return fail(err)
			}
			owner, first, until := "", "", "-"
			if e.Owner != nil {
				owner = e.Owner.Ref
			}
			if len(e.Items) > 0 {
				first, until = e.Items[0].name(), e.Items[0].until()
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", plain(e.Ref), plain(orDash(owner)), supportWord(e.State), plain(orDash(first)), until)
		}
	} else {
		fmt.Fprintln(tw, "SOFTWARE\tSUPPORT\tUNTIL\tENTITIES\tOWNERS")
		for _, b := range rows {
			var i cliSoftware
			if err := json.Unmarshal(b, &i); err != nil {
				return fail(err)
			}
			var owners []string
			for _, o := range i.Owners {
				owners = append(owners, o.Ref)
			}
			if more := i.Teams - len(owners); more > 0 {
				owners = append(owners, fmt.Sprintf("%d more", more))
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n", plain(i.name()), supportWord(i.State), i.until(), i.Entities, plain(orDash(strings.Join(owners, ", "))))
		}
	}
	tw.Flush()
	return 0
}
