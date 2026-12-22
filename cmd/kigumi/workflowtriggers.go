package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

const triggersUsage = `usage: kigumi workflow triggers <namespace>/<name> [--limit N] [--json]
       kigumi workflow approve <namespace>/<name> <id> [--reason TEXT]
       kigumi workflow refuse <namespace>/<name> <id> [--reason TEXT]

triggers shows what the Workflow's repository triggers (spec.triggers)
decided about the changes the scm plugin heard of and the runs they
follow, newest first: a run started, or why not. Changes waiting for
approval come first, each with its id: pull requests from forks, and
changes of triggers with approval: required.

approve and refuse decide on such a change: approved, its runs start as
the trigger's service account. A pull request from a fork needs
workflows.fork-pull-request.start on the Workflow, read its change on the
git host first; approval: required needs workflows.approval.use. Each
decision is recorded in the audit trail.

` + connectNote

// approvalIDRE is a waiting approval's id, as the workflows plugin makes it.
var approvalIDRE = regexp.MustCompile(`^[0-9a-f]{16}$`)

// workflowAPI is the workflows plugin's API path for the Workflow ref.
func workflowAPI(base, mount, ref string) string {
	ns, name, _ := strings.Cut(ref, "/")
	return base + "/api" + strings.TrimRight(mount, "/") + "/workflows/" + url.PathEscape(ns) + "/" + url.PathEscape(name)
}

func workflowTriggers(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("workflow triggers", flag.ContinueOnError)
	limit := fs.Int("limit", 20, "how many decisions to show, 1 to 200")
	jsonOut := fs.Bool("json", false, "print the approvals and decisions as JSON")
	server := serverFlag(fs)
	mount := fs.String("mount", "/workflows", "where the workflows plugin is mounted")
	ref, ok := refFirst(&args)
	if code, done := parse(fs, args, triggersUsage+"\nflags:\n", stdout, stderr); !done {
		return code
	}
	switch {
	case !ok || fs.NArg() > 0:
		fmt.Fprintln(stderr, "error: give the Workflow as namespace/name")
		return 2
	case *limit < 1 || *limit > 200:
		fmt.Fprintln(stderr, "error: --limit is 1 to 200")
		return 2
	}
	base, token, err := connect(*server, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	api := workflowAPI(base, *mount, ref)
	var approvals struct {
		Items []struct {
			ID, Kind, Type, Trigger, Title, Href, Actor, Ref, SHA, Expires string
			PullRequest                                                    int
			Entities                                                       []string
			CanApprove                                                     bool
			Run                                                            *struct{ Workflow, ID, Status string }
		} `json:"items"`
		CanApprove bool `json:"canApprove"`
	}
	var activity struct {
		Items []struct {
			Time, Trigger, Type, Event, Ref, SHA, Actor, Entity, Result, Reason, Message, Run string
			PullRequest                                                                       int
		} `json:"items"`
	}
	get := func(u string, out any) error {
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Accept", "application/json")
		return doJSON(r, out)
	}
	if err := get(api+"/triggers/approvals", &approvals); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if err := get(api+"/triggers/activity?limit="+strconv.Itoa(*limit), &activity); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		enc.Encode(map[string]any{"approvals": approvals.Items, "activity": activity.Items})
		return 0
	}
	may := false
	for _, a := range approvals.Items {
		var what string
		switch {
		case a.Kind == "fork":
			what = fmt.Sprintf("pull request #%d from a fork, commit %s, pushed by %s", a.PullRequest, short(a.SHA, 12), orDash(a.Actor))
		case a.Type == "pullRequest":
			what = fmt.Sprintf("pull request #%d into %s, commit %s", a.PullRequest, a.Ref, short(a.SHA, 12))
		case a.Type == "workflowRun" && a.Run != nil:
			what = fmt.Sprintf("run %s of %s, which %s", a.Run.ID, a.Run.Workflow, a.Run.Status)
		case a.Type == "tag":
			what = fmt.Sprintf("tag %s, commit %s", a.Ref, short(a.SHA, 12))
		default:
			what = fmt.Sprintf("push to %s, commit %s, by %s", a.Ref, short(a.SHA, 12), orDash(a.Actor))
		}
		if len(a.Entities) > 0 {
			what += " for " + strings.Join(a.Entities, ", ")
		}
		fmt.Fprintf(stdout, "WAITING  %s  %s (trigger %s), expires %s\n", a.ID, what, a.Trigger, a.Expires)
		may = may || a.CanApprove
	}
	if len(approvals.Items) > 0 {
		if may {
			fmt.Fprintf(stdout, "To approve one: kigumi workflow approve %s <id>; read a pull request from a fork on the git host first.\n\n", ref)
		} else {
			fmt.Fprintf(stdout, "You don't have permission to approve these: it needs workflows.approval.use, or workflows.fork-pull-request.start for forks.\n\n")
		}
	}
	if len(activity.Items) == 0 {
		fmt.Fprintln(stdout, "No trigger activity in the last week.")
		return 0
	}
	for _, d := range activity.Items {
		what := "push to " + d.Ref
		switch d.Type {
		case "pullRequest":
			what = fmt.Sprintf("pull request #%d into %s", d.PullRequest, d.Ref)
		case "tag":
			what = "tag " + d.Ref
		case "workflowRun":
			what = "run " + d.Event + " ended"
		}
		line := fmt.Sprintf("%s  %-8s %s: %s %s", d.Time, strings.ToUpper(d.Result), d.Trigger, what, short(d.SHA, 7))
		if d.Entity != "" {
			line += " for " + d.Entity
		}
		line += " — " + cmpOr(d.Message, d.Reason)
		if d.Run != "" {
			line += " (run " + d.Run + ")"
		}
		fmt.Fprintln(stdout, line)
	}
	return 0
}

