package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/audit"
	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/core"
	"kigumi.sadman.xyz/kigumi/internal/naming"
)

// An export is a zip file: what each plugin's program wrote, which only it
// can read, and exportManifest, last.
const (
	exportManifestName = "manifest.json"
	exportFormat       = 1
)

type exportManifest struct {
	Format  int              `json:"format"`
	Created time.Time        `json:"created"`
	Version string           `json:"version"` // core's
	Plugins []exportedPlugin `json:"plugins"`
}

type exportedPlugin struct {
	Plugin  string `json:"plugin"`
	File    string `json:"file"`
	SHA256  string `json:"sha256"`
	Engine  string `json:"engine"`
	Schema  int    `json:"schema"`
	Records int64  `json:"records"`
}

// dbArgs parses args, flags before and after the others.
func dbArgs(flags *flag.FlagSet, args []string, stdout, stderr io.Writer) (rest []string, code int, ok bool) {
	for {
		if code, ok = parse(flags, args, dbUsage+"\nflags:\n", stdout, stderr); !ok {
			return nil, code, false
		}
		if flags.NArg() == 0 {
			return rest, 0, true
		}
		rest, args = append(rest, flags.Arg(0)), flags.Args()[1:]
	}
}

func dbExport(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("db export", flag.ContinueOnError)
	path := configFlag(flags, defaultConfig, "config file")
	to := flags.String("o", "", "the file to write, which must not exist; - for stdout")
	asJSON := flags.Bool("json", false, "print JSON")
	names, code, ok := dbArgs(flags, args, stdout, stderr)
	if !ok {
		return code
	}
	fail := func(err error) int { fmt.Fprintln(stderr, "error:", err); return 1 }
	if *to == "" {
		return fail(errors.New("which file? Give -o, such as -o kigumi-records.zip"))
	}
	cfg, targets, notes, err := dbOpen(*path, names, true, stderr)
	if err != nil {
		return fail(err)
	}
	out, report := stdout, stderr
	done := func(bool) error { return nil }
	if *to != "-" {
		f, finish, err := newFile(*to)
		if err != nil {
			return fail(err)
		}
		defer finish(false)
		out, report, done = f, stdout, finish
	}
	z := zip.NewWriter(out)
	m := exportManifest{Format: exportFormat, Created: time.Now().UTC().Truncate(time.Second), Version: version, Plugins: []exportedPlugin{}}
	as := dbEach(targets, "run its program's db export where it runs", func(ref config.PluginRef) dbAnswer {
		p := exportedPlugin{Plugin: ref.Name, File: ref.Name + ".jsonl"}
		w, err := z.CreateHeader(&zip.FileHeader{Name: p.File, Method: zip.Deflate, Modified: m.Created})
		if err != nil {
			return dbFailed(ref, err)
		}
		sum := sha256.New()
		var a dbAnswer
		if ref.Name == naming.ReservedPluginName {
			a = coreSaid(exportCore(ctx, cfg, io.MultiWriter(w, sum)))
		} else {
			var said bytes.Buffer
			cmd, err := commandOf(ctx, cfg, ref, "", []string{"db", "export", "--json"})
			if err != nil {
				return dbFailed(ref, err)
			}
			cmd.Stdout, cmd.Stderr = io.MultiWriter(w, sum), &said
			if a, err = dbSaid(ref, "export", cmd.Run(), &said, &said); err != nil {
				a = dbFailed(ref, err)
			}
		}
		if a.State == "exported" {
			p.SHA256, p.Engine, p.Schema, p.Records = hex.EncodeToString(sum.Sum(nil)), a.Engine, a.Version, a.Records
			m.Plugins = append(m.Plugins, p)
		}
		return a
	})
	failed := slices.ContainsFunc(as, func(a dbAnswer) bool { return a.State == "failed" })
	if !failed {
		w, err := z.Create(exportManifestName)
		if err == nil {
			e := json.NewEncoder(w)
			e.SetIndent("", "  ")
			err = e.Encode(m)
		}
		if err = errors.Join(err, z.Close()); err == nil {
			err = done(true)
		}
		if err != nil {
			return fail(err)
		}
	}
	notes.add("export", as, func(a dbAnswer) map[string]any { return map[string]any{"records": a.Records, "engine": a.Engine} })
	code = dbReport("export", as, *asJSON, report, stderr)
	switch {
	case failed:
		fmt.Fprintln(stderr, "error: nothing was exported, as a part of the records is no backup; name the plugins to leave one out")
	case !*asJSON && *to != "-":
		fmt.Fprintf(report, "\nWrote %s. It holds password hashes and keys: keep it as you keep secrets.\n", *to)
	}
	return code
}

