package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi/internal/audit"
	"kigumi.sadman.xyz/kigumi/internal/config"
)

const auditVerifyUsage = `usage: kigumi audit verify [-c kigumi.yml] [--key FILE]... [--whole] [--json] [PATH...]

Checks an audit log: that every event is one, that none was changed,
removed or put out of order, and that its checkpoints are signed by a key
you trust. PATH is a log file, an instance's directory or an audit
directory of them; without one, the audit.dir of the config file. A file
of OCSF events, from an export or a sink with schema ocsf, is checked from
the event each holds whole (unmapped.kigumi).

The public keys are those the audit directory keeps under keys/, and each
--key given. Keep your own copy of the public key, away from the log, and
give it with --key: a key read from the same disk as the log vouches for
nothing an intruder could not have written too.

Events after the last checkpoint are not signed yet; it says how many.
A log whose oldest files audit.retentionDays deleted starts after a gap,
which the core.audit.prune event core wrote says it made. With --whole, and
always for the config file's log, a gap no such event explains is a
problem: events were removed from the start. Without it, files that start
late are taken as given, such as an export of a time span.
It exits 1 when anything is wrong.
`

// keyFiles is a flag that may be given more than once.
type keyFiles []string

func (k *keyFiles) String() string     { return strings.Join(*k, ",") }
func (k *keyFiles) Set(v string) error { *k = append(*k, v); return nil }

// auditCmd runs kigumi audit <subcommand>.
func auditCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "verify":
			return auditVerify(args, stdout, stderr)
		case "query":
			return auditQuery(ctx, args[1:], stdout, stderr)
		case "tail":
			return auditTail(ctx, args[1:], stdout, stderr)
		case "export":
			return auditExport(ctx, args[1:], stdout, stderr)
		case "hold":
			return auditHold(ctx, args[1:], stdout, stderr)
		case "restriction":
			return auditRestriction(ctx, args[1:], stdout, stderr)
		case "-h", "-help", "--help", "help":
			fmt.Fprint(stdout, auditVerifyUsage+"\n"+auditQueryUsage+"\n"+auditHoldUsage+"\n"+auditRestrictionUsage)
			return 0
		}
	}
	fmt.Fprint(stderr, auditVerifyUsage+"\n"+auditQueryUsage+"\n"+auditHoldUsage+"\n"+auditRestrictionUsage)
	return 2
}

func auditVerify(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("audit verify", flag.ContinueOnError)
	path := configFlag(fs, defaultConfig, "config file, for audit.dir when no PATH is given")
	var keys keyFiles
	fs.Var(&keys, "key", "a public key (PEM) checkpoints may be signed with; more than once for more")
	jsonOut := fs.Bool("json", false, "print the report as JSON")
	whole := fs.Bool("whole", false, "PATH is a whole log: events missing at its start must be ones retention deleted")
	if code, ok := parse(fs, args[1:], auditVerifyUsage+"\nflags:\n", stdout, stderr); !ok {
		return code
	}
	paths := fs.Args()
	if len(paths) == 0 {
		cfg, err := config.Load(*path)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		paths = []string{cfg.Audit.Dir}
		*whole = true
	}
	trusted := map[string]ed25519.PublicKey{}
	var files []string
	for _, p := range paths {
		f, err := audit.Files(p)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		files = append(files, f...)
		// An audit directory's own keys; a file or an instance's directory
		// has none.
		kept, err := audit.PublicKeys(p)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		maps.Copy(trusted, kept)
	}
	for _, k := range keys {
		pub, err := audit.ReadPublicKey(k)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		trusted[audit.KeyID(pub)] = pub
	}
	if len(files) == 0 {
		fmt.Fprintf(stderr, "error: no audit log in %s\n", strings.Join(paths, ", "))
		return 1
	}
	r, err := audit.Verify(files, trusted)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if *whole {
		r.RequireWhole()
	}
	if *jsonOut {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		enc.Encode(struct {
			OK       bool                          `json:"ok"`
			Chains   map[string]*audit.ChainReport `json:"chains"`
			Problems []string                      `json:"problems"`
		}{r.OK(), r.Chains, cmpSlice(r.Problems)})
	} else {
		for _, name := range slices.Sorted(maps.Keys(r.Chains)) {
			c := r.Chains[name]
			fmt.Fprintf(stdout, "%s: %d events, seq %d to %d, %d checkpoints signed", name, c.Events, c.First, c.Last, c.Checkpoints)
			if c.Unsigned > 0 {
				fmt.Fprintf(stdout, ", %d events after the last one not signed yet", c.Unsigned)
			}
			switch {
			case c.PrunedTo > 0:
				fmt.Fprintf(stdout, " (the events before seq %d were deleted after their retention, as the log records)", c.First)
			case c.First > 1:
				fmt.Fprintf(stdout, " (the events before seq %d were not given)", c.First)
			}
			fmt.Fprintln(stdout)
		}
		for _, p := range r.Problems {
			fmt.Fprintln(stdout, "problem:", p)
		}
		if r.OK() {
			fmt.Fprintln(stdout, "ok")
		}
	}
	if !r.OK() {
		return 1
	}
	return 0
}

func cmpSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
