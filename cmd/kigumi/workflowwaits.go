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
	"strings"
	"text/tabwriter"
)

const waitsUsage = `usage: kigumi workflow waiting <namespace>/<name> [--json]
       kigumi workflow run approve <namespace>/<name> <engine>/<run id> [--step STEP] [--input NAME=VALUE]... [--reason TEXT]
       kigumi workflow run reject <namespace>/<name> <engine>/<run id> [--step STEP] [--reason TEXT]

waiting lists the Workflow's runs that wait at a step for approval, as
their engines have them: the run, the step, what it asks and the values
approving needs. "yes" under YOU means you may decide it.

run approve and run reject decide such a step, through the run's engine,
which then goes on or stops. --step is needed only when the run waits at
more than one. It needs workflow.wait.use, checked with the run's context,
so a policy can keep people from approving runs they started. Each
decision is recorded in the audit trail first.

` + connectNote

// runRefRE is a run as engine/id, as kigumi workflow waiting prints it.
var runRefRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}/[^/\s]{1,512}$`)

// cliWait is the part of workflow.v1's Wait the CLI prints and checks.
type cliWait struct {
	Step      string `json:"step"`
	Title     string `json:"title"`
	Prompt    string `json:"prompt"`
	CanDecide bool   `json:"canDecide"`
	Inputs    []struct {
		Name     string `json:"name"`
		Required bool   `json:"required"`
	} `json:"inputs"`
}

type cliRun struct {
	Engine string    `json:"engine"`
	ID     string    `json:"id"`
	Status string    `json:"status"`
	Waits  []cliWait `json:"waits"`
}

// runsAPI is the workflows plugin's runs API.
func runsAPI(base, mount string) string {
	return base + "/api" + strings.TrimRight(mount, "/") + "/runs"
}

func workflowWaiting(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("workflow waiting", flag.ContinueOnError)
	jsonOut := fs.Bool("json", false, "print the waiting runs as JSON")
	server := serverFlag(fs)
	mount := fs.String("mount", "/workflows", "where the workflows plugin is mounted")
	ref, ok := refFirst(&args)
	if code, done := parse(fs, args, waitsUsage+"\nflags:\n", stdout, stderr); !done {
		return code
	}
	if !ok || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "error: give the Workflow as namespace/name")
		return 2
	}
	base, token, err := connect(*server, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	var ans struct {
		Items []cliRun `json:"items"`
	}
	q := url.Values{"entity": {"workflow:" + ref}, "status": {"waiting"}, "limit": {"100"}}
	if err := getJSON(ctx, runsAPI(base, *mount)+"?"+q.Encode(), token, &ans); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if *jsonOut {
		return printJSON(stdout, stderr, ans.Items)
	}
	if len(ans.Items) == 0 {
		fmt.Fprintln(stdout, "No runs are waiting for approval.")
		return 0
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "RUN\tSTEP\tASKS\tINPUTS\tYOU")
	for _, r := range ans.Items {
		for _, w := range r.Waits {
			var in []string
			for _, i := range w.Inputs {
				in = append(in, i.Name+map[bool]string{true: " (required)"}[i.Required])
			}
			fmt.Fprintf(tw, "%s/%s\t%s\t%s\t%s\t%s\n", r.Engine, r.ID, w.Step, orDash(short(w.Prompt, 60)), orDash(strings.Join(in, ", ")),
				map[bool]string{true: "yes", false: "no"}[w.CanDecide])
		}
	}
	tw.Flush()
	return 0
}

// workflowRun runs kigumi workflow run <approve|reject>.
func workflowRun(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "approve" && args[0] != "reject") {
		fmt.Fprint(stderr, waitsUsage)
		return 2
	}
	decision := args[0]
	args = args[1:]
	fs := flag.NewFlagSet("workflow run "+decision, flag.ContinueOnError)
	step := fs.String("step", "", "the waiting step, when the run waits at more than one")
	reason := fs.String("reason", "", "why, kept in the audit trail; at most 500 characters")
	var inputs multiFlag
	if decision == "approve" {
		fs.Var(&inputs, "input", "a `NAME=VALUE` the step asks for, such as ticket=CHG-42; repeatable")
	}
	server := serverFlag(fs)
	mount := fs.String("mount", "/workflows", "where the workflows plugin is mounted")
	ref, ok := refFirst(&args)
	var run string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		run, args = args[0], args[1:]
	}
	if code, done := parse(fs, args, waitsUsage+"\nflags:\n", stdout, stderr); !done {
		return code
	}
	values := map[string]string{}
	for _, kv := range inputs {
		k, v, found := strings.Cut(kv, "=")
		if !found || k == "" {
			fmt.Fprintf(stderr, "error: --input %q is not NAME=VALUE\n", kv)
			return 2
		}
		values[k] = v
	}
	switch {
	case !ok || fs.NArg() > 0:
		fmt.Fprintln(stderr, "error: give the Workflow as namespace/name, then the run as engine/id")
		return 2
	case !runRefRE.MatchString(run):
		fmt.Fprintln(stderr, "error: give the run as engine/id, as kigumi workflow waiting shows it")
		return 2
	case len(*reason) > 500:
		fmt.Fprintln(stderr, "error: --reason is at most 500 characters")
		return 2
	}
	engine, id, _ := strings.Cut(run, "/")
	base, token, err := connect(*server, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	entity := "workflow:" + ref
	runURL := runsAPI(base, *mount) + "/" + url.PathEscape(engine) + "/" + url.PathEscape(id)
	if *step == "" {
		var r cliRun
		if err := getJSON(ctx, runURL+"?"+url.Values{"entity": {entity}}.Encode(), token, &r); err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return 1
		}
		switch len(r.Waits) {
		case 0:
			fmt.Fprintf(stderr, "error: the run isn't waiting for approval (it's %s)\n", orDash(r.Status))
			return 1
		case 1:
			*step = r.Waits[0].Step
		default:
			var steps []string
			for _, w := range r.Waits {
				steps = append(steps, w.Step)
			}
			fmt.Fprintf(stderr, "error: the run waits at %s: give --step\n", strings.Join(steps, ", "))
			return 2
		}
	}
	body := map[string]any{"entity": entity, "decision": decision}
	if len(values) > 0 {
		body["inputs"] = values
	}
	if *reason != "" {
		body["reason"] = *reason
	}
	b, _ := json.Marshal(body)
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, runURL+"/waits/"+url.PathEscape(*step), strings.NewReader(string(b)))
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json")
	var ans struct{ Status string }
	if err := doJSON(r, &ans); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	if decision == "approve" {
		fmt.Fprintf(stdout, "Approved %s: the run goes on in %s.\n", *step, engine)
	} else {
		fmt.Fprintf(stdout, "Rejected %s: the run stops.\n", *step)
	}
	return 0
}

// getJSON GETs u with the token into v.
func getJSON(ctx context.Context, u, token string, v any) error {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Accept", "application/json")
	return doJSON(r, v)
}

// printJSON prints v indented.
func printJSON(stdout, stderr io.Writer, v any) int {
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return 1
	}
	return 0
}
