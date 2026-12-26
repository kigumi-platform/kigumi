package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/database"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/naming"
)

const dbUsage = `usage: kigumi db <command> [-c kigumi.yml] [flags] [plugin...]

The records of plugins: a SQLite file each, or the PostgreSQL database of
the database setting. And those of core, named kigumi: who signed in, and
the time zone and theme they chose. Each command takes all of them, or
those named.

  status    where each plugin's records are, and its schema's version
  setup     make each schema and login in PostgreSQL. Not needed
            when database.adminUrlFile is set: core then does it
  migrate   bring schemas up to date, for database.migrate: manual
  check     check that records can be read and schemas are as expected
  export    write records to one file (-o FILE), while kigumi runs or not
  import    kigumi db import FILE [plugin...] reads such a file in, with
            kigumi stopped; from SQLite or PostgreSQL, to either
  copy      copy the SQLite files to the PostgreSQL database of kigumi.yml,
            with kigumi stopped; --to sqlite copies back

setup signs in as a user with CREATEROLE, and CREATE on the database, from
--admin-url-file, KIGUMI_DATABASE_ADMIN_URL or database.adminUrlFile. It
makes only what is missing, so it is safe to run again.

export takes each plugin's records as they are at one moment, and
the file has password hashes and keys: keep it as a secret. import and copy
take a plugin's records whole or not at all, and only where there are none;
--replace deletes those first. They leave the source as it is.

The commands read kigumi.yml and run on core's machine, as its user. For a plugin that
runs elsewhere, run the same there: <plugin> db status.
`

// dbCmd runs kigumi db.
func dbCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "setup":
			return dbSetup(ctx, args[1:], stdout, stderr)
		case "status", "migrate", "check":
			return dbPlugins(ctx, args[0], args[1:], stdout, stderr)
		case "export":
			return dbExport(ctx, args[1:], stdout, stderr)
		case "import":
			return dbImport(ctx, args[1:], stdout, stderr)
		case "copy":
			return dbCopy(ctx, args[1:], stdout, stderr)
		case "-h", "-help", "--help", "help":
			fmt.Fprint(stdout, dbUsage)
			return 0
		}
	}
	fmt.Fprint(stderr, dbUsage)
	return 2
}

// dbPlugin is a plugin that keeps records.
type dbPlugin struct {
	ref     config.PluginRef
	unknown bool // it has no manifest file to tell by
	core    bool // it is core itself
}

// dbTargets are the plugins that keep records, or those of names.
func dbTargets(cfg *config.Config, names []string) ([]dbPlugin, error) {
	var out []dbPlugin
	if len(names) == 0 || slices.Contains(names, naming.ReservedPluginName) {
		out = append(out, dbPlugin{ref: config.PluginRef{Name: naming.ReservedPluginName}, core: true})
	}
	for _, ref := range cfg.Plugins {
		named := slices.Contains(names, ref.Name)
		if len(names) > 0 && !named {
			continue
		}
		var m *manifest.Manifest
		if f := ref.ManifestFile(); f != "" {
			m, _ = manifest.LoadFile(f)
		}
		switch {
		case m == nil:
			out = append(out, dbPlugin{ref: ref, unknown: true})
		case m.Database:
			out = append(out, dbPlugin{ref: ref})
		case named:
			return nil, fmt.Errorf("plugin %s keeps no records in a database", ref.Name)
		}
	}
	for _, n := range names {
		if n != naming.ReservedPluginName && !slices.ContainsFunc(cfg.Plugins, func(p config.PluginRef) bool { return p.Name == n }) {
			return nil, fmt.Errorf("kigumi.yml has no plugin %s", n)
		}
	}
	return out, nil
}

