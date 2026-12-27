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
	"time"
)

const restartUsage = `usage: kigumi plugins restart [--server URL] [--not-ready] [--wait=false] [--timeout D] PLUGIN

Restarts PLUGIN, a plugin core runs, by its name in kigumi.yml, in a running kigumi: core ends
its process gracefully and starts it again at once from its executable as
it is now, so a plugin just rebuilt runs, then pushes its config again.
Needs core.plugins.restart; waiting for it to be ready again needs
core.status.read too. A plugin core does not run (plugins[].url) is
restarted where it is deployed. It exits 1 when the plugin did not
restart, or was not ready again within --timeout.

Replicas of core that share a database each restart it, one at a time, first
those where it is not ready. --not-ready restarts it on those only. Core
waits until it is ready on one, for up to a minute, before the next, so
--wait and --timeout do not count then. It exits 1 when a replica did not
restart it, and names it.

` + connectNote

// pollEvery is how often restart --wait reads the status.
var pollEvery = 500 * time.Millisecond

func restartCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plugins restart", flag.ContinueOnError)
	server := serverFlag(fs)
	wait := fs.Bool("wait", true, "wait until the plugin is ready again")
	notReady := fs.Bool("not-ready", false, "restart it only on the replicas of core where it is not ready")
	timeout := fs.Duration("timeout", time.Minute, "how long to wait for it")
	if code, ok := parse(fs, args, restartUsage+"\nflags:\n", stdout, stderr); !ok {
		return code
	} else if fs.NArg() != 1 {
		fmt.Fprint(stderr, restartUsage)
		return 2
	}
	name := fs.Arg(0) // a plugin, as kigumi.yml names it
	base, token, err := connect(*server, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	// A restart ends once every replica of core had its turn.
	call := func(method, path string, want int, within time.Duration, out any) error {
		r, err := http.NewRequestWithContext(ctx, method, base+path, nil)
		if err != nil {
			return err
		}
		r.Header.Set("User-Agent", userAgent())
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := (&http.Client{Timeout: within}).Do(r)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode != want {
			var e struct {
				Error struct{ Code, Message string }
			}
			_ = json.Unmarshal(raw, &e)
			return &apiError{resp.StatusCode, e.Error.Code, e.Error.Message}
		}
		return json.Unmarshal(raw, out)
	}
	status := func() (statusItem, bool, error) {
		var out struct{ Items []statusItem }
		if err := call(http.MethodGet, "/_kigumi/status", http.StatusOK, 30*time.Second, &out); err != nil {
			return statusItem{}, false, err
		}
		for _, it := range out.Items {
			if it.Name == name {
				return it, true, nil
			}
		}
		return statusItem{}, false, nil
	}
	// The restarts before, to know the restart happened; without
	// core.status.read there is nothing to wait on.
	before, _, err := status()
	var ae *apiError
	blind := *wait && errors.As(err, &ae) && ae.Status == http.StatusForbidden
	var every everyReplica
	path := "/_kigumi/plugins/" + url.PathEscape(name) + "/restart"
	if *notReady {
		path += "?only=notReady"
	}
	if err := call(http.MethodPost, path, http.StatusAccepted, reloadTimeout, &every); err != nil {
		if errors.As(err, &ae) && ae.Code == "all_ready" {
			fmt.Fprintf(stdout, "%s: ready on every replica, nothing restarted\n", name)
			return 0
		}
		fmt.Fprintln(stderr, "error:", err)
		if errors.As(err, &ae) && ae.Code == "insufficient_scope" {
			// kigumi auth login's token only reads unless asked for more.
			fmt.Fprintf(stderr, "restarting is a write to core: sign in for it with %s --scope core:write\n", signInHint(base))
		}
		return 1
	}
	for _, c := range every.Replicas {
		if c.State == "done" {
			fmt.Fprintf(stdout, "%s: %s: restarted, ready\n", c.Name, name)
		}
	}
	code := 0
	if every.printError(stderr) {
		code = 1
	}
	if len(every.Replicas) > 0 {
		return code
	}
	if blind {
		fmt.Fprintln(stderr, "not waiting: seeing the status needs core.status.read")
		*wait = false
	}
	if !*wait {
		fmt.Fprintf(stdout, "%s: restarting\n", name)
		return code
	}
	deadline := time.Now().Add(*timeout)
	for {
		it, found, err := status()
		if err == nil && found && it.Restarts > before.Restarts && it.Status == "ready" {
			fmt.Fprintf(stdout, "%s: restarted, ready\n", name)
			return code
		}
		if time.Now().After(deadline) {
			fmt.Fprintf(stderr, "error: %s not ready again within %v (status %s)\n", name, *timeout, it.Status)
			return 1
		}
		select {
		case <-ctx.Done():
			return 1
		case <-time.After(pollEvery):
		}
	}
}
