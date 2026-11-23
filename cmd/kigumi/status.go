package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"text/tabwriter"
	"time"
)

const statusUsage = `usage: kigumi status [--server URL] [--json]

Prints every plugin's status in a running kigumi, as core's health monitor
sees it: since when, the conditions it reports, its restarts and its
circuit breaker. Needs core.status.read. It calls the kigumi at --server,
else the one kigumi login signed in to last, with the API token in
KIGUMI_API_TOKEN, else in the file KIGUMI_API_TOKEN_FILE names, else the
one kigumi login stored for it. It exits 1
when a plugin is not ready.
`

type statusItem struct {
	Name, Status, Message string
	Since                 time.Time
	Conditions            []struct{ Type, Status, Reason, Message string }
	Restarts              int
	LivenessRestarts      int
	LastRestartReason     string
	Breaker               struct {
		State              string
		Failures, InFlight int
		Streams, Trips     int
	}
}

func statusCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	server := fs.String("server", "", "the kigumi at `URL` (default the one kigumi login signed in to last)")
	asJSON := fs.Bool("json", false, "print core's answer as JSON")
	if code, ok := parse(fs, args, statusUsage+"\nflags:\n", stdout, stderr); !ok {
		return code
	} else if fs.NArg() > 0 {
		fmt.Fprint(stderr, statusUsage)
		return 2
	}
	base, token, err := eventsServer(*server, stderr)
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
	var out struct{ Items []statusItem }
	var raw json.RawMessage
	if err := doJSON(r, &raw); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	code := 0
	for _, it := range out.Items {
		if it.Status != "ready" {
			code = 1
		}
	}
	if *asJSON {
		stdout.Write(append(raw, '\n'))
		return code
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PLUGIN\tSTATUS\tSINCE\tRESTARTS\tBREAKER\tCONDITIONS")
	for _, it := range out.Items {
		since := "-"
		if !it.Since.IsZero() {
			since = ago(time.Since(it.Since))
		}
		restarts := fmt.Sprint(it.Restarts)
		if it.LivenessRestarts > 0 {
			restarts += fmt.Sprintf(" (%d unresponsive)", it.LivenessRestarts)
		}
		br := it.Breaker.State
		if it.Breaker.Failures > 0 {
			br += fmt.Sprintf(" (%d failing)", it.Breaker.Failures)
		}
		var conds []string
		for _, c := range it.Conditions {
			s := c.Type + "=" + c.Status
			if c.Reason != "" {
				s += "/" + c.Reason
			}
			conds = append(conds, s)
		}
		if it.Message != "" && it.Status != "ready" {
			conds = append(conds, fmt.Sprintf("%q", it.Message))
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", it.Name, it.Status, since, restarts, br, or(strings.Join(conds, " "), "-"))
	}
	tw.Flush()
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