func dbSetup(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("db setup", flag.ContinueOnError)
	path := configFlag(flags, defaultConfig, "config file")
	adminFile := flags.String("admin-url-file", "", "a file with the URL of the database user that makes schemas and logins")
	old := flags.Bool("remove-old-logins", false, "also remove the logins of keys used before, once every plugin restarted with the new one")
	dry := flags.Bool("dry-run", false, "say what would be made, and make nothing")
	asJSON := flags.Bool("json", false, "print JSON")
	if code, ok := parse(flags, args, dbUsage+"\nflags:\n", stdout, stderr); !ok {
		return code
	}
	fail := func(err error) int { fmt.Fprintln(stderr, "error:", err); return 1 }
	cfg, err := loadConfig(*path)
	if err != nil {
		return fail(err)
	}
	d := cfg.Database
	if d == nil {
		return fail(errors.New("kigumi.yml has no database setting: each plugin keeps a SQLite file, which needs no setup"))
	}
	admin := os.Getenv("KIGUMI_DATABASE_ADMIN_URL")
	file := *adminFile
	if file == "" && admin == "" {
		file = d.AdminURLFile
	}
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return fail(err)
		}
		admin = strings.TrimSpace(string(b))
	}
	if admin == "" {
		return fail(errors.New("who makes the schemas? Give --admin-url-file, KIGUMI_DATABASE_ADMIN_URL or database.adminUrlFile"))
	}
	targets, err := dbTargets(cfg, flags.Args())
	if err != nil {
		return fail(err)
	}
	var names []string
	for _, t := range targets {
		if t.ref.Database != nil && t.ref.Database.URLFile != "" {
			fmt.Fprintf(stderr, "note: %s has a database of its own (plugins[].database.urlFile), which is yours to set up\n", t.ref.Name)
			continue
		}
		if t.unknown && len(flags.Args()) == 0 {
			fmt.Fprintf(stderr, "note: %s has no manifest file, so it is left out; name it to set it up\n", t.ref.Name)
			continue
		}
		names = append(names, t.ref.Name)
	}
	a, err := database.New(d.URL, d.RolePrefix, d.KeyFile)
	if err != nil {
		return fail(err)
	}
	if database.Unverified(d.URL) {
		fmt.Fprintln(stderr, "warning: database.url does not check the server's certificate; use sslmode=verify-full in production")
	}
	notes := &dbNotes{}
	if !*dry {
		if err := sameUser(cfg.Server.DataDir); err != nil {
			return fail(err)
		}
		if notes, err = newNotes(cfg, stderr); err != nil {
			return fail(err)
		}
	}
	changes, err := a.Setup(ctx, admin, names, database.SetupOptions{RemoveOldLogins: *old, DryRun: *dry})
	if !*dry {
		for _, c := range changes {
			if len(c.Created)+len(c.Removed) > 0 {
				notes.note("setup", c.Plugin, false, map[string]any{"created": append([]string{}, c.Created...), "removed": append([]string{}, c.Removed...)})
			}
		}
	}
	if err != nil {
		return fail(err)
	}
	if *asJSON {
		return writeIndented(stdout, stderr, map[string]any{"dryRun": *dry, "plugins": changes})
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "PLUGIN\tSCHEMA\tMADE\tREMOVED")
	for _, c := range changes {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", c.Plugin, c.Schema, dash(strings.Join(c.Created, ", ")), dash(strings.Join(c.Removed, ", ")))
	}
	tw.Flush()
	if *dry {
		fmt.Fprintln(stdout, "\nNothing was changed (--dry-run).")
	}
	return 0
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func writeIndented(stdout, stderr io.Writer, v any) int {
	e := json.NewEncoder(stdout)
	e.SetIndent("", "  ")
	if err := e.Encode(v); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

// dbAnswer is what a plugin's db command prints with --json.
type dbAnswer struct {
	Plugin  string `json:"plugin"`
	Engine  string `json:"engine,omitempty"` // sqlite, postgres, or core's file
	Version int    `json:"version"`
	Latest  int    `json:"latest"`
	// State is current, pending, newer, empty, elsewhere or failed; or
	// exported, imported, copied or skipped.
	State   string `json:"state"`
	Applied int    `json:"applied,omitempty"` // schema changes made
	Records int64  `json:"records,omitempty"` // moved
	Message string `json:"message,omitempty"`
}

// dbPlugins runs verb on each plugin with the plugin's own program, which
// alone knows its schema.
func dbPlugins(ctx context.Context, verb string, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("db "+verb, flag.ContinueOnError)
	path := configFlag(flags, defaultConfig, "config file")
	asJSON := flags.Bool("json", false, "print JSON")
	if code, ok := parse(flags, args, dbUsage+"\nflags:\n", stdout, stderr); !ok {
		return code
	}
	cfg, targets, notes, err := dbOpen(*path, flags.Args(), verb == "migrate", stderr)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	as := dbEach(targets, "run its program's db "+verb+" where it runs", func(ref config.PluginRef) dbAnswer {
		if ref.Name == naming.ReservedPluginName {
			return coreSaid(coreDB(ctx, cfg, verb))
		}
		cmd, err := commandOf(ctx, cfg, ref, "", []string{"db", verb, "--json"})
		if err != nil {
			return dbFailed(ref, err)
		}
		var out, errs bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errs
		a, err := dbSaid(ref, verb, cmd.Run(), &out, &errs)
		if err != nil {
			return dbFailed(ref, err)
		}
		return a
	})
	if verb == "migrate" {
		notes.add(verb, as, func(a dbAnswer) map[string]any { return map[string]any{"applied": a.Applied, "engine": a.Engine} })
	}
	return dbReport(verb, as, *asJSON, stdout, stderr)
}

// dbReport prints the answers. It is 1 when one failed, and for check
// when a schema is not current.
func dbReport(verb string, as []dbAnswer, asJSON bool, stdout, stderr io.Writer) int {
	code := 0
	for _, a := range as {
		if a.State == "failed" || verb == "check" && a.State == "pending" {
			code = 1
		}
	}
	if asJSON {
		return max(code, writeIndented(stdout, stderr, map[string]any{"plugins": as}))
	}
	if len(as) == 0 {
		fmt.Fprintln(stdout, "No plugin keeps records in a database.")
		return 0
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	moved := verb == "export" || verb == "import" || verb == "copy"
	head := "SCHEMA"
	if moved {
		head = "RECORDS"
	}
	fmt.Fprintf(tw, "PLUGIN\tDATABASE\t%s\tSTATE\tNOTE\n", head)
	engines := map[string]string{"sqlite": "SQLite", "postgres": "PostgreSQL", "file": "File"}
	for _, a := range as {
		schema := "-"
		if a.Latest > 0 {
			schema = fmt.Sprintf("%d of %d", a.Version, a.Latest)
		}
		if moved {
			schema = strconv.FormatInt(a.Records, 10)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", a.Plugin, dash(engines[a.Engine]), schema, a.State, a.Message)
	}
	tw.Flush()
	return code
}
