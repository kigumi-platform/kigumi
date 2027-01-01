package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"kigumi.sadman.xyz/kigumi/internal/memlimit"
)

// runFunc runs a command with what follows its name, and answers its exit
// code.
type runFunc = func(args []string, stdout, stderr io.Writer) int

// command is one command of kigumi. Running, help, aliases and completion
// all go by the list of them.
type command struct {
	name string // with those it is under, such as "audit hold create"
	does string // in a few words, for the help and completion
	note string // more for the help, after does
	// more leaves it out of kigumi help, for the help of what it is under.
	more bool
	args []values // what its arguments can be, in order; see rest
	rest bool     // the last of args is for those after it too
	run  runFunc
}

// commands are every command, in the order of the help. It is a function,
// as the commands print the help.
func commands() []command {
	return []command{
		{name: "run", does: "start the core", note: " (-c kigumi.yml, --log-level debug)", run: interruptible(func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
			memlimit.Follow()
			return runCmd(ctx, args, stdout, stderr)
		})},
		{name: "dev", does: "the same while you write plugins: build and restart them on save", note: " (kigumi dev --help)", args: []values{configPlugins}, rest: true, run: interruptible(devCmd)},
		{name: "validate", does: "validate configuration", note: " (--strict: every plugin checked)", run: validate},
		{name: "schema", does: "print the JSON Schema of kigumi.yml, with each plugin's config", run: schema},
		{name: "config show", does: "print the config kigumi runs with: file, KIGUMI__ variables, defaults", run: configShow},
		{name: "catalog validate", does: "check catalog entity files", note: " (kigumi catalog --help)", args: []values{files}, rest: true, run: catalogValidate},
		{name: "catalog schema", does: "print the JSON Schema of catalog entity files", note: " (--kind: one kind's)", run: catalogSchema},
		{name: "catalog affected", does: "list the entities a change to a repository touches", more: true, run: catalogAffected},
		{name: "auth login", does: "sign in to a kigumi for the commands that call it", note: " (kigumi auth --help)", run: interruptible(login)},
		{name: "auth logout", does: "end and forget a login", run: interruptible(logout)},
		{name: "auth status", does: "show a login and whether its token works", run: interruptible(authStatus)},
		{name: "auth exchange", does: "get a service account's token for a CI job, for its platform's token", run: interruptible(exchange)},
		{name: "event watch", does: "stream events from a kigumi's event hub", note: " (kigumi event --help)", run: interruptible(eventsWatch)},
		{name: "event types", does: "list the event types plugins publish", run: interruptible(eventTypes)},
		{name: "audit verify", does: "check an audit log: no event changed, removed or reordered, checkpoints signed", args: []values{files}, rest: true, run: auditVerify},
		{name: "audit query", does: "search the audit trail the audit plugin keeps", note: " (kigumi audit --help)", run: interruptible(auditQuery)},
		{name: "audit tail", does: "follow the audit trail as events are stored", run: interruptible(auditTail)},
		{name: "audit export", does: "export audit events, or a signed bundle for auditors", run: interruptible(auditExport)},
		{name: "audit hold list", does: "list legal holds", more: true, run: with("list", auditHold)},
		{name: "audit hold create", does: "keep events from being deleted", more: true, run: with("create", auditHold)},
		{name: "audit hold release", does: "end a legal hold", more: true, args: []values{free}, run: with("release", auditHold)},
		{name: "audit restriction list", does: "list the people whose events are restricted", more: true, run: with("list", auditRestriction)},
		{name: "audit restriction create", does: "restrict a person's events", more: true, args: []values{refs("user")}, run: with("create", auditRestriction)},
		{name: "audit restriction lift", does: "end a restriction", more: true, args: []values{free}, run: with("lift", auditRestriction)},
		{name: "db status", does: "plugins' records: where they are, their schemas' versions", note: " (kigumi db --help)", args: []values{configPlugins}, rest: true, run: with("status", dbPlugins)},
		{name: "db setup", does: "make each plugin's schema and login in PostgreSQL", args: []values{configPlugins}, rest: true, run: interruptible(dbSetup)},
		{name: "db migrate", does: "bring plugins' schemas up to date", args: []values{configPlugins}, rest: true, run: with("migrate", dbPlugins)},
		{name: "db check", does: "check that plugins' records can be read", args: []values{configPlugins}, rest: true, run: with("check", dbPlugins)},
		{name: "db export", does: "write plugins' records to a file, for a backup or a move", args: []values{configPlugins}, rest: true, run: interruptible(dbExport)},
		{name: "db import", does: "read such a file in", args: []values{files, configPlugins}, rest: true, run: interruptible(dbImport)},
		{name: "db copy", does: "copy plugins' records from SQLite to PostgreSQL, or back", args: []values{configPlugins}, rest: true, run: interruptible(dbCopy)},
		{name: "status", does: "a running kigumi at a glance: healthy, plugins ready, who you are", run: interruptible(overviewCmd)},
		{name: "workflow gate", does: "ask whether a workflow run may go on, from its first step", note: " (kigumi workflow --help)", args: []values{workflowRefs}, run: interruptible(workflowGate)},
		{name: "workflow waiting", does: "list a workflow's runs that wait for approval", more: true, args: []values{workflowRefs}, run: interruptible(workflowWaiting)},
		{name: "workflow run approve", does: "let a run that waits go on", more: true, args: []values{workflowRefs, waitingRuns}, run: with("approve", workflowRun)},
		{name: "workflow run reject", does: "stop a run that waits", more: true, args: []values{workflowRefs, waitingRuns}, run: with("reject", workflowRun)},
		{name: "workflow triggers", does: "show what a workflow's triggers did", more: true, args: []values{workflowRefs}, run: interruptible(workflowTriggers)},
		{name: "workflow approve", does: "start the runs of a pull request from a fork", more: true, args: []values{workflowRefs, waitingPullRequests}, run: with("approve", workflowDecide)},
		{name: "workflow refuse", does: "refuse a pull request from a fork", more: true, args: []values{workflowRefs, waitingPullRequests}, run: with("refuse", workflowDecide)},
		{name: "scorecard show", does: "how an entity does on its scorecards", note: "; explain says why (kigumi scorecard --help)", args: []values{entities("component")}, run: with("show", scorecardOf)},
		{name: "scorecard explain", does: "why an entity's checks fail", more: true, args: []values{entities("component")}, run: with("explain", scorecardOf)},
		{name: "end-of-life show", does: "how long an entity's software is supported", note: "; list has all of it (kigumi end-of-life --help)", args: []values{entities("component")}, run: interruptible(endOfLifeShow)},
		{name: "end-of-life list", does: "list software, or entities, by how long they are supported", more: true, run: interruptible(endOfLifeList)},
		{name: "security show", does: "an entity's security problems, what to fix first", note: "; list and problem have all of them (kigumi security --help)", args: []values{entities("component")}, run: interruptible(securityShow)},
		{name: "security list", does: "list entities, or problems, the most urgent first", more: true, run: interruptible(securityList)},
		{name: "security problem", does: "who has a problem, such as a CVE", more: true, args: []values{free}, run: interruptible(securityProblem)},
		{name: "reload", does: "apply a changed kigumi.yml to a running kigumi", run: interruptible(reloadCmd)},
		{name: "plugin list", does: "list plugins", run: with("list", plugins)},
		{name: "plugin health", does: "each plugin's status, with no sign-in, for probes", note: " (exit 1 when core can't take traffic)", run: with("health", plugins)},
		{name: "plugin status", does: "every plugin's status in detail, or one's in full", note: " (kigumi plugin status --help)", args: []values{runningPlugins}, run: interruptible(statusCmd)},
		{name: "plugin restart", does: "restart a plugin core runs, as after rebuilding it", args: []values{runningPlugins}, run: interruptible(restartCmd)},
		{name: "plugin new", does: "write a new plugin to start from, in Go", args: []values{free}, run: interruptible(newPluginCmd)},
		{name: "plugin exec", does: "run a command of a plugin's program, such as adding a user", args: []values{configPlugins, files}, rest: true, run: func(args []string, stdout, stderr io.Writer) int {
			// Ctrl-C reaches the program too, which ends as it likes.
			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
			defer stop()
			signal.Ignore(os.Interrupt)
			defer signal.Reset(os.Interrupt)
			return execCmd(ctx, args, os.Stdin, stdout, stderr)
		}},
		{name: "completion", does: "print the script that completes commands with Tab, for your shell", args: []values{shellNames}, run: completionCmd},
		{name: "version", does: "print version", run: versionCmd},
	}
}

