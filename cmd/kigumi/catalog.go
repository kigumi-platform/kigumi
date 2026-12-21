package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	catalogspec "kigumi.sadman.xyz/kigumi/spec/catalog"
)

const catalogUsage = `usage: kigumi catalog validate [--extra-kind-schemas dir]... [--catalog dir]...
                               [--strict] <file or dir>...
       kigumi catalog validate --server URL [--new] [--strict] <file or dir>...
       kigumi catalog schema [--extra-kind-schemas dir]... [--kind Component]
       kigumi catalog schema --server URL [--kind Component]
       kigumi catalog affected (--base REF | --path FILE... | --paths-from FILE | --all) [flags]

validate checks catalog entity files, such as catalog-info.yaml, as the
catalog reads them (errors) and against the entity contract (warnings),
which includes a kind an entity selector names, such as a Workflow
target's, that is not built in or among the extra kinds. A directory is
read for *.yaml and *.yml files, hidden directories skipped. Exits 1 on an
error, or on a warning with --strict. What a plugin checks, such as a
selector's filter or a Workflow field's templates, only --server checks.

With --server, the running kigumi at URL checks the files against its
live catalog instead (catalog.v1 check), storing nothing: by its own
config, every source's entities and the refs among them, and the rules of
the plugins that own a kind (entity-validator.v1), such as a notification
policy routing to another group's webhook. The API token
is KIGUMI_API_TOKEN, else the contents of the file KIGUMI_API_TOKEN_FILE
names, else the one kigumi auth login stored for URL (read scope
on the catalog is enough). An entity the
catalog already has is a note, or with --new an error: the name is taken.
When the files hold rules of an entity-defaults provider, such as a
DefaultRule, a note for each rule says what it would change of the fields
filled in on the catalog's other entities, so a review sees how far it
reaches; notes never fail the check.

schema prints the entity contract as one JSON Schema, for editors and any
tool that wants it: save it and start an entity file with
  # yaml-language-server: $schema=./catalog.schema.json
With --kind, it is the schema of that kind's entities only. With
--server, it is the contract as the running kigumi at URL applies it, the
schemas of the extra kinds its catalog loads included (catalog.v1 schema).

--extra-kind-schemas reads the schemas of kinds that are not built in, such as
permission-rbac's Policy: files, or directories of *.yaml, *.yml and *.json
files, each a JSON Schema of a kind's spec naming the kind with x-kigumi-kind and
its group and version with x-kigumi-api-version, such as rbac.kigumi/v1. Those
kinds load as well and their entities are checked against them.

affected tells which entities a change to a repository touches, and who
owns them, from the entities' spec.repositories folders: see kigumi
catalog affected --help.
`

// catalogCmd runs kigumi catalog <subcommand>.
func catalogCmd(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) > 0 && args[0] == "validate":
		return catalogValidate(args[1:], stdout, stderr)
	case len(args) > 0 && args[0] == "schema":
		return catalogSchema(args[1:], stdout, stderr)
	case len(args) > 0 && args[0] == "affected":
		return catalogAffected(args[1:], stdout, stderr)
	}
	if len(args) == 1 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help" || args[0] == "help") {
		fmt.Fprint(stdout, catalogUsage)
		return 0
	}
	fmt.Fprint(stderr, catalogUsage)
	return 2
}

func catalogSchema(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("catalog schema", flag.ContinueOnError)
	kind := flags.String("kind", "", "a kind, such as Component: the schema of its entities only")
	server := liveServerFlag(flags, "the contract as the kigumi at `URL` applies it")
	var schemas dirs
	flags.Var(&schemas, "extra-kind-schemas", "read the schemas of kinds that are not built in from `dir`, or a file; repeatable")
	if code, ok := parse(flags, args, catalogUsage, stdout, stderr); !ok {
		return code
	}
	if flags.NArg() > 0 {
		fmt.Fprint(stderr, catalogUsage)
		return 2
	}
	if *server != "" {
		if len(schemas) > 0 {
			fmt.Fprintln(stderr, "error: with --server, the catalog's config decides the kinds; leave out --extra-kind-schemas")
			return 2
		}
		return schemaOnServer(*server, *kind, stdout, stderr)
	}
	set, err := readKinds(schemas)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	b, err := set.Bundle(*kind)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	stdout.Write(append(b, '\n'))
	return 0
}

// dirs is a flag that may be given more than once.
type dirs []string

func (d *dirs) String() string     { return strings.Join(*d, ",") }
func (d *dirs) Set(v string) error { *d = append(*d, v); return nil }

// catalogDoc is one entity document of a file.
type catalogDoc struct {
	file string
	line int
	e    *catalogspec.Entity
}

// finding is an error or a warning at a place in a file.
type finding struct {
	file     string
	line     int
	severity string // error, warning or note; a note is not counted
	msg      string
}

