package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
)

const securityUsage = `usage: kigumi security show <entity> [--all] [--json]
       kigumi security list [--problems] [--owner REF] [--within REF] [--environment REF]
                            [--state STATE] [--level LEVEL] [--late] [--json]
       kigumi security problem <id> [--among AMONG] [--owner REF] [--within REF]
                            [--environment REF] [--json]

show lists the security problems of an entity, what to fix first at the top.
Those that can wait are only counted, unless you give --all.

list has how each entity stands, or with --problems each problem and how many
entities have it.

problem shows who has a problem, such as a CVE or a tool's rule. --among lists
others: accepted, where somebody decided that it needs no fix, free, or
notScanned, which can have it.

  kigumi security show checkout
  kigumi security list --owner group:default/shop --state fixNow
  kigumi security problem CVE-2021-44228

An entity is a ref such as component:default/checkout. Without a kind it is
a component (for --owner a group, for --environment an environment), and
without a namespace in default. LEVEL is fixNow, fixSoon, plan or later. STATE
is one of them, notScanned or clean.

` + connectNote

// securityAPI is the security plugin's own API, at its usual mount.
const securityAPI = "/api/security"

// securityPage is how many rows are asked for at a time.
const securityPage = 200

// urgencyWords are the states as the plugin's page has them. The levels are
// those a problem can have too.
var urgencyWords = map[string]string{
	"fixNow": "Fix now", "fixSoon": "Fix soon", "plan": "Plan", "later": "Later",
	"notScanned": "Not scanned", "clean": "No problems",
}

var urgencyLevels = []string{"fixNow", "fixSoon", "plan", "later"}

func urgencyWord(state string) string { return cmpOr(urgencyWords[state], state) }

// The parts of the plugin's answers the CLI prints.
type cliSecurity struct {
	Ref   string `json:"ref"`
	Owner *struct {
		Ref string `json:"ref"`
	} `json:"owner"`
	State  string `json:"state"`
	Counts struct {
		FixNow  int `json:"fixNow"`
		FixSoon int `json:"fixSoon"`
		Plan    int `json:"plan"`
		Later   int `json:"later"`
		Late    int `json:"late"`
	} `json:"counts"`
	NextDue string       `json:"nextDue"`
	Scanned bool         `json:"scanned"`
	Message string       `json:"message"`
	CanSee  bool         `json:"canSeeProblems"`
	Items   []cliProblem `json:"items"` // of a problem's row
}

type cliProblem struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Severity string `json:"severity"`
	Level    string `json:"level"`
	Due      string `json:"due"`
	Days     *int   `json:"daysLeft"`
	Package  *struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Fix     string `json:"fix"`
	} `json:"package"`
	Path string `json:"path"`
	Line int    `json:"line"`

	Entities int  `json:"entities"` // of a row by problem
	Teams    int  `json:"teams"`
	Fixable  bool `json:"fixable"`
}

// due is the day with the days left, "-" without one.
func (p *cliProblem) due() string {
	switch {
	case p.Due == "":
		return "-"
	case p.Days == nil:
		return p.Due
	case *p.Days < 0:
		return fmt.Sprintf("%s (%s late)", p.Due, dayCount(-*p.Days))
	case *p.Days == 0:
		return p.Due + " (today)"
	}
	return fmt.Sprintf("%s (in %s)", p.Due, dayCount(*p.Days))
}

// in is where the problem is: a package or a place in the code.
func (p *cliProblem) in() string {
	switch {
	case p.Package != nil:
		return strings.TrimSpace(p.Package.Name + " " + p.Package.Version)
	case p.Path != "" && p.Line > 0:
		return p.Path + ":" + strconv.Itoa(p.Line)
	}
	return orDash(p.Path)
}

// fix is the version to go to when that is known, else whether there is a
// fix: what isn't in a package, such as a secret, is in the team's hands.
func (p *cliProblem) fix() string {
	switch {
	case p.Package == nil, p.Package.Fix == "available":
		return "yes"
	case p.Package.Fix == "":
		return "no"
	}
	return p.Package.Fix
}

// placeFlags are those that say which entities are meant.
type placeFlags []struct {
	name, kind string
	value      *string
}

