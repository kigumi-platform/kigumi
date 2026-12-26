package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

const reloadUsage = `usage: kigumi reload [--server URL] [--json]

Has a running kigumi read its kigumi.yml again and apply what changed: it
starts plugins you added, stops those you removed, and restarts or updates
those you changed. The others keep running. A file with a problem changes
nothing. Settings that need a restart of core are named in the answer.
Needs core.config.reload. It exits 1 when the file was not taken, or when a
plugin that changed cannot run.

Replicas of core that share a database each reload their own kigumi.yml, one
at a time. It then also exits 1 when one of them did not, and names it.

` + connectNote

// reloadTimeout bounds a reload: plugins that leave get time for their open
// requests, and those that start for their first try, on one replica of core
// after the other.
const reloadTimeout = 15 * time.Minute

func reloadCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("reload", flag.ContinueOnError)
	server := serverFlag(fs)
	asJSON := fs.Bool("json", false, "print core's answer as JSON")
	if code, ok := parse(fs, args, reloadUsage+"\nflags:\n", stdout, stderr); !ok {
		return code
	} else if fs.NArg() != 0 {
		fmt.Fprint(stderr, reloadUsage)
		return 2
	}
	base, token, err := connect(*server, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/_kigumi/config/reload", nil)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	r.Header.Set("User-Agent", userAgent())
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: reloadTimeout}).Do(r)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		Error    struct{ Code, Message string }
		Problems []string
		reloadChanges
		everyReplica
	}
	jerr := json.Unmarshal(raw, &out)
	if *asJSON && jerr == nil {
		stdout.Write(append(bytes.TrimSpace(raw), '\n'))
	}
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(stderr, "error:", &apiError{resp.StatusCode, out.Error.Code, out.Error.Message})
		for _, p := range out.Problems {
			fmt.Fprintln(stderr, "  "+p)
		}
		if out.Error.Code == "insufficient_scope" {
			fmt.Fprintf(stderr, "reloading is a write to core: sign in for it with %s --scope core:write\n", signInHint(base))
		}
		return 1
	}
	if jerr != nil {
		fmt.Fprintln(stderr, "error: decode response:", jerr)
		return 1
	}
	if len(out.Replicas) == 0 {
		code := 0
		if !*asJSON {
			out.print("", stdout, stderr)
		}
		if out.cannotRun() || out.printError(stderr) {
			code = 1
		}
		return code
	}
	code := 0
	for _, c := range out.Replicas {
		if c.State == "done" && !*asJSON {
			c.print(c.Name+": ", stdout, stderr)
		}
		if c.State != "done" || c.cannotRun() {
			code = 1
		}
	}
	if out.printError(stderr) {
		code = 1
	}
	return code
}

// reloadChanges is what a reload changed on one replica of core.
type reloadChanges struct {
	Added, Removed, Restarted, Updated, NeedsRestart, Warnings []string
}

func (r reloadChanges) cannotRun() bool {
	return slices.ContainsFunc(r.Warnings, func(w string) bool { return strings.Contains(w, " cannot run: ") })
}

func (r reloadChanges) print(prefix string, stdout, stderr io.Writer) {
	changed := false
	for _, l := range []struct {
		what  string
		names []string
	}{{"added", r.Added}, {"removed", r.Removed}, {"restarted", r.Restarted}, {"updated", r.Updated}, {"needs a restart of core", r.NeedsRestart}} {
		if len(l.names) > 0 {
			changed = true
			fmt.Fprintf(stdout, "%s%s: %s\n", prefix, l.what, strings.Join(l.names, ", "))
		}
	}
	if !changed {
		fmt.Fprintln(stdout, prefix+"reloaded: no plugin changed")
	}
	for _, w := range r.Warnings {
		fmt.Fprintln(stderr, "warning:", prefix+w)
	}
}

// everyReplica is how each replica of core did what one of them was asked, empty
// when there is one without a database.
type everyReplica struct {
	Replicas []struct {
		Name, State, Message string
		Problems             []string
		reloadChanges
	}
	ReplicasError string
}

// printError names the replicas that did not do it, and reports whether there
// are any.
func (e everyReplica) printError(stderr io.Writer) bool {
	bad := false
	for _, c := range e.Replicas {
		if c.State == "done" {
			continue
		}
		bad = true
		fmt.Fprintf(stderr, "error: %s %s: %s\n", c.Name, c.State, c.Message)
		for _, p := range c.Problems {
			fmt.Fprintln(stderr, "  "+p)
		}
	}
	if e.ReplicasError != "" {
		bad = true
		fmt.Fprintln(stderr, "error:", e.ReplicasError)
	}
	return bad
}