func workflowDecide(ctx context.Context, approve bool, args []string, stdout, stderr io.Writer) int {
	verb := map[bool]string{true: "approve", false: "refuse"}[approve]
	fs := flag.NewFlagSet("workflow "+verb, flag.ContinueOnError)
	reason := fs.String("reason", "", "why, kept in the decision log and the audit trail; at most 500 characters")
	server := serverFlag(fs)
	mount := fs.String("mount", "/workflows", "where the workflows plugin is mounted")
	ref, ok := refFirst(&args)
	var id string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id, args = args[0], args[1:]
	}
	if code, done := parse(fs, args, triggersUsage+"\nflags:\n", stdout, stderr); !done {
		return code
	}
	switch {
	case !ok || fs.NArg() > 0:
		fmt.Fprintln(stderr, "error: give the Workflow as namespace/name, then the approval's id")
		return 2
	case !approvalIDRE.MatchString(id):
		fmt.Fprintln(stderr, "error: give the approval's id, as kigumi workflow triggers shows it")
		return 2
	case len(*reason) > 500:
		fmt.Fprintln(stderr, "error: --reason is at most 500 characters")
		return 2
	}
	base, token, err := connect(*server, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	body := map[string]any{"approve": approve}
	if *reason != "" {
		body["reason"] = *reason
	}
	b, _ := json.Marshal(body)
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, workflowAPI(base, *mount, ref)+"/triggers/approvals/"+id, strings.NewReader(string(b)))
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json")
	var ans struct{ Decision string }
	if err := doJSON(r, &ans); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if approve {
		fmt.Fprintln(stdout, "Approved: the trigger's runs start. kigumi workflow triggers "+ref+" shows them.")
	} else {
		fmt.Fprintln(stdout, "Refused: nothing starts for this pull request.")
	}
	return 0
}

// refFirst takes the Workflow from the front of args, where the usage puts it.
func refFirst(args *[]string) (string, bool) {
	if len(*args) == 0 || strings.HasPrefix((*args)[0], "-") {
		return "", false
	}
	ref := (*args)[0]
	*args = (*args)[1:]
	return ref, workflowRefRE.MatchString(ref)
}

func short(s string, n int) string { return s[:min(len(s), n)] }

func orDash(s string) string { return cmpOr(s, "-") }

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