func addPlaceFlags(fs *flag.FlagSet) placeFlags {
	return placeFlags{
		{"owner", "group", fs.String("owner", "", "only what this `group` or user owns")},
		{"within", "system", fs.String("within", "", "only what is inside this `system`, domain or other entity")},
		{"environment", "environment", fs.String("environment", "", "only what runs in this `environment`")},
	}
}

func (f placeFlags) set(q url.Values) error {
	for _, r := range f {
		if *r.value == "" {
			continue
		}
		ref, err := entityref.Parse(*r.value, r.kind)
		if err != nil {
			return fmt.Errorf("--%s: %w", r.name, err)
		}
		q.Set(r.name, ref.String())
	}
	return nil
}

// nameAndFlags parses args with one name first.
func nameAndFlags(fs *flag.FlagSet, args []string, stdout, stderr io.Writer) (name string, code int, done bool) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	}
	code, done = parse(fs, args, securityUsage+"\nflags:\n", stdout, stderr)
	return name, code, done
}

// securityRows asks for all pages of a list. each is given every answer, and
// says what it has and how many rows there are in all.
func securityRows(ctx context.Context, url string, q url.Values, token string, each func(raw json.RawMessage) (rows []json.RawMessage, total int, err error)) ([]json.RawMessage, error) {
	all := []json.RawMessage{}
	q.Set("limit", strconv.Itoa(securityPage))
	for page := 1; ; page++ {
		q.Set("page", strconv.Itoa(page))
		var raw json.RawMessage
		if err := getJSON(ctx, url+"?"+q.Encode(), token, &raw); err != nil {
			return nil, err
		}
		rows, total, err := each(raw)
		if err != nil {
			return nil, err
		}
		if all = append(all, rows...); len(rows) < securityPage || len(all) >= total {
			return all, nil
		}
	}
}

func securityShow(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("security show", flag.ContinueOnError)
	every := fs.Bool("all", false, "list the problems that can wait too")
	jsonOut := fs.Bool("json", false, "print the answer as JSON, with all problems")
	server := serverFlag(fs)
	entity, code, done := nameAndFlags(fs, args, stdout, stderr)
	if !done {
		return code
	}
	if entity == "" || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "error: give one entity, such as kigumi security show checkout")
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
	var answer map[string]json.RawMessage
	if err := getJSON(ctx, base+securityAPI+"/entity?"+url.Values{"ref": {ref.String()}}.Encode(), token, &answer); err != nil {
		return fail(err)
	}
	var e cliSecurity
	if err := json.Unmarshal(answer["entity"], &e); err != nil {
		return fail(err)
	}
	rows := []json.RawMessage{}
	if e.CanSee {
		rows, err = securityRows(ctx, base+securityAPI+"/entity/problems", url.Values{"ref": {ref.String()}}, token, func(raw json.RawMessage) ([]json.RawMessage, int, error) {
			var got struct {
				Items []json.RawMessage `json:"items"`
				Total int               `json:"total"`
			}
			err := json.Unmarshal(raw, &got)
			return got.Items, got.Total, err
		})
		if err != nil {
			return fail(err)
		}
	}
	if *jsonOut {
		answer["problems"], _ = json.Marshal(rows)
		return printJSON(stdout, stderr, answer)
	}
	fmt.Fprintf(stdout, "%s: %s\n", ref, stateText(stdout, urgencyWord(e.State)))
	if !e.Scanned && e.Message != "" {
		fmt.Fprintln(stdout, plain(e.Message))
	}
	c := e.Counts
	if c.FixNow+c.FixSoon+c.Plan+c.Later > 0 {
		fmt.Fprintf(stdout, "%d to fix now, %d to fix soon, %d to plan, %d for later. %d late.\n", c.FixNow, c.FixSoon, c.Plan, c.Later, c.Late)
	}
	if !e.CanSee {
		fmt.Fprintln(stdout, "You don't have permission to see which problems these are.")
		return 0
	}
	tw, listed, waiting := newTable(stdout), 0, 0
	tw.head("LEVEL\tPROBLEM\tSEVERITY\tIN\tFIX\tDUE")
	for _, b := range rows {
		var p cliProblem
		if err := json.Unmarshal(b, &p); err != nil {
			return fail(err)
		}
		if p.Level == "later" && !*every {
			waiting++
			continue
		}
		listed++
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", stateText(stdout, urgencyWord(p.Level)), plain(p.ID), plain(p.Severity), plain(p.in()), plain(p.fix()), p.due())
	}
	if listed > 0 {
		fmt.Fprintln(stdout)
		tw.Flush()
	}
	if waiting > 0 {
		fmt.Fprintf(stdout, "\n%d for later: list them with --all.\n", waiting)
	}
	return 0
}

