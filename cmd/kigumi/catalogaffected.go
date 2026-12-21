package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
)

const catalogAffectedUsage = `usage: kigumi catalog affected (--base REF | --path FILE... | --paths-from FILE | --all) [flags]

Tells which entities a change to a repository touches, and who owns them,
from the folders the entities' spec.repositories name, as a CODEOWNERS
file would: the deepest folder that holds a changed file is the one it
belongs to. For CI that builds, tests or asks reviews only for what a
change touches, and for a check that every file has an owner.

  # a pull request: what it changes since it left main
  kigumi catalog affected --base origin/main

  # one build per component the change touches
  for dir in $(kigumi catalog affected --base origin/main --kind component --folders); do
    make -C "$dir" test
  done

  # every changed file must be in some entity's folder
  kigumi catalog affected --base origin/main --fail-on-unowned

  # a file list from elsewhere, one path per line
  git diff --name-only HEAD~1 | kigumi catalog affected --paths-from -

  # what is kept in the repository at all
  kigumi catalog affected --all

What changed is one of:
  --base REF      the files git diff finds from where HEAD (or --head) left
                  REF, as a pull request's diff: renamed files count at both
                  paths, deleted ones too. A shallow clone needs the base
                  fetched: git fetch --depth=50 origin main.
  --path FILE     files given by hand, repeatable
  --paths-from F  one path per line, from the file F or, with -, stdin
  --all           everything: every entity kept in the repository

The repository is --repository, in any form its host writes it (its page,
its https or SSH clone URL), else the URL of the git remote --remote
(origin) of the checkout this runs in. Every Repository of the catalog
with that URL counts, as when two teams each declare it.

It prints a table of the entities, their folders, owners and how many of
the paths each holds, then the paths no entity's folder holds; --json
prints what kigumi answered (one answer, however many requests it took),
--names each entity's name once and --folders each folder once, . for the
whole repository, for scripts. --kind keeps only entities of those kinds.

It exits 0 when done, 1 on an error, such as no Repository in the catalog
for the URL or a base git does not have, 2 on a usage error, and with
--fail-on-unowned 3 when a path is in no entity's folder. A path held only
by entities the token may not read or find counts as in none, so give the
token catalog.entity.read on what CI is to see.

` + connectNote

// affectedBatch is how many paths go in one lookup, catalog.v1's most;
// tests make it smaller.
var affectedBatch = 1000

// affectedUnowned is the exit code of paths in no entity's folder.
const affectedUnowned = 3

// stdin is what --paths-from - reads; tests replace it.
var stdin io.Reader = os.Stdin

// gitOutput runs git with args in the current directory, without a shell,
// and answers what it prints; its error says what git said.
var gitOutput = func(args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(errOut.String()); msg != "" {
			return nil, errors.New(msg)
		}
		return nil, err
	}
	return out, nil
}

// lookupAnswer is catalog.v1 lookupRepository's answer.
type lookupAnswer struct {
	Identity     string            `json:"identity"`
	Repositories []json.RawMessage `json:"repositories"`
	Entities     []lookupItem      `json:"entities"`
	Unowned      []string          `json:"unowned,omitempty"`
	Complete     bool              `json:"complete"`
}

type lookupItem struct {
	Entity     json.RawMessage `json:"entity"`
	Repository string          `json:"repository"`
	Path       string          `json:"path,omitempty"`
	Paths      []string        `json:"paths,omitempty"`
}

// lookupEntity is as much of an entity as the table shows.
type lookupEntity struct {
	Kind     string
	Metadata struct{ Name, Namespace string }
	Spec     struct{ Owner string }
	Limited  bool
}

func (e lookupEntity) ref() string {
	ns := e.Metadata.Namespace
	if ns == "" {
		ns = "default"
	}
	return strings.ToLower(e.Kind) + ":" + ns + "/" + e.Metadata.Name
}

