package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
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

` + connectNote

// reloadTimeout bounds a reload: plugins that leave get time for their open
// requests, and those that start for their first try.
const reloadTimeout = 2 * time.Minute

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
		Error                                                      struct{ Code, Message string }
		Problems                                                   []string
		Added, Removed, Restarted, Updated, NeedsRestart, Warnings []string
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
	code := 0
	for _, w := range out.Warnings {
		if strings.Contains(w, " cannot run: ") {
			code = 1
		}
	}
	if *asJSON {
		return code
	}
	changed := false
	for _, l := range []struct {
		what  string
		names []string
	}{{"added", out.Added}, {"removed", out.Removed}, {"restarted", out.Restarted}, {"updated", out.Updated}, {"needs a restart of core", out.NeedsRestart}} {
		if len(l.names) > 0 {
			changed = true
			fmt.Fprintf(stdout, "%s: %s\n", l.what, strings.Join(l.names, ", "))
		}
	}
	if !changed {
		fmt.Fprintln(stdout, "reloaded: no plugin changed")
	}
	for _, w := range out.Warnings {
		fmt.Fprintln(stderr, "warning:", w)
	}
	return code
}
