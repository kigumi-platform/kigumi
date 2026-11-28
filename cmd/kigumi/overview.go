package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const overviewUsage = `usage: kigumi status [--server URL] [--json]

Prints a running kigumi at a glance: whether it is healthy, how many of
its plugins are ready and which are not, and who you are signed in as.
It reads only what core answers anyone (GET /_kigumi/health and
/_kigumi/plugins), and /_kigumi/me with your token; kigumi plugins status
[PLUGIN] shows the plugins in detail. It calls the kigumi at --server,
else the one kigumi login signed in to last, with the API token in
KIGUMI_API_TOKEN, else in the file KIGUMI_API_TOKEN_FILE names, else the
one kigumi login stored for it. It exits 1 when kigumi is not healthy or
does not answer.
`

// overview is kigumi status's answer.
type overview struct {
	Server   string           `json:"server"`
	Healthy  bool             `json:"healthy"`
	User     string           `json:"user,omitempty"` // the signed-in user's ref, "" when none
	Plugins  int              `json:"plugins"`
	Ready    int              `json:"ready"`
	NotReady []overviewPlugin `json:"notReady"`
}

type overviewPlugin struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

func overviewCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	server := fs.String("server", "", "the kigumi at `URL` (default the one kigumi login signed in to last)")
	asJSON := fs.Bool("json", false, "print the overview as JSON")
	if code, ok := parse(fs, args, overviewUsage+"\nflags:\n", stdout, stderr); !ok {
		return code
	} else if fs.NArg() > 0 {
		fmt.Fprintln(stderr, "kigumi status takes no arguments; a plugin's status in full is kigumi plugins status PLUGIN")
		return 2
	}
	base, token, err := eventsServer(*server, stderr)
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
	o := overview{Server: base, NotReady: []overviewPlugin{}}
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
	o.Plugins = len(ps)
	for _, p := range ps {
		if p.Status == "ready" {
			o.Ready++
		} else {
			o.NotReady = append(o.NotReady, p)
		}
	}
	if token != "" {
		if resp, err = get("/_kigumi/me", true); err == nil {
			var me struct {
				User *struct{ Sub string } `json:"user"`
			}
			if resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&me) == nil && me.User != nil {
				o.User = me.User.Sub
			}
			resp.Body.Close()
		}
	}
	code := 0
	if !o.Healthy {
		code = 1
	}
	if *asJSON {
		b, _ := json.Marshal(o)
		stdout.Write(append(b, '\n'))
		return code
	}
	health := "healthy"
	if !o.Healthy {
		health = "degraded"
	}
	fmt.Fprintf(stdout, "kigumi:   %s, %s\n", o.Server, health)
	fmt.Fprintf(stdout, "plugins:  %d of %d ready\n", o.Ready, o.Plugins)
	if len(o.NotReady) > 0 {
		var names []string
		for _, p := range o.NotReady {
			names = append(names, p.Name+" ("+p.Status+")")
		}
		fmt.Fprintf(stdout, "not ready: %s\n", strings.Join(names, ", "))
		fmt.Fprintln(stdout, "          kigumi plugins status PLUGIN says why")
	}
	fmt.Fprintf(stdout, "you:      %s\n", or(o.User, "not signed in"))
	return code
}
