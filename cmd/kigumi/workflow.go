package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

const workflowUsage = `usage: kigumi workflow gate <namespace>/<name> --on-error allow|deny [flags]
       kigumi workflow triggers <namespace>/<name> [flags]
       kigumi workflow approve|refuse <namespace>/<name> <id> [--reason TEXT]
       kigumi workflow waiting <namespace>/<name> [--json]
       kigumi workflow run approve|reject <namespace>/<name> <engine>/<run id> [flags]

triggers, approve and refuse: see kigumi workflow triggers -h.
waiting and run: see kigumi workflow waiting -h.

Asks the workflows plugin's run gate whether a run of the Workflow may go
on, from the run's first step, such as a Dagu DAG's precondition:

  preconditions:
    - condition: kigumi workflow gate default/receipts-backup --run "$DAG_NAME~$DAG_RUN_ID" --on-error deny

It exits 0 when the run may go on, 3 when it should be skipped, as while
the Workflow's spec.suspend holds or a change freeze denies
workflow.run.start, and 1 when kigumi cannot answer and --on-error is deny.
--on-error has no default: say whether a run goes on (allow) or not (deny)
while kigumi is down. Why is printed either way, for the run's log.

With --secrets-file, it writes where the Workflow's secrets (spec.secrets)
are kept to that file, as one JSON object by name, for the run's steps to
read them with their own access. The file never holds a value. A run that
can't be told doesn't go on, whatever --on-error says: it exits 1.

The token is usually a service account's, which needs workflows.gate.use
on the Workflow and, with --run, workflow.run.read.

` + connectNote

const (
	gateAttempts = 3
	gateSkipped  = 3 // the exit code of a run to skip
)

// gateBackoff is the wait before the second try, doubled before the third.
var gateBackoff = time.Second

// workflowRefRE is a Workflow as namespace/name.
var workflowRefRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}/[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// workflowCmd runs kigumi workflow <subcommand>.
func workflowCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "gate":
			return workflowGate(ctx, args[1:], stdout, stderr)
		case "triggers":
			return workflowTriggers(ctx, args[1:], stdout, stderr)
		case "approve", "refuse":
			return workflowDecide(ctx, args[0] == "approve", args[1:], stdout, stderr)
		case "waiting":
			return workflowWaiting(ctx, args[1:], stdout, stderr)
		case "run":
			return workflowRun(ctx, args[1:], stdout, stderr)
		case "-h", "-help", "--help", "help":
			fmt.Fprint(stdout, workflowUsage)
			return 0
		}
	}
	fmt.Fprint(stderr, workflowUsage)
	return 2
}

// gateAnswer is the gate's answer, as much of it as is printed.
type gateAnswer struct {
	Allowed *bool  `json:"allowed"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
	// Secrets is where the Workflow's secrets are, for --secrets-file.
	Secrets json.RawMessage `json:"secrets"`
}

func workflowGate(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("workflow gate", flag.ContinueOnError)
	onError := fs.String("on-error", "", "what a run does when kigumi cannot answer: `allow` (go on) or deny (exit 1); required")
	run := fs.String("run", "", "the run's `id` in its engine, as workflow.v1 has it, so its trigger and labels are read from there")
	trigger := fs.String("trigger", "", "what started the run, for an engine that cannot tell of it: schedule, api, manual, retry, rerun or other")
	secretsFile := fs.String("secrets-file", "", "write where the Workflow's secrets are kept, never their values, to this `file`")
	var entities, labels multiFlag
	fs.Var(&entities, "entity", "an entity the run touches, as kind:namespace/name, for the policy; repeatable")
	fs.Var(&labels, "label", "a `key=value` label of the run, for the policy, with --trigger; repeatable")
	server := serverFlag(fs)
	mount := fs.String("mount", "/workflows", "where the workflows plugin is mounted")
	timeout := fs.Duration("timeout", 5*time.Second, "how long each of the 3 tries may take")
	// Flags may come after the Workflow, as in the usage.
	var ref string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		ref, args = args[0], args[1:]
	}
	if code, ok := parse(fs, args, workflowUsage+"\nflags:\n", stdout, stderr); !ok {
		return code
	}
	if ref == "" && fs.NArg() == 1 {
		ref = fs.Arg(0)
	} else if fs.NArg() > 0 {
		fmt.Fprint(stderr, workflowUsage)
		return 2
	}
	switch {
	case !workflowRefRE.MatchString(ref):
		fmt.Fprintln(stderr, "error: give the Workflow as namespace/name")
		return 2
	case *onError != "allow" && *onError != "deny":
		fmt.Fprintln(stderr, "error: --on-error allow or deny is required: say whether a run goes on while kigumi cannot answer")
		return 2
	case (*run == "") == (*trigger == ""):
		fmt.Fprintln(stderr, "error: give --run or --trigger")
		return 2
	case !strings.HasPrefix(*mount, "/"):
		fmt.Fprintln(stderr, "error: --mount is a path, such as /workflows")
		return 2
	}
	// cannot is kigumi not answering: --on-error decides.
	cannot := func(err error) int {
		if *secretsFile != "" {
			fmt.Fprintf(stderr, "kigumi gate: kigumi cannot answer, and the run needs its secrets: %v\n", err)
			return 1
		}
		if *onError == "allow" {
			fmt.Fprintf(stderr, "kigumi gate: run: kigumi cannot answer, and --on-error is allow: %v\n", err)
			return 0
		}
		fmt.Fprintf(stderr, "kigumi gate: kigumi cannot answer, and --on-error is deny: %v\n", err)
		return 1
	}
	base, token, err := connect(*server, stderr)
	if err != nil {
		return cannot(err)
	}
	ns, name, _ := strings.Cut(ref, "/")
	q := url.Values{}
	for k, v := range map[string]string{"run": *run, "trigger": *trigger} {
		if v != "" {
			q.Set(k, v)
		}
	}
	q["entity"], q["label"] = []string(entities), []string(labels)
	if *secretsFile != "" {
		q.Set("secrets", "true")
	}
	u := base + "/api" + strings.TrimRight(*mount, "/") + "/workflows/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/gate?" + q.Encode()
	var ans gateAnswer
	for try := 1; ; try++ {
		ans, err = askGate(ctx, u, token, *timeout)
		var api *apiError
		retry := err != nil && (!errors.As(err, &api) || api.Status == http.StatusTooManyRequests || api.Status >= 500)
		if !retry || try == gateAttempts || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Duration(try) * gateBackoff):
		}
	}
	if err != nil {
		return cannot(err)
	}
	if *ans.Allowed {
		if *secretsFile != "" {
			if len(ans.Secrets) == 0 {
				return cannot(errors.New("the gate answered without where the secrets are: the workflows plugin is older than this command"))
			}
			if err := os.WriteFile(*secretsFile, append(ans.Secrets, '\n'), 0o600); err != nil {
				return cannot(err)
			}
		}
		fmt.Fprintf(stdout, "kigumi gate: run: %s\n", ans.Message)
		return 0
	}
	fmt.Fprintf(stdout, "kigumi gate: skip (%s): %s\n", ans.Reason, ans.Message)
	return gateSkipped
}

// askGate asks the gate at u once.
func askGate(ctx context.Context, u, token string, timeout time.Duration) (gateAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return gateAnswer{}, err
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("Accept", "application/json")
	var ans gateAnswer
	if err := doJSON(r, &ans); err != nil {
		return gateAnswer{}, err
	}
	if ans.Allowed == nil {
		return gateAnswer{}, errors.New("the gate answered without saying whether the run may go on")
	}
	return ans, nil
}
