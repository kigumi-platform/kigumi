package main

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
)

const scorecardUsage = `usage: kigumi scorecard show <entity> [--scorecard NAME] [--json]
       kigumi scorecard explain <entity> [--scorecard NAME] [--check ID] [--all] [--json]

show lists how an entity does on each scorecard that is for it: its level,
its score, how many checks pass, and what to fix for the next level.

explain tells why: each check that doesn't pass, what to do about it, and
the facts behind it. --all lists the checks that pass too.

  kigumi scorecard show component:checkout
  kigumi scorecard explain checkout --scorecard production-ready

The entity is a ref such as component:default/checkout. Without a kind it
is a component, and without a namespace in default. --scorecard takes a
name, namespace/name or a full ref. You see the scorecards and entities you
can read in the catalog.

` + connectNote

// scorecardAPI is scorecard.v1, as people call it.
const scorecardAPI = "/api/_cap/scorecard.v1"

// cliScorecard, cliResult and cliCheckResult are the parts of scorecard.v1
// the CLI prints.
type cliScorecard struct {
	Ref     string `json:"ref"`
	Title   string `json:"title"`
	Unrated string `json:"unrated"`
	Method  string `json:"method"`
	Levels  []struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"levels"`
	Checks []struct {
		ID       string `json:"id"`
		Title    string `json:"title"`
		Level    string `json:"level"`
		Message  string `json:"message"`
		URL      string `json:"url"`
		StartsOn string `json:"startsOn"`
	} `json:"checks"`
}

type cliResult struct {
	Scorecard string `json:"scorecard"`
	State     string `json:"state"`
	Level     string `json:"level"`
	Score     *int   `json:"score"`
	Next      *struct {
		Level  string   `json:"level"`
		Score  *int     `json:"score"`
		Checks []string `json:"checks"`
	} `json:"next"`
	Checks []cliCheckResult `json:"checks"`
}

type cliCheckResult struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Reason string `json:"reason"`
	Facts  []struct {
		Name       string          `json:"name"`
		Value      json.RawMessage `json:"value"`
		Sensitive  bool            `json:"sensitive"`
		ObservedAt time.Time       `json:"observedAt"`
		URL        string          `json:"url"`
	} `json:"facts"`
}

// checkWords are a check's statuses as people read them, those to act on
// first.
var checkWords = []struct{ status, word string }{
	{"fail", "FAILS"}, {"unknown", "UNKNOWN"}, {"upcoming", "UPCOMING"}, {"exempt", "EXEMPT"}, {"pass", "PASSES"}, {"notApplicable", "NOT FOR IT"},
}

// scorecardCmd runs kigumi scorecard <show|explain>.
func scorecardCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "show", "explain":
			return scorecardOf(ctx, args[0], args[1:], stdout, stderr)
		case "help", "-h", "-help", "--help":
			fmt.Fprint(stdout, scorecardUsage)
			return 0
		}
	}
	fmt.Fprint(stderr, scorecardUsage)
	return 2
}

func scorecardOf(ctx context.Context, command string, args []string, stdout, stderr io.Writer) int {
	explain := command == "explain"
	fs := flag.NewFlagSet("scorecard "+command, flag.ContinueOnError)
	name := fs.String("scorecard", "", "only this `scorecard`, such as production-ready")
	jsonOut := fs.Bool("json", false, "print the results as JSON")
	var check string
	var all bool
	if explain {
		fs.StringVar(&check, "check", "", "only the check with this `id`")
		fs.BoolVar(&all, "all", false, "the checks that pass too")
	}
	server := serverFlag(fs)
	var entity string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		entity, args = args[0], args[1:]
	}
	if code, done := parse(fs, args, scorecardUsage+"\nflags:\n", stdout, stderr); !done {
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
	var got struct {
		Items    []json.RawMessage `json:"items"`
		Complete bool              `json:"complete"`
	}
	if err := getJSON(ctx, base+scorecardAPI+"/entities/"+url.PathEscape(ref.Kind)+"/"+url.PathEscape(ref.Namespace)+"/"+url.PathEscape(ref.Name)+"/results", token, &got); err != nil {
		return fail(err)
	}
	if !got.Complete {
		fmt.Fprintln(stderr, "Some scorecards are still being worked out, so results may be missing.")
	}
	var raw []json.RawMessage // the results as they came, for --json
	var results []cliResult
	for _, b := range got.Items {
		var r cliResult
		if err := json.Unmarshal(b, &r); err != nil {
			return fail(err)
		}
		if namesScorecard(*name, r.Scorecard) {
			raw, results = append(raw, b), append(results, r)
		}
	}
	if len(results) == 0 && *name != "" {
		return fail(fmt.Errorf("no result on scorecard %s for %s", *name, ref))
	}
	if check != "" && !slices.ContainsFunc(results, func(r cliResult) bool {
		return slices.ContainsFunc(r.Checks, func(k cliCheckResult) bool { return k.ID == check })
	}) {
		return fail(fmt.Errorf("no check %s for %s", check, ref))
	}
	if *jsonOut {
		return printJSON(stdout, stderr, append([]json.RawMessage{}, raw...))
	}
	if len(results) == 0 {
		fmt.Fprintf(stdout, "No scorecard is for %s.\n", ref)
		return 0
	}
	var list struct {
		Items []cliScorecard `json:"items"`
	}
	if err := getJSON(ctx, base+scorecardAPI+"/scorecards", token, &list); err != nil {
		return fail(err)
	}
	cards := map[string]*cliScorecard{}
	for i := range list.Items {
		cards[list.Items[i].Ref] = &list.Items[i]
	}
	if explain {
		for i, r := range results {
			if i > 0 {
				fmt.Fprintln(stdout)
			}
			explainResult(stdout, cards[r.Scorecard], r, check, all)
		}
		return 0
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SCORECARD\tLEVEL\tSCORE\tCHECKS\tTO FIX")
	for _, r := range results {
		c := cards[r.Scorecard]
		score, passing, counted := "-", 0, 0
		if r.Score != nil {
			score = fmt.Sprint(*r.Score)
		}
		for _, k := range r.Checks {
			switch k.Status {
			case "pass", "exempt":
				passing++
				counted++
			case "fail", "unknown":
				counted++
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d of %d\t%s\n", plain(c.title(r.Scorecard)), plain(c.standing(r)), score, passing, counted, plain(orDash(c.toFix(r))))
	}
	tw.Flush()
	return 0
}

// namesScorecard reports whether name, as --scorecard has it, is ref: "" is
// any.
func namesScorecard(name, ref string) bool {
	name = strings.ToLower(name)
	_, rest, _ := strings.Cut(ref, ":")
	_, last, _ := strings.Cut(rest, "/")
	return name == "" || name == ref || name == rest || name == last
}

// The methods of a scorecard work without one: it can be gone since the
// results were read.

func (c *cliScorecard) title(ref string) string {
	if c == nil {
		return ref
	}
	return c.Title
}

func (c *cliScorecard) level(id string) string {
	if c != nil {
		for _, l := range c.Levels {
			if l.ID == id {
				return l.Title
			}
		}
	}
	return id
}

// standing is where r is, in words.
func (c *cliScorecard) standing(r cliResult) string {
	switch {
	case r.State == "notEnoughData":
		return "Not enough data"
	case r.State == "notApplicable":
		return "Not for it"
	case r.Level != "":
		return c.level(r.Level)
	case c != nil:
		return c.Unrated
	}
	return "-"
}

func (c *cliScorecard) check(id string) (title, level, message, link, startsOn string) {
	if c != nil {
		for _, k := range c.Checks {
			if k.ID == id {
				return k.Title, k.Level, k.Message, k.URL, k.StartsOn
			}
		}
	}
	return id, "", "", "", ""
}

// toFix is what the next level takes, as "Gold: Has docs, Has an owner".
func (c *cliScorecard) toFix(r cliResult) string {
	if r.Next == nil {
		return ""
	}
	var out []string
	for _, id := range r.Next.Checks {
		title, _, _, _, _ := c.check(id)
		out = append(out, title)
	}
	to := c.level(r.Next.Level)
	if r.Next.Score != nil {
		to += fmt.Sprintf(" (score %d)", *r.Next.Score)
	}
	return to + ": " + strings.Join(out, ", ")
}

// explainResult prints r's checks, those to act on first.
func explainResult(w io.Writer, c *cliScorecard, r cliResult, only string, all bool) {
	head := c.title(r.Scorecard) + ": " + c.standing(r)
	if r.Score != nil {
		head += fmt.Sprintf(", score %d", *r.Score)
	}
	fmt.Fprintln(w, plain(head))
	if fix := c.toFix(r); fix != "" {
		fmt.Fprintln(w, plain("To reach "+fix))
	}
	shown := 0
	for _, s := range checkWords {
		for _, k := range r.Checks {
			if k.Status != s.status || only != "" && k.ID != only {
				continue
			}
			if only == "" && !all && (s.status == "pass" || s.status == "notApplicable") {
				continue
			}
			shown++
			title, level, message, link, startsOn := c.check(k.ID)
			about := k.ID
			if level != "" {
				about += ", for " + c.level(level)
			}
			fmt.Fprintf(w, "\n  %-10s  %s\n", s.word, plain(title+" ("+about+")"))
			line := func(format string, a ...any) { fmt.Fprintf(w, "              %s\n", plain(fmt.Sprintf(format, a...))) }
			if startsOn != "" {
				line("Counts from %s", startsOn)
			}
			if k.Reason != "" {
				line("%s", k.Reason)
			}
			if s.status != "pass" && s.status != "notApplicable" && message != "" {
				line("%s", message)
			}
			if link != "" && s.status != "pass" {
				line("Read more: %s", link)
			}
			for _, f := range k.Facts {
				value := cmp.Or(string(f.Value), "null")
				if f.Sensitive {
					value = "hidden"
				}
				at := ""
				if !f.ObservedAt.IsZero() {
					at = ", as of " + f.ObservedAt.Local().Format("2006-01-02 15:04 MST")
				}
				line("%s = %s%s  %s", f.Name, value, at, f.URL)
			}
		}
	}
	if shown == 0 {
		fmt.Fprintln(w, "Every check passes.")
	}
}

// plain is s without what could move a terminal's cursor or color it: the
// text comes from catalog files and other tools.
func plain(s string) string {
	return strings.TrimRight(strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return ' '
		}
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s), " ")
}