// catalogAffected runs kigumi catalog affected.
func catalogAffected(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("catalog affected", flag.ContinueOnError)
	base := fs.String("base", "", "what changed is the git diff from where --head left this `ref`, such as origin/main")
	head := fs.String("head", "HEAD", "with --base, the `ref` the change is")
	var paths, kinds multiFlag
	fs.Var(&paths, "path", "what changed is this `file` or folder, from the repository's root; repeatable")
	pathsFrom := fs.String("paths-from", "", "what changed is read from this `file`, one path per line; - for stdin")
	all := fs.Bool("all", false, "every entity kept in the repository")
	repo := fs.String("repository", "", "the repository's `url`; the git remote's when left out")
	remote := fs.String("remote", "origin", "the git `remote` whose URL is the repository, without --repository")
	fs.Var(&kinds, "kind", "only entities of this `kind`, such as component; repeatable")
	asJSON := fs.Bool("json", false, "print what kigumi answered, as JSON")
	names := fs.Bool("names", false, "print each entity's name once, one a line")
	folders := fs.Bool("folders", false, "print each folder once, one a line, . for the whole repository")
	failUnowned := fs.Bool("fail-on-unowned", false, "exit 3 when a path is in no entity's folder")
	server := serverFlag(fs)
	if code, ok := parse(fs, args, catalogAffectedUsage+"\nflags:\n", stdout, stderr); !ok {
		return code
	}
	usage := func(msg string) int {
		fmt.Fprintln(stderr, "error:", msg)
		fmt.Fprintln(stderr, "see kigumi catalog affected --help")
		return 2
	}
	given := 0
	for _, set := range []bool{*base != "", len(paths) > 0, *pathsFrom != "", *all} {
		if set {
			given++
		}
	}
	switch {
	case fs.NArg() > 0:
		return usage("unexpected " + strconv.Quote(fs.Arg(0)) + "; the repository is --repository")
	case given != 1:
		return usage("say what changed with one of --base, --path, --paths-from or --all")
	case *all && *failUnowned:
		return usage("--fail-on-unowned needs the paths that changed, not --all")
	case btoi(*asJSON)+btoi(*names)+btoi(*folders) > 1:
		return usage("print one of --json, --names or --folders")
	case *head != "HEAD" && *base == "":
		return usage("--head goes with --base")
	}
	for _, k := range kinds {
		if strings.TrimSpace(k) == "" {
			return usage("--kind needs a kind, such as component")
		}
	}
	fail := func(err error) int {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}

	url := *repo
	if url == "" {
		out, err := gitOutput("remote", "get-url", "--", *remote)
		if err != nil {
			return fail(fmt.Errorf("no --repository, and git cannot tell the URL of the remote %s: %v", *remote, err))
		}
		url = strings.TrimSpace(string(out))
	}
	var changed []string
	switch {
	case *base != "":
		var err error
		if changed, err = gitChanged(*base, *head); err != nil {
			return fail(err)
		}
	case len(paths) > 0:
		changed = paths
	case *pathsFrom != "":
		var err error
		if changed, err = readPaths(*pathsFrom); err != nil {
			return fail(err)
		}
	}
	changed = cleanPaths(changed)
	if !*all && len(changed) == 0 {
		// Nothing changed touches nothing.
		if *asJSON {
			fmt.Fprintln(stdout, `{"entities": [], "unowned": []}`)
		} else if !*names && !*folders {
			fmt.Fprintln(stdout, "No files changed.")
		}
		return 0
	}

	target, err := targetServer(*server)
	if err != nil {
		return fail(err)
	}
	ans, err := lookupAll(target, url, changed, *all, stderr)
	if err != nil {
		return fail(err)
	}
	if len(kinds) > 0 {
		ans.Entities = slices.DeleteFunc(ans.Entities, func(it lookupItem) bool {
			var e lookupEntity
			_ = json.Unmarshal(it.Entity, &e)
			return !slices.ContainsFunc(kinds, func(k string) bool { return strings.EqualFold(k, e.Kind) })
		})
	}
	if !ans.Complete {
		fmt.Fprintln(stderr, "warning: the catalog is still reading its sources, so an entity can be missing")
	}

	switch {
	case *asJSON:
		b, _ := json.MarshalIndent(ans, "", "  ")
		stdout.Write(append(b, '\n'))
	case *names, *folders:
		seen := map[string]bool{}
		for _, it := range ans.Entities {
			var e lookupEntity
			_ = json.Unmarshal(it.Entity, &e)
			v := e.Metadata.Name
			if *folders {
				v = strings.TrimSuffix(it.Path, "/")
				if v == "" {
					v = "."
				}
			}
			if !seen[v] {
				seen[v] = true
				fmt.Fprintln(stdout, v)
			}
		}
	default:
		printAffected(stdout, ans, *all)
	}
	if *failUnowned && len(ans.Unowned) > 0 {
		if *asJSON || *names || *folders {
			fmt.Fprintf(stderr, "%d changed paths are in no entity's folder: %s\n", len(ans.Unowned), strings.Join(ans.Unowned, ", "))
		}
		if !ans.Complete {
			fmt.Fprintln(stderr, "error: the catalog is still reading its sources; try again once it has read them all")
			return 1
		}
		return affectedUnowned
	}
	return 0
}