// newFile makes path once finish(true) is called; until then what is
// written is in a file beside it.
func newFile(path string) (*os.File, func(ok bool) error, error) {
	if _, err := os.Lstat(path); err == nil {
		return nil, nil, fmt.Errorf("%s exists already", path)
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*") // 0600
	if err != nil {
		return nil, nil, err
	}
	finished := false
	return f, func(ok bool) error {
		if finished {
			return nil
		}
		finished = true
		defer os.Remove(f.Name())
		if !ok {
			return f.Close()
		}
		if err := errors.Join(f.Sync(), f.Close()); err != nil {
			return err
		}
		return os.Link(f.Name(), path) // fails when someone made it meanwhile
	}, nil
}

func dbImport(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("db import", flag.ContinueOnError)
	path := configFlag(flags, defaultConfig, "config file")
	replace := flags.Bool("replace", false, "delete the records the plugins have")
	asJSON := flags.Bool("json", false, "print JSON")
	rest, code, ok := dbArgs(flags, args, stdout, stderr)
	if !ok {
		return code
	}
	fail := func(err error) int { fmt.Fprintln(stderr, "error:", err); return 1 }
	if len(rest) == 0 {
		return fail(errors.New("which file? Give one that kigumi db export wrote"))
	}
	file, names := rest[0], rest[1:]
	// Every part is checked before the first plugin's records change.
	z, m, err := openExport(file)
	if err != nil {
		return fail(fmt.Errorf("%s: %w", file, err))
	}
	defer z.Close()
	parts := map[string]exportedPlugin{}
	for _, p := range m.Plugins {
		parts[p.Plugin] = p
	}
	for _, n := range names {
		if _, ok := parts[n]; !ok {
			return fail(fmt.Errorf("%s has no records of %s", file, n))
		}
	}
	cfg, targets, notes, err := dbOpen(*path, names, true, stderr)
	if err != nil {
		return fail(err)
	}
	var skipped []dbAnswer
	if len(names) == 0 {
		for _, p := range m.Plugins {
			if !slices.ContainsFunc(targets, func(t dbPlugin) bool { return t.ref.Name == p.Plugin }) {
				skipped = append(skipped, dbAnswer{Plugin: p.Plugin, State: "skipped", Message: "kigumi.yml has no such plugin that keeps records"})
			}
		}
		targets = slices.DeleteFunc(targets, func(t dbPlugin) bool { _, ok := parts[t.ref.Name]; return !ok })
	}
	as := dbEach(targets, "run its program's db import where it runs", func(ref config.PluginRef) dbAnswer {
		p := parts[ref.Name]
		in, err := z.Open(p.File)
		if err != nil {
			return dbFailed(ref, err)
		}
		defer in.Close()
		if ref.Name == naming.ReservedPluginName {
			return coreSaid(importCore(ctx, cfg, in, *replace))
		}
		cmd, err := commandOf(ctx, cfg, ref, "", importArgs(*replace))
		if err != nil {
			return dbFailed(ref, err)
		}
		var out, errs bytes.Buffer
		cmd.Stdin, cmd.Stdout, cmd.Stderr = in, &out, &errs
		a, err := dbSaid(ref, "import", cmd.Run(), &out, &errs)
		if err != nil {
			return dbFailed(ref, err)
		}
		return a
	})
	notes.add("import", as, func(a dbAnswer) map[string]any {
		return map[string]any{"records": a.Records, "engine": a.Engine, "replaced": *replace}
	})
	code = dbReport("import", append(as, skipped...), *asJSON, stdout, stderr)
	dbUnfinished(as, "imported", stderr)
	return code
}

func importArgs(replace bool) []string {
	args := []string{"db", "import", "--json"}
	if replace {
		args = append(args, "--replace")
	}
	return args
}

// openExport opens an export and checks that every part is whole.
func openExport(path string) (*zip.ReadCloser, *exportManifest, error) {
	z, err := zip.OpenReader(path)
	if err != nil {
		if errors.Is(err, zip.ErrFormat) {
			err = errors.New("it is not an export, or was cut off")
		}
		return nil, nil, err
	}
	m, err := checkExport(&z.Reader)
	if err != nil {
		z.Close()
		return nil, nil, err
	}
	return z, m, nil
}

func checkExport(z *zip.Reader) (*exportManifest, error) {
	f, err := z.Open(exportManifestName)
	if err != nil {
		return nil, errors.New("it is not an export: it has no " + exportManifestName)
	}
	defer f.Close()
	m := &exportManifest{}
	if err := json.NewDecoder(f).Decode(m); err != nil || m.Format < 1 {
		return nil, errors.New("it is not an export: " + exportManifestName + " can't be read")
	}
	if m.Format > exportFormat {
		return nil, errors.New("a newer kigumi made it: import it with that version")
	}
	for _, p := range m.Plugins {
		sum := sha256.New()
		in, err := z.Open(p.File)
		if err == nil {
			_, err = io.Copy(sum, in)
			in.Close()
		}
		if err != nil || hex.EncodeToString(sum.Sum(nil)) != p.SHA256 {
			return nil, fmt.Errorf("the records of %s are damaged; nothing was imported", p.Plugin)
		}
	}
	return m, nil
}

func dbCopy(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("db copy", flag.ContinueOnError)
	path := configFlag(flags, defaultConfig, "config file")
	to := flags.String("to", "postgres", "postgres, from the SQLite files; or sqlite, back to them")
	replace := flags.Bool("replace", false, "delete the records that are there")
	asJSON := flags.Bool("json", false, "print JSON")
	names, code, ok := dbArgs(flags, args, stdout, stderr)
	if !ok {
		return code
	}
	fail := func(err error) int { fmt.Fprintln(stderr, "error:", err); return 1 }
	from := map[string]string{"postgres": "sqlite", "sqlite": "postgres"}[*to]
	if from == "" {
		return fail(fmt.Errorf("--to is %q, want postgres or sqlite", *to))
	}
	cfg, targets, notes, err := dbOpen(*path, names, true, stderr)
	if err != nil {
		return fail(err)
	}
	as := dbEach(targets, "run its program's db export and db import where it runs", func(ref config.PluginRef) dbAnswer {
		if ref.Name == naming.ReservedPluginName {
			return coreSaid(copyCore(ctx, cfg, *to, *replace))
		}
		a, err := copyRecords(ctx, cfg, ref, from, *to, *replace)
		if err != nil {
			return dbFailed(ref, err)
		}
		return a
	})
	notes.add("copy", as, func(a dbAnswer) map[string]any {
		return map[string]any{"records": a.Records, "engine": *to, "replaced": *replace}
	})
	code = dbReport("copy", as, *asJSON, stdout, stderr)
	dbUnfinished(as, "copied", stderr)
	return code
}

// copyRecords pipes ref's export from one database into its import to the
// other. The import checks that it got all of it.
func copyRecords(ctx context.Context, cfg *config.Config, ref config.PluginRef, from, to string, replace bool) (dbAnswer, error) {
	src, err := commandOf(ctx, cfg, ref, from, []string{"db", "export", "--stopped", "--json"})
	if err != nil {
		return dbAnswer{}, err
	}
	dst, err := commandOf(ctx, cfg, ref, to, importArgs(replace))
	if err != nil {
		return dbAnswer{}, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return dbAnswer{}, err
	}
	var srcSaid, out, errs bytes.Buffer
	src.Stdout, src.Stderr = w, &srcSaid
	dst.Stdin, dst.Stdout, dst.Stderr = r, &out, &errs
	err = src.Start()
	w.Close()
	if err != nil {
		r.Close()
		return dbAnswer{}, err
	}
	dstErr := dst.Start()
	r.Close() // one that ends early ends the other
	if dstErr == nil {
		dstErr = dst.Wait()
	}
	srcErr := src.Wait()
	exported, xerr := dbSaid(ref, "export", srcErr, &srcSaid, &srcSaid)
	if xerr == nil && exported.State != "exported" { // failed, or empty
		return exported, nil
	}
	a, err := dbSaid(ref, "import", dstErr, &out, &errs)
	if err != nil {
		return a, err
	}
	if a.State != "imported" {
		return a, nil
	}
	if xerr != nil {
		return a, xerr
	}
	if a.Records != exported.Records {
		return a, fmt.Errorf("%d records were read and %d written", exported.Records, a.Records)
	}
	a.State = "copied"
	return a, nil
}

// dbEach asks each plugin that core runs, one after another.
func dbEach(targets []dbPlugin, elsewhere string, do func(config.PluginRef) dbAnswer) []dbAnswer {
	out := []dbAnswer{}
	for _, t := range targets {
		switch {
		case t.core:
			out = append(out, do(t.ref))
		case t.ref.Run == "":
			out = append(out, dbAnswer{Plugin: t.ref.Name, State: "elsewhere", Message: elsewhere})
		case t.unknown:
			out = append(out, dbFailed(t.ref, errors.New("no plugin.yml next to its program: build it, or set plugins[].manifest")))
		default:
			out = append(out, do(t.ref))
		}
	}
	return out
}

// coreSaid is core's own answer.
func coreSaid(a dbAnswer, err error) dbAnswer {
	ref := config.PluginRef{Name: naming.ReservedPluginName}
	if err != nil {
		return dbFailed(ref, err)
	}
	a.Plugin = ref.Name
	return a
}

func dbFailed(ref config.PluginRef, err error) dbAnswer {
	return dbAnswer{Plugin: ref.Name, State: "failed", Message: err.Error()}
}

// dbSaid is the answer of a plugin's db command that ended with err: the
// last line of answer.
func dbSaid(ref config.PluginRef, verb string, err error, answer, errs *bytes.Buffer) (dbAnswer, error) {
	a := dbAnswer{}
	last := func(b *bytes.Buffer) string {
		s := strings.TrimSpace(b.String())
		return s[strings.LastIndexByte(s, '\n')+1:]
	}
	if json.Unmarshal([]byte(last(answer)), &a) == nil && a.State != "" {
		a.Plugin = ref.Name
		return a, nil
	}
	if err == nil {
		err = errors.New("it answered no JSON")
	}
	if l := last(errs); l != "" {
		err = errors.New(l)
	}
	return dbAnswer{}, fmt.Errorf("%s db %s: %w", filepath.Base(ref.Run), verb, err)
}

// dbUnfinished says what to do after some plugins failed and others not.
func dbUnfinished(as []dbAnswer, done string, stderr io.Writer) {
	var ok, failed []string
	for _, a := range as {
		switch a.State {
		case done:
			ok = append(ok, a.Plugin)
		case "failed":
			failed = append(failed, a.Plugin)
		}
	}
	if len(ok) > 0 && len(failed) > 0 {
		fmt.Fprintf(stderr, "\nThe records of a plugin that failed did not change. The others are %s. Once it is fixed, name only: %s\n", done, strings.Join(failed, " "))
	}
}

// dbNotes tells core what commands did, for its audit log.
type dbNotes struct {
	dir    string // "" when audit is off, or may be left out
	who    string
	stderr io.Writer
}

// dbOpen reads the config and the plugins a command is for, and makes sure
// that one that changes or reads out records can be recorded.
func dbOpen(path string, names []string, record bool, stderr io.Writer) (*config.Config, []dbPlugin, *dbNotes, error) {
	cfg, err := loadConfig(path)
	if err != nil {
		return nil, nil, nil, err
	}
	targets, err := dbTargets(cfg, names)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := sameUser(cfg.Server.DataDir); err != nil {
		return nil, nil, nil, err
	}
	notes := &dbNotes{}
	if record {
		notes, err = newNotes(cfg, stderr)
	}
	return cfg, targets, notes, err
}

func newNotes(cfg *config.Config, stderr io.Writer) (*dbNotes, error) {
	n := &dbNotes{stderr: stderr}
	if !cfg.Audit.On() {
		return n, nil
	}
	instance, err := core.AuditInstance(cfg.Audit)
	if err == nil {
		n.dir, err = audit.CommandNotes(cfg.Audit.Dir, instance)
	}
	if err != nil {
		if cfg.Audit.OnFailure == config.AuditRefuse {
			return nil, fmt.Errorf("this can't be recorded in the audit log, and audit.onFailure is refuse: %w", err)
		}
		fmt.Fprintln(stderr, "warning: this is not recorded in the audit log:", err)
		n.dir = ""
	}
	if u, err := user.Current(); err == nil {
		n.who = u.Username
	} else {
		n.who = strconv.Itoa(os.Getuid())
	}
	return n, nil
}

// sameUser refuses root where core runs as someone else: files root makes
// there are ones core and its plugins can't open.
func sameUser(dir string) error {
	st, err := os.Stat(dir)
	if err != nil || os.Geteuid() != 0 {
		return nil // not made yet; or the files' modes decide
	}
	s, ok := st.Sys().(*syscall.Stat_t)
	if !ok || s.Uid == 0 {
		return nil
	}
	who := strconv.Itoa(int(s.Uid))
	if u, err := user.LookupId(who); err == nil {
		who = u.Username
	}
	return fmt.Errorf("run this as %s, who owns %s, and not as root", who, dir)
}

// add leaves a note for each plugin that op did something for, or failed.
func (n *dbNotes) add(op string, as []dbAnswer, data func(dbAnswer) map[string]any) {
	for _, a := range as {
		if a.State == "failed" || a.State == "exported" || a.State == "imported" || a.State == "copied" || op == "migrate" && a.Applied > 0 {
			d := map[string]any{}
			if a.State != "failed" {
				d = data(a)
			}
			n.note(op, a.Plugin, a.State == "failed", d)
		}
	}
}

func (n *dbNotes) note(op, plugin string, failed bool, data map[string]any) {
	if n.dir == "" {
		return
	}
	data["osUser"], data["at"] = n.who, time.Now().UTC().Format(time.RFC3339)
	c := audit.Command{ID: rand.Text(), Type: "core.database." + op, Plugin: plugin, Failed: failed, Data: data}
	if err := c.Note(n.dir); err != nil {
		fmt.Fprintf(n.stderr, "warning: the %s of %s is not recorded in the audit log: %v\n", op, plugin, err)
	}
}