// groups are the helps of the commands that only have others under them.
func groups() map[string]string {
	return map[string]string{
		"config":            configShowUsage,
		"catalog":           catalogUsage,
		"auth":              authUsage,
		"event":             eventsUsage,
		"audit":             auditVerifyUsage + "\n" + auditQueryUsage + "\n" + auditHoldUsage + "\n" + auditRestrictionUsage,
		"audit hold":        auditHoldUsage,
		"audit restriction": auditRestrictionUsage,
		"db":                dbUsage,
		"workflow":          workflowUsage,
		"workflow run":      waitsUsage,
		"scorecard":         scorecardUsage,
		"end-of-life":       endOfLifeUsage,
		"security":          securityUsage,
		"plugin":            pluginUsage(),
	}
}

// interruptible is a command that Ctrl-C ends through its context, so it
// leaves nothing half done.
func interruptible(f func(ctx context.Context, args []string, stdout, stderr io.Writer) int) runFunc {
	return func(args []string, stdout, stderr io.Writer) int {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return f(ctx, args, stdout, stderr)
	}
}

// with is interruptible for a function several commands share, which it
// tells the one asked for.
func with(which string, f func(ctx context.Context, which string, args []string, stdout, stderr io.Writer) int) runFunc {
	return interruptible(func(ctx context.Context, args []string, stdout, stderr io.Writer) int {
		return f(ctx, which, args, stdout, stderr)
	})
}