func securityList(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("security list", flag.ContinueOnError)
	problems := fs.Bool("problems", false, "list problems, not entities")
	places := addPlaceFlags(fs)
	state := fs.String("state", "", "only entities in this `state`, such as fixNow")
	level := fs.String("level", "", "with --problems: only those at this `level`, such as fixSoon")
	late := fs.Bool("late", false, "only what is past its due date")
	jsonOut := fs.Bool("json", false, "print the rows as JSON")
	server := serverFlag(fs)
	if code, done := parse(fs, args, securityUsage+"\nflags:\n", stdout, stderr); !done {
		return code
	}
	wrong := func(format string, args ...any) int {
		fmt.Fprintf(stderr, "error: "+format+"\n", args...)
		return 2
	}
	q := url.Values{"show": {"services"}}
	switch {
	case fs.NArg() > 0:
		return wrong("unexpected argument %q", fs.Arg(0))
	case *state != "" && urgencyWords[*state] == "":
		return wrong("--state is fixNow, fixSoon, plan, later, notScanned or clean")
	case *level != "" && !slices.Contains(urgencyLevels, *level):
		return wrong("--level is fixNow, fixSoon, plan or later")
	case *level != "" && !*problems:
		return wrong("--level is for --problems; entities have a --state")
	case *state != "" && *problems:
		return wrong("--state is for entities; problems have a --level")
	}
	if *problems {
		q.Set("show", "problems")
	}
	if err := places.set(q); err != nil {
		return wrong("%v", err)
	}
	if *state != "" {
		q.Set("state", *state)
	}
	if *level != "" {
		q.Set("level", *level)
	}
	if *late {
		q.Set("late", "true")
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	base, token, err := connect(*server, stderr)
	if err != nil {
		return fail(err)
	}
	complete := true
	rows, err := securityRows(ctx, base+securityAPI+"/overview", q, token, func(raw json.RawMessage) ([]json.RawMessage, int, error) {
		var got struct {
			Complete bool `json:"complete"`
			List     struct {
				Items []json.RawMessage `json:"items"`
				Total int               `json:"total"`
			} `json:"list"`
		}
		err := json.Unmarshal(raw, &got)
		complete = complete && got.Complete
		return got.List.Items, got.List.Total, err
	})
	if err != nil {
		return fail(err)
	}
	if !complete {
		fmt.Fprintln(stderr, securityPartly)
	}
	if *jsonOut {
		return printJSON(stdout, stderr, rows)
	}
	if len(rows) == 0 {
		fmt.Fprintln(stdout, "Nothing found.")
		return 0
	}
	tw := newTable(stdout)
	if *problems {
		tw.head("PROBLEM\tLEVEL\tSEVERITY\tFIRST DUE\tENTITIES\tTEAMS\tFIX\tTITLE")
		for _, b := range rows {
			var p cliProblem
			if err := json.Unmarshal(b, &p); err != nil {
				return fail(err)
			}
			fix := "no"
			if p.Fixable {
				fix = "yes"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%d\t%s\t%s\n", plain(p.ID), stateText(stdout, urgencyWord(p.Level)), plain(p.Severity), p.due(), p.Entities, p.Teams, fix, plain(orDash(p.Title)))
		}
	} else {
		tw.head("ENTITY\tOWNER\tSTATE\tFIX NOW\tFIX SOON\tPLAN\tLATE\tNEXT DUE")
		for _, b := range rows {
			var e cliSecurity
			if err := json.Unmarshal(b, &e); err != nil {
				return fail(err)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%d\t%d\t%d\t%s\n", plain(e.Ref), plain(e.owner()), stateText(stdout, urgencyWord(e.State)), e.Counts.FixNow, e.Counts.FixSoon, e.Counts.Plan, e.Counts.Late, orDash(e.NextDue))
		}
	}
	tw.Flush()
	return 0
}

const securityPartly = "Some results are still being worked out, so rows may be missing."

func (e *cliSecurity) owner() string {
	if e.Owner == nil {
		return "-"
	}
	return orDash(e.Owner.Ref)
}

// amongWords are who a problem's page can list, and what it says of them.
var amongWords = map[string]string{
	"affected": "have it", "accepted": "need no fix, as somebody decided", "free": "are free of it", "notScanned": "aren't fully scanned and can have it",
}

var amongOne = map[string]string{
	"affected": "has it", "accepted": "needs no fix, as somebody decided", "free": "is free of it", "notScanned": "isn't fully scanned and can have it",
}

func securityProblem(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("security problem", flag.ContinueOnError)
	among := fs.String("among", "affected", "which entities to list: affected, accepted, free or notScanned")
	places := addPlaceFlags(fs)
	jsonOut := fs.Bool("json", false, "print the answer as JSON")
	server := serverFlag(fs)
	id, code, done := nameAndFlags(fs, args, stdout, stderr)
	if !done {
		return code
	}
	wrong := func(format string, args ...any) int {
		fmt.Fprintf(stderr, "error: "+format+"\n", args...)
		return 2
	}
	if id == "" || fs.NArg() > 0 {
		return wrong("give one problem, such as kigumi security problem CVE-2021-44228")
	}
	if amongWords[*among] == "" {
		return wrong("--among is affected, accepted, free or notScanned")
	}
	q := url.Values{"id": {id}, "among": {*among}}
	if err := places.set(q); err != nil {
		return wrong("%v", err)
	}
	fail := func(err error) int {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	base, token, err := connect(*server, stderr)
	if err != nil {
		return fail(err)
	}
	var first map[string]json.RawMessage
	rows, err := securityRows(ctx, base+securityAPI+"/problem", q, token, func(raw json.RawMessage) ([]json.RawMessage, int, error) {
		var got struct {
			List struct {
				Items []json.RawMessage `json:"items"`
				Total int               `json:"total"`
			} `json:"list"`
		}
		err := json.Unmarshal(raw, &got)
		if err == nil && first == nil {
			err = json.Unmarshal(raw, &first)
		}
		return got.List.Items, got.List.Total, err
	})
	if err != nil {
		return fail(err)
	}
	if *jsonOut {
		first["list"], _ = json.Marshal(map[string]any{"among": *among, "items": rows, "total": len(rows)})
		return printJSON(stdout, stderr, first)
	}
	b, _ := json.Marshal(first)
	var got struct {
		ID       string         `json:"id"`
		Complete bool           `json:"complete"`
		Problem  *cliProblem    `json:"problem"`
		Counts   map[string]int `json:"counts"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		return fail(err)
	}
	if !got.Complete {
		fmt.Fprintln(stderr, securityPartly)
	}
	fmt.Fprint(stdout, plain(got.ID))
	if p := got.Problem; p != nil {
		fmt.Fprintf(stdout, ": %s, severity %s", stateText(stdout, urgencyWord(p.Level)), plain(p.Severity))
		if p.Title != "" && p.Title != p.ID {
			fmt.Fprintf(stdout, "\n%s", plain(p.Title))
		}
	}
	fmt.Fprintln(stdout)
	for _, k := range []string{"affected", "accepted", "free", "notScanned"} {
		words := amongWords[k]
		if got.Counts[k] == 1 {
			words = amongOne[k]
		}
		fmt.Fprintf(stdout, "%d %s\n", got.Counts[k], words)
	}
	if len(rows) == 0 {
		return 0
	}
	fmt.Fprintln(stdout)
	tw := newTable(stdout)
	tw.head("ENTITY\tOWNER\tLEVEL\tIN\tFIX\tDUE")
	for _, b := range rows {
		var e cliSecurity
		if err := json.Unmarshal(b, &e); err != nil {
			return fail(err)
		}
		level, in, fix, due := "-", "-", "-", "-"
		if len(e.Items) > 0 {
			p := &e.Items[0]
			level, in, fix, due = stateText(stdout, urgencyWord(p.Level)), p.in(), p.fix(), p.due()
			if more := len(e.Items) - 1; more > 0 {
				in += fmt.Sprintf(" and %d more", more)
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", plain(e.Ref), plain(e.owner()), level, plain(in), plain(fix), due)
	}
	tw.Flush()
	return 0
}
