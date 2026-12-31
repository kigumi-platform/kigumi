package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const overviewUsage = `usage: kigumi status [--server URL] [--json]

Prints this CLI's version and a running kigumi at a glance: whether it is healthy, how many of
its plugins are ready and which are not, who you are signed in as, and
its version when it tells you: to signed-in users who are not guests, and
with server.hideVersion only to admins with core.status.read. Admins with
core.status.read also see core's own problems, such as an audit sink
behind, and its replicas when it has several.
It reads what core answers anyone (GET /_kigumi/health and
/_kigumi/plugins), and /_kigumi/me and /_kigumi/status with your token;
kigumi plugin status [PLUGIN] shows the plugins in detail. With no kigumi
to call, it prints the version and how to name one. It exits 1 when there
is no kigumi to look at, it is not healthy or does not answer, or core
reports a problem.

` + connectNote

// overview is kigumi status's answer.
type overview struct {
	CLI    string `json:"cli"`    // this CLI's version
	Server string `json:"server"` // "" when there is none to look at
	// Version is the kigumi's, when it tells the signed-in user: see
	// server.hideVersion.
	Version  string           `json:"version,omitempty"`
	Healthy  bool             `json:"healthy"`
	User     string           `json:"user,omitempty"` // the signed-in user's ref, "" when none
	Plugins  int              `json:"plugins"`
	Ready    int              `json:"ready"`
	NotReady []overviewPlugin `json:"notReady"`
	// CoreProblems are core's own conditions that are problems, such as
	// its audit log's, for those who may read the status.
	CoreProblems []statusCondition `json:"coreProblems,omitempty"`
	// Replicas are core's, for the same people, when it has several.
	Replicas []statusReplica `json:"replicas,omitempty"`
}

type overviewPlugin struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

func (o *overview) count(ps []overviewPlugin) {
	o.Plugins, o.Ready, o.NotReady = len(ps), 0, []overviewPlugin{}
	for _, p := range ps {
		if p.Status == "ready" {
			o.Ready++
		} else {
			o.NotReady = append(o.NotReady, p)
		}
	}
}

func overviewCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	server := serverFlag(fs)
	asJSON := fs.Bool("json", false, "print the overview as JSON")
	if code, ok := parse(fs, args, overviewUsage+"\nflags:\n", stdout, stderr); !ok {
		return code
	} else if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "kigumi status takes no arguments; a plugin's status in full is kigumi plugin status PLUGIN")
		return 2
	}
	if _, err := targetServer(*server); errors.Is(err, errNoServer) {
		if *asJSON {
			b, _ := json.Marshal(overview{CLI: version, NotReady: []overviewPlugin{}})
			stdout.Write(append(b, '\n'))
		} else {
			fmt.Fprintf(stdout, "cli:      kigumi %s\n", version)
			fmt.Fprintln(stdout, "kigumi:   none: sign in to one with kigumi auth login --server <url>, or name it with --server URL or "+serverEnv)
		}
		return 1
	}
	base, token, err := connect(*server, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	get := func(path string, auth bool) (*http.Response, error) {
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		if err != nil {
			return nil, err
		}
		r.Header.Set("User-Agent", userAgent())
		if auth && token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		return (&http.Client{Timeout: 10 * time.Second}).Do(r)
	}
	o := overview{CLI: version, Server: base, NotReady: []overviewPlugin{}}
	resp, err := get("/_kigumi/health", false)
	if err != nil {
		fmt.Fprintln(stderr, "error: kigumi does not answer:", err)
		return 1
	}
	resp.Body.Close()
	o.Healthy = resp.StatusCode == http.StatusOK
	if resp, err = get("/_kigumi/plugins", false); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	var ps []overviewPlugin
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ps)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "error: cannot read the plugins: %d %v\n", resp.StatusCode, err)
		return 1
	}
	o.count(ps)
	if token != "" {
		if resp, err = get("/_kigumi/me", true); err == nil {
			var me struct {
				User    *struct{ Sub string } `json:"user"`
				Version string                `json:"version"`
			}
			if resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&me) == nil && me.User != nil {
				o.User, o.Version = me.User.Sub, me.Version
			}
			resp.Body.Close()
		}
		// With server.hideVersion /me leaves it out; an admin still sees
		// it in the status, as on the Status page, and core's own
		// conditions. Anyone else gets 403.
		if o.User != "" {
			if resp, err = get("/_kigumi/status", true); err == nil {
				var st struct {
					Version string `json:"version"`
					Items   []overviewPlugin
					Core    statusCoreAnswer
				}
				if resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&st) == nil {
					o.Version = cmp.Or(o.Version, st.Version)
					if len(st.Core.Replicas) > 1 {
						// The status is over all of them.
						o.Replicas = st.Core.Replicas
						o.count(st.Items)
					}
					for _, c := range st.Core.Conditions {
						if c.problem() {
							o.CoreProblems = append(o.CoreProblems, c)
						}
					}
				}
				resp.Body.Close()
			}
		}
	}
	// Core's own answer is whether it can take traffic, plugins down or not.
	o.Healthy = o.Healthy && len(o.NotReady) == 0
	code := 0
	if !o.Healthy || len(o.CoreProblems) > 0 {
		code = 1
	}
	if *asJSON {
		b, _ := json.Marshal(o)
		stdout.Write(append(b, '\n'))
		return code
	}
	health := stateText(stdout, "healthy")
	if !o.Healthy {
		health = stateText(stdout, "degraded")
	}
	fmt.Fprintf(stdout, "cli:      kigumi %s\n", o.CLI)
	if o.Version != "" {
		fmt.Fprintf(stdout, "kigumi:   %s %s, %s\n", o.Server, o.Version, health)
	} else {
		fmt.Fprintf(stdout, "kigumi:   %s, %s\n", o.Server, health)
	}
	if len(o.Replicas) > 0 {
		ready, not := 0, []string{}
		for _, r := range o.Replicas {
			if r.State == "ready" {
				ready++
			} else {
				not = append(not, r.Name+" ("+stateText(stdout, r.stateWords())+")")
			}
		}
		fmt.Fprintf(stdout, "replicas: %d of %d ready", ready, len(o.Replicas))
		if len(not) > 0 {
			fmt.Fprintf(stdout, ", not %s", strings.Join(not, ", "))
		}
		fmt.Fprintln(stdout)
	}
	fmt.Fprintf(stdout, "plugins:  %d of %d ready\n", o.Ready, o.Plugins)
	if len(o.NotReady) > 0 {
		var names []string
		for _, p := range o.NotReady {
			names = append(names, p.Name+" ("+stateText(stdout, p.Status)+")")
		}
		fmt.Fprintf(stdout, "not ready: %s\n", strings.Join(names, ", "))
		fmt.Fprintln(stdout, "          kigumi plugin status PLUGIN says why")
	}
	if len(o.CoreProblems) > 0 {
		var cs []string
		for _, c := range o.CoreProblems {
			cs = append(cs, paint(stdout, c.tone(), c.Type)+" ("+c.Reason+")")
		}
		fmt.Fprintf(stdout, "core:     %s\n", strings.Join(cs, ", "))
		fmt.Fprintln(stdout, "          kigumi plugin status core says why")
	}
	fmt.Fprintf(stdout, "you:      %s\n", or(o.User, "not signed in"))
	return code
}