func catalogValidate(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("catalog validate", flag.ContinueOnError)
	strict := flags.Bool("strict", false, "fail on warnings too: what the catalog loads but the entity contract says is wrong")
	server := liveServerFlag(flags, "check against the live catalog of the kigumi at `URL`")
	isNew := flags.Bool("new", false, "with --server: an entity the catalog already has is an error, as for files that create entities")
	var context, schemas dirs
	flags.Var(&schemas, "extra-kind-schemas", "read the schemas of kinds that are not built in from `dir`, or a file; those kinds load as extra kinds; repeatable")
	flags.Var(&context, "catalog", "read `dir`, the rest of the catalog, for the entities refs may name and names may clash with; repeatable")
	if code, ok := parse(flags, args, catalogUsage, stdout, stderr); !ok {
		return code
	}
	if flags.NArg() == 0 {
		fmt.Fprint(stderr, catalogUsage)
		return 2
	}
	if *server != "" {
		if len(context) > 0 || len(schemas) > 0 {
			fmt.Fprintln(stderr, "error: with --server, the catalog's config decides the kinds and the catalog is the rest; leave out --extra-kind-schemas and --catalog")
			return 2
		}
		return checkOnServer(*server, *isNew, *strict, flags.Args(), stdout, stderr)
	}
	if *isNew {
		fmt.Fprintln(stderr, "error: --new needs --server: only the live catalog knows what exists")
		return 2
	}
	set, err := readKinds(schemas)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	files, err := yamlFiles(flags.Args())
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	contextFiles, err := yamlFiles(context)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	schema, err := set.Compile()
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}

	var found []finding
	var checked, known []catalogDoc
	for _, f := range files {
		docs, fs := readEntities(f, set, schema)
		found = append(found, fs...)
		checked = append(checked, docs...)
	}
	for _, f := range contextFiles {
		if !slices.Contains(files, f) {
			docs, _ := readEntities(f, set, nil) // their problems are not this check's
			known = append(known, docs...)
		}
	}

	// Names given twice, among the files and against the rest of the catalog.
	at := map[string]catalogDoc{}
	for _, d := range append(slices.Clone(known), checked...) {
		ref := d.e.Ref()
		if first, dup := at[ref]; dup {
			found = append(found, finding{d.file, d.line, "error", fmt.Sprintf("duplicate entity %s, already defined in %s:%d", ref, first.file, first.line)})
			continue
		}
		at[ref] = d
	}
	// Refs to entities that are not there, only when the rest of the
	// catalog is given: a file alone names entities defined elsewhere.
	if len(context) > 0 {
		for _, d := range checked {
			for _, r := range d.e.Refs {
				if _, ok := at[r.Target]; !ok {
					ref := d.e.Ref()
					found = append(found, finding{d.file, d.line, "error", "spec." + r.Field + " of " + ref + " refers to missing entity " + r.Target})
				}
			}
		}
	}

	return report(found, len(checked), len(files), *strict, stdout, stderr)
}

// report prints the findings in file and line order and a summary, and
// answers the exit code: 1 on an error, or a warning when strict.
func report(found []finding, entities, files int, strict bool, stdout, stderr io.Writer) int {
	slices.SortStableFunc(found, func(a, b finding) int {
		if c := strings.Compare(a.file, b.file); c != 0 {
			return c
		}
		return a.line - b.line
	})
	var errs, warns int
	for _, f := range found {
		switch f.severity {
		case "error":
			errs++
		case "warning":
			warns++
		}
		if f.file == "" { // about no file, such as a provider that cannot be asked
			fmt.Fprintf(stdout, "%s: %s\n", f.severity, f.msg)
			continue
		}
		fmt.Fprintf(stdout, "%s:%d: %s: %s\n", f.file, f.line, f.severity, f.msg)
	}
	fmt.Fprintf(stderr, "%s in %s: %s, %s\n", count(entities, "entity", "entities"), count(files, "file", "files"),
		count(errs, "error", "errors"), count(warns, "warning", "warnings"))
	if errs > 0 || strict && warns > 0 {
		return 1
	}
	return 0
}

// readKinds reads the schemas of kinds that are not built in from the
// files paths name, as yamlFiles lists them, and *.json files as well, and
// answers the set of the built-in kinds and theirs.
func readKinds(paths []string) (*catalogspec.KindSet, error) {
	files, err := yamlFiles(paths, ".json")
	if err != nil {
		return nil, err
	}
	var kinds []catalogspec.Kind
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		k, err := catalogspec.ParseKind(b)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		k.Source = f
		kinds = append(kinds, k)
	}
	return catalogspec.NewKindSet(kinds...)
}

// yamlFiles lists the files paths name: a file as it is, a directory's
// *.yaml and *.yml files, and files with the extensions in more, hidden
// directories skipped, in order.
func yamlFiles(paths []string, more ...string) ([]string, error) {
	var out []string
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			out = append(out, filepath.Clean(p))
			continue
		}
		err = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if path != p && strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if ext := filepath.Ext(path); ext == ".yaml" || ext == ".yml" || slices.Contains(more, ext) {
				out = append(out, path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// readEntities reads the entities of a file, as the catalog does, and
// what is wrong with them: the catalog's problems as errors and, with a
// schema, what the entity contract says of documents that have none, and
// the kinds their entity selectors name that set does not load, as
// warnings.
func readEntities(file string, set *catalogspec.KindSet, schema *catalogspec.Schema) ([]catalogDoc, []finding) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, []finding{{file, 0, "error", err.Error()}}
	}
	var docs []catalogDoc
	var found []finding
	dec := yaml.NewDecoder(bytes.NewReader(b))
	for {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return docs, append(found, finding{file, 0, "error", strings.TrimPrefix(err.Error(), "yaml: ")})
		}
		if len(n.Content) == 0 {
			continue // an empty document
		}
		doc := n.Content[0]
		if doc.Kind == yaml.ScalarNode && doc.Tag == "!!null" {
			continue // only comments, as catalog sources skip it
		}
		e, probs := set.Decode(doc)
		for _, p := range probs {
			found = append(found, finding{file, doc.Line, "error", p})
		}
		if e != nil {
			docs = append(docs, catalogDoc{file, doc.Line, e})
		}
		if schema == nil || len(probs) > 0 {
			continue // the catalog's problems first
		}
		var v any
		if err := doc.Decode(&v); err != nil {
			continue
		}
		for _, p := range append(schema.Validate(v), set.SelectorProblems(v)...) {
			found = append(found, finding{file, doc.Line, "warning", p.String()})
		}
	}
	return docs, found
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