// lookupAll asks catalog.v1 lookupRepository about the paths, in batches
// of affectedBatch, and makes the answers one: a folder that holds paths
// of several batches is one item with all of them.
func lookupAll(server, url string, paths []string, all bool, stderr io.Writer) (*lookupAnswer, error) {
	var batches [][]string
	if all {
		batches = [][]string{nil}
	}
	for start := 0; start < len(paths); start += affectedBatch {
		batches = append(batches, paths[start:min(start+affectedBatch, len(paths))])
	}
	out := &lookupAnswer{Repositories: []json.RawMessage{}, Entities: []lookupItem{}, Complete: true}
	if !all {
		out.Unowned = []string{}
	}
	at := map[string]int{} // repository, entity and folder -> index in out.Entities
	for i, batch := range batches {
		body, _ := json.Marshal(map[string]any{"url": url, "paths": batch})
		if batch == nil {
			body, _ = json.Marshal(map[string]any{"url": url})
		}
		raw, err := callServer(http.MethodPost, server, "/repositories/lookup", body, stderr)
		if err != nil {
			return nil, err
		}
		var a lookupAnswer
		if err := json.Unmarshal(raw, &a); err != nil {
			return nil, fmt.Errorf("kigumi answered what is not a repository lookup: %v", err)
		}
		if i == 0 {
			out.Identity, out.Repositories = a.Identity, a.Repositories
		}
		out.Complete = out.Complete && a.Complete
		for _, it := range a.Entities {
			var e lookupEntity
			_ = json.Unmarshal(it.Entity, &e)
			key := it.Repository + "\x00" + e.ref() + "\x00" + it.Path
			if j, ok := at[key]; ok {
				out.Entities[j].Paths = append(out.Entities[j].Paths, it.Paths...)
				continue
			}
			at[key] = len(out.Entities)
			out.Entities = append(out.Entities, it)
		}
		out.Unowned = append(out.Unowned, a.Unowned...)
	}
	// Deepest folder first across batches too, as one answer would be.
	slices.SortStableFunc(out.Entities, func(a, b lookupItem) int { return folderDepth(b.Path) - folderDepth(a.Path) })
	return out, nil
}

// folderDepth is how many folders deep a spec.repositories path is; 0 for
// the whole repository.
func folderDepth(p string) int {
	p = strings.Trim(p, "/")
	if p == "" {
		return 0
	}
	return strings.Count(p, "/") + 1
}

func printAffected(w io.Writer, ans *lookupAnswer, all bool) {
	if len(ans.Entities) == 0 {
		fmt.Fprintln(w, "No entity is kept where these files are.")
	} else {
		tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprint(tw, "REPOSITORY\tENTITY\tFOLDER\tOWNER")
		if !all {
			fmt.Fprint(tw, "\tFILES")
		}
		fmt.Fprintln(tw)
		for _, it := range ans.Entities {
			var e lookupEntity
			_ = json.Unmarshal(it.Entity, &e)
			folder, owner := it.Path, e.Spec.Owner
			if folder == "" {
				folder = "(whole repository)"
			}
			if owner == "" {
				owner = "none"
			}
			name := e.ref()
			if e.Limited {
				name += " (limited)"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s", it.Repository, name, folder, owner)
			if !all {
				fmt.Fprintf(tw, "\t%d", len(it.Paths))
			}
			fmt.Fprintln(tw)
		}
		tw.Flush()
	}
	if len(ans.Unowned) > 0 {
		fmt.Fprintf(w, "\nNot in any entity's folder (%d):\n", len(ans.Unowned))
		for _, p := range ans.Unowned {
			fmt.Fprintln(w, "  "+p)
		}
	}
}

// gitChanged answers the paths git diff finds from where head left base,
// as a pull request's diff: a rename's both paths, a deleted file's too.
func gitChanged(base, head string) ([]string, error) {
	for _, ref := range []string{base, head} {
		if strings.HasPrefix(ref, "-") {
			return nil, fmt.Errorf("%q is not a git ref", ref)
		}
	}
	out, err := gitOutput("-c", "core.quotepath=off", "diff", "--no-ext-diff", "--name-status", "-M", "-z", base+"..."+head, "--")
	if err != nil {
		return nil, fmt.Errorf("git cannot diff %s...%s: %v; in a shallow clone, fetch the base first, such as git fetch --depth=50 origin main", base, head, err)
	}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	var paths []string
	for i := 0; i < len(fields); {
		status := fields[i]
		if status == "" {
			break
		}
		n := 1
		if status[0] == 'R' || status[0] == 'C' {
			n = 2 // from and to
		}
		if i+n >= len(fields) {
			return nil, fmt.Errorf("git diff printed what cannot be read")
		}
		paths = append(paths, fields[i+1:i+1+n]...)
		i += 1 + n
	}
	return paths, nil
}

// readPaths reads one path per line from the file name, or stdin for -.
func readPaths(name string) ([]string, error) {
	r := stdin
	if name != "-" {
		f, err := os.Open(name)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		r = f
	}
	var out []string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		out = append(out, strings.TrimRight(sc.Text(), "\r"))
	}
	return out, sc.Err()
}

// cleanPaths drops blank paths and those given twice, and makes them
// relative to the repository's root; a path is otherwise kept as given,
// spaces too, as git names files.
func cleanPaths(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range in {
		if strings.TrimSpace(p) == "" {
			continue
		}
		p = strings.TrimPrefix(p, "./")
		p = strings.TrimLeft(p, "/")
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}
