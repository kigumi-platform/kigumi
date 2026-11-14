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

const catalogUsage = `usage: kigumi catalog validate [--extra-kind-schemas dir]... [--extra-kinds Role,...]
                               [--catalog dir]... [--strict] <file or dir>...
       kigumi catalog schema [--extra-kind-schemas dir]... [--kind Component]

validate checks catalog entity files, such as catalog-info.yaml, as the
catalog reads them (errors) and against the entity contract (warnings). A
directory is read for *.yaml and *.yml files, hidden directories skipped.
Exits 1 on an error, or on a warning with --strict.

schema prints the entity contract as one JSON Schema, for editors and any
tool that wants it: save it and start an entity file with
  # yaml-language-server: $schema=./catalog.schema.json
With --kind, it is the schema of that kind's entities only.

--extra-kind-schemas reads the schemas of kinds that are not built in, such as
permission-rbac's Policy: files, or directories of *.yaml, *.yml and *.json
files, each a JSON Schema of a kind's spec naming the kind with x-kind.
Those kinds load as extra kinds and their entities are checked against them.
`

// catalogCmd runs kigumi catalog <subcommand>.
func catalogCmd(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) > 0 && args[0] == "validate":
		return catalogValidate(args[1:], stdout, stderr)
	case len(args) > 0 && args[0] == "schema":
		return catalogSchema(args[1:], stdout, stderr)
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
	var schemas dirs
	flags.Var(&schemas, "extra-kind-schemas", "read the schemas of kinds that are not built in from `dir`, or a file; repeatable")
	if code, ok := parse(flags, args, catalogUsage, stdout, stderr); !ok {
		return code
	}
	if flags.NArg() > 0 {
		fmt.Fprint(stderr, catalogUsage)
		return 2
	}
	kinds, err := readKinds(schemas)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	b, err := catalogspec.Bundle(*kind, kinds...)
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
	file    string
	line    int
	warning bool
	msg     string
}

func catalogValidate(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("catalog validate", flag.ContinueOnError)
	extra := flags.String("extra-kinds", "", "kinds to load as well as the built-in ones, comma-separated, as the catalog's extraKinds")
	strict := flags.Bool("strict", false, "fail on warnings too: what the catalog loads but the entity contract says is wrong")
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
	kinds, err := readKinds(schemas)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	var extraKinds []string
	for _, k := range kinds {
		extraKinds = append(extraKinds, k.Name)
	}
	for k := range strings.SplitSeq(*extra, ",") {
		if k = strings.TrimSpace(k); k != "" {
			extraKinds = append(extraKinds, k)
		}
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
	schema, err := catalogspec.Compile(kinds...)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}

	var found []finding
	var checked, known []catalogDoc
	for _, f := range files {
		docs, fs := readEntities(f, extraKinds, schema)
		found = append(found, fs...)
		checked = append(checked, docs...)
	}
	for _, f := range contextFiles {
		if !slices.Contains(files, f) {
			docs, _ := readEntities(f, extraKinds, nil) // their problems are not this check's
			known = append(known, docs...)
		}
	}

	// Names given twice, among the files and against the rest of the catalog.
	at := map[string]catalogDoc{}
	for _, d := range append(slices.Clone(known), checked...) {
		ref := catalogspec.RefOf(d.e.Kind, d.e.Metadata.Namespace, d.e.Metadata.Name)
		if first, dup := at[ref]; dup {
			found = append(found, finding{d.file, d.line, false, fmt.Sprintf("duplicate entity %s, already defined in %s:%d", ref, first.file, first.line)})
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
					ref := catalogspec.RefOf(d.e.Kind, d.e.Metadata.Namespace, d.e.Metadata.Name)
					found = append(found, finding{d.file, d.line, false, "spec." + r.Field + " of " + ref + " refers to missing entity " + r.Target})
				}
			}
		}
	}

	slices.SortStableFunc(found, func(a, b finding) int {
		if c := strings.Compare(a.file, b.file); c != 0 {
			return c
		}
		return a.line - b.line
	})
	var errs, warns int
	for _, f := range found {
		kind := "error"
		if f.warning {
			kind, warns = "warning", warns+1
		} else {
			errs++
		}
		fmt.Fprintf(stdout, "%s:%d: %s: %s\n", f.file, f.line, kind, f.msg)
	}
	fmt.Fprintf(stderr, "%s in %s: %s, %s\n", count(len(checked), "entity", "entities"), count(len(files), "file", "files"),
		count(errs, "error", "errors"), count(warns, "warning", "warnings"))
	if errs > 0 || *strict && warns > 0 {
		return 1
	}
	return 0
}

// readKinds reads the schemas of kinds that are not built in from the
// files paths name, as yamlFiles lists them, and *.json files as well.
func readKinds(paths []string) ([]catalogspec.Kind, error) {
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
		kinds = append(kinds, k)
	}
	return kinds, nil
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
// schema, what the entity contract says of documents that have none, as
// warnings.
func readEntities(file string, extraKinds []string, schema *catalogspec.Schema) ([]catalogDoc, []finding) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, []finding{{file, 0, false, err.Error()}}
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
			return docs, append(found, finding{file, 0, false, strings.TrimPrefix(err.Error(), "yaml: ")})
		}
		if len(n.Content) == 0 {
			continue // an empty document
		}
		doc := n.Content[0]
		if doc.Kind == yaml.ScalarNode && doc.Tag == "!!null" {
			continue // only comments, as catalog sources skip it
		}
		e, probs := catalogspec.Decode(doc, extraKinds)
		for _, p := range probs {
			found = append(found, finding{file, doc.Line, false, p})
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
		for _, p := range schema.Validate(v) {
			found = append(found, finding{file, doc.Line, true, p.String()})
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