// findCommand is the command args name, and what follows its name; nil when
// they name none.
func findCommand(args []string) (*command, []string) {
	for _, c := range commands() {
		words := strings.Fields(c.name)
		if len(args) >= len(words) && slices.Equal(args[:len(words)], words) {
			return &c, args[len(words):]
		}
	}
	return nil, args
}

// groupUsage is the help of the longest name in groups args begin with, else
// the whole help, and what follows that name.
func groupUsage(args []string) (string, []string) {
	all := groups()
	for n := len(args); n > 0; n-- {
		if u, ok := all[strings.Join(args[:n], " ")]; ok {
			return u, args[n:]
		}
	}
	return usage(), args
}

// usage is kigumi's help.
func usage() string {
	var b strings.Builder
	b.WriteString("usage: kigumi <command>\n\ncommands:\n")
	for _, c := range commands() {
		if !c.more {
			fmt.Fprintf(&b, "  %-17s %s%s\n", c.name, c.does, c.note)
		}
	}
	b.WriteString(`
short forms: eol (end-of-life), ev (event), pl (plugin), sc (scorecard), sec (security), wf (workflow)

kigumi help <command>, or kigumi <command> --help, shows a command's flags.
`)
	return b.String()
}

// pluginUsage is the help of kigumi plugin: its lines of the whole help.
func pluginUsage() string {
	var b strings.Builder
	b.WriteString("usage: kigumi plugin <subcommand>\n\nsubcommands:\n")
	for line := range strings.Lines(usage()) {
		if rest, ok := strings.CutPrefix(line, "  plugin "); ok {
			b.WriteString("  " + rest)
		}
	}
	b.WriteString("\nkigumi plugin <subcommand> --help shows its flags.\n")
	return b.String()
}
