// Command changelog keeps CHANGELOG.md. Each change people notice adds a note,
// a small file in changes/, so that two changes never edit the same lines.
//
//	changelog check              the notes and CHANGELOG.md are well formed
//	changelog commits BASE..HEAD every commit that changes what is released has a note
//	changelog release 1.2.3      moves the notes into CHANGELOG.md as v1.2.3
//	changelog show v1.2.3 [URL]  prints a version's part, for its release page;
//	                             links to files start with URL there
//
// It works on the repository it is run in.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	file = "CHANGELOG.md"
	dir  = "changes"
)

// kinds are the headings a note may have, in the order a version shows them.
var kinds = []string{"Action needed", "Added", "Changed", "Fixed", "Security"}

// noNote is the line of a commit message that says people won't notice it.
const noNote = "Changelog: none"

func main() {
	if err := run(os.Stdout, os.Args[1:], time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, "changelog:", err)
		os.Exit(1)
	}
}

func run(out io.Writer, args []string, now time.Time) error {
	cmd, arg := "", ""
	if len(args) > 0 {
		cmd = args[0]
	}
	if len(args) > 1 {
		arg = args[1]
	}
	base := ""
	if len(args) > 2 {
		base = args[2]
	}
	switch {
	case cmd == "check" && len(args) == 1:
		return check()
	case cmd == "commits" && len(args) == 2:
		return commits(arg)
	case cmd == "release" && len(args) == 2:
		return release(arg, now)
	case cmd == "show" && (len(args) == 2 || len(args) == 3):
		text, err := show(arg)
		if base != "" {
			text = fileLink.ReplaceAllString(text, "]("+strings.TrimSuffix(base, "/")+"/$1")
		}
		if err == nil {
			_, err = io.WriteString(out, text)
		}
		return err
	}
	return errors.New("want check, commits BASE..HEAD, release 1.2.3 or show v1.2.3 [URL]")
}

// note is what a file of changes/ adds, by heading.
type note map[string][]string

// goodItem is how every item reads: what it is about, then a sentence.
var goodItem = regexp.MustCompile(`(?s)^- \*\*[^*:]+:\*\* .*[.)]$`)

// parseNote reads the headings of a note and the list items under them.
func parseNote(name, src string) (note, error) {
	n, kind := note{}, ""
	for i, l := range strings.Split(strings.TrimRight(src, "\n"), "\n") {
		bad := func(what string) error { return fmt.Errorf("%s:%d: %s", name, i+1, what) }
		switch {
		case strings.HasPrefix(l, "#"):
			kind = strings.TrimPrefix(l, "### ")
			if !slices.Contains(kinds, kind) {
				return nil, bad("want a heading such as \"### Added\", one of: " + strings.Join(kinds, ", "))
			}
		case strings.TrimSpace(l) == "":
		case kind == "":
			return nil, bad("start with a heading such as \"### Added\"")
		case strings.HasPrefix(l, "- "):
			n[kind] = append(n[kind], l)
		case strings.HasPrefix(l, "  ") && len(n[kind]) > 0:
			n[kind][len(n[kind])-1] += "\n" + l
		default:
			return nil, bad("want a list item, starting with \"- \"")
		}
	}
	if len(n) == 0 {
		return nil, fmt.Errorf("%s: no list item", name)
	}
	for _, k := range kinds {
		for _, it := range n[k] {
			if !goodItem.MatchString(it) {
				return nil, fmt.Errorf("%s: %q: want \"- **Part:** What is different.\", with a plugin's name or a part such as Images", name, it)
			}
		}
	}
	return n, nil
}

// byPart orders items by the part they are about, whatever its case.
func byPart(a, b string) int {
	part := func(it string) string { p, _, _ := strings.Cut(it, ":**"); return strings.ToLower(p) }
	return strings.Compare(part(a), part(b))
}

// checkVersion holds a version of CHANGELOG.md to the pattern release writes:
// a few words when needed, then the headings in order, each with its items by
// part.
func checkVersion(p part) error {
	name := file + ": " + p.version
	_, rest, ok := strings.Cut("\n"+p.text, "\n### ")
	if !ok {
		return nil // words only
	}
	n, err := parseNote(name, "### "+rest)
	if err != nil {
		return err
	}
	var got, want []string
	for _, m := range regexp.MustCompile(`(?m)^### (.*)$`).FindAllStringSubmatch(p.text, -1) {
		got = append(got, m[1])
	}
	for _, k := range kinds {
		if len(n[k]) > 0 {
			want = append(want, k)
		}
		if !slices.IsSortedFunc(n[k], byPart) {
			return fmt.Errorf("%s: sort the items of %q by part", name, k)
		}
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("%s: has the headings %s, want %s", name, strings.Join(got, ", "), strings.Join(want, ", "))
	}
	return nil
}

// notes are the files of changes/, but for its README.md.
func notes() ([]string, error) {
	all, err := filepath.Glob(dir + "/*.md")
	return slices.DeleteFunc(all, func(f string) bool { return path.Base(f) == "README.md" }), err
}

// up is a link out of changes/. CHANGELOG.md is a folder above it.
var up = regexp.MustCompile(`\]\(\.\./`)

// fileLink is a link to a file of the repository.
var fileLink = regexp.MustCompile(`\]\(([\w.][\w./-]*(?:#[^)]*)?\))`)

// merged is what every note says, by heading.
func merged() (note, []string, error) {
	files, err := notes()
	if err != nil {
		return nil, nil, err
	}
	all := note{}
	var bad []error
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			return nil, nil, err
		}
		n, err := parseNote(f, string(src))
		if err != nil {
			bad = append(bad, err)
			continue
		}
		for k, items := range n {
			for _, it := range items {
				all[k] = append(all[k], up.ReplaceAllString(it, "]("))
			}
		}
	}
	for _, items := range all {
		slices.SortStableFunc(items, byPart)
	}
	return all, files, errors.Join(bad...)
}

var (
	versionHead = regexp.MustCompile(`(?m)^## (.*)$`)
	goodHead    = regexp.MustCompile(`^(v\d+\.\d+\.\d+(?:-[0-9A-Za-z.]+)?) - (\d{4}-\d\d-\d\d)$`)
	goodVersion = regexp.MustCompile(`^\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?$`)
)

// part is a version of CHANGELOG.md: where it is, and its text without its
// heading.
type part struct {
	version, date string
	at            int
	text          string
}

func parts(src string) ([]part, error) {
	var out []part
	at := versionHead.FindAllStringSubmatchIndex(src, -1)
	for i, m := range at {
		head := goodHead.FindStringSubmatch(src[m[2]:m[3]])
		if head == nil {
			return nil, fmt.Errorf("%s: %q: want a version and its day, such as \"v1.2.3 - 2027-01-31\"", file, src[m[2]:m[3]])
		}
		end := len(src)
		if i+1 < len(at) {
			end = at[i+1][0]
		}
		p := part{version: head[1], date: head[2], at: m[0], text: strings.TrimSpace(src[m[1]:end]) + "\n"}
		if i > 0 && p.date > out[i-1].date {
			return nil, fmt.Errorf("%s: %s is newer than %s above it", file, p.version, out[i-1].version)
		}
		if slices.ContainsFunc(out, func(o part) bool { return o.version == p.version }) {
			return nil, fmt.Errorf("%s: %s is there twice", file, p.version)
		}
		out = append(out, p)
	}
	return out, nil
}

func check() error {
	src, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	all, err := parts(string(src))
	bad := []error{err}
	for _, p := range all {
		bad = append(bad, checkVersion(p))
	}
	_, _, err = merged()
	return errors.Join(append(bad, err)...)
}

func show(version string) (string, error) {
	src, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	all, err := parts(string(src))
	if err != nil {
		return "", err
	}
	for _, p := range all {
		if p.version == version {
			return p.text, nil
		}
	}
	return "", fmt.Errorf("%s has nothing about %s. Run make changelog VERSION=%s on main first, and commit it", file, version, strings.TrimPrefix(version, "v"))
}

func release(version string, now time.Time) error {
	if !goodVersion.MatchString(version) {
		return fmt.Errorf("%q is not a version such as 1.2.3", version)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	src := string(b)
	old, err := parts(src)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(old, func(p part) bool { return p.version == "v"+version }) {
		return fmt.Errorf("%s has v%s already", file, version)
	}
	all, files, err := merged()
	if err != nil {
		return err
	}
	var s strings.Builder
	fmt.Fprintf(&s, "## v%s - %s\n\n", version, now.UTC().Format(time.DateOnly))
	if len(files) == 0 {
		s.WriteString("No changes that you would notice.\n\n")
	}
	for _, k := range kinds {
		if len(all[k]) > 0 {
			fmt.Fprintf(&s, "### %s\n\n%s\n\n", k, strings.Join(all[k], "\n"))
		}
	}
	at := len(src)
	if len(old) > 0 {
		at = old[0].at
	}
	if err := os.WriteFile(file, []byte(strings.TrimRight(src[:at]+s.String()+src[at:], "\n")+"\n"), 0o644); err != nil {
		return err
	}
	for _, f := range files {
		if err := os.Remove(f); err != nil {
			return err
		}
	}
	return nil
}

// quiet are files people who run kigumi don't get, or that a change to
// what they do get comes with: tests, docs, CI, examples and checksums.
var quiet = regexp.MustCompile(`(^|/)(testdata|e2e|examples|tools|guides|\.github|changes)/|(^|/)docs/[^/]+\.(svg|png)$|_test\.go$|\.md$|(^|/)(go\.(mod|sum|work)|Makefile|mkdocs\.yml|\.gitignore|\.dockerignore|LICENSE|NOTICE)$|lint-floors\.txt$`)

// needsNote reports whether a commit that changes files needs a note, and
// has none.
func needsNote(message string, files []string) bool {
	if slices.Contains(strings.Split(message, "\n"), noNote) {
		return false
	}
	noted := slices.ContainsFunc(files, func(f string) bool { return f == file || path.Dir(f) == dir })
	return !noted && slices.ContainsFunc(files, func(f string) bool { return !quiet.MatchString(f) })
}

func git(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

func commits(span string) error {
	list, err := git("rev-list", "--reverse", "--no-merges", "--end-of-options", span)
	if err != nil {
		return fmt.Errorf("git can't list %s: %w", span, err)
	}
	var bad []error
	for _, c := range strings.Fields(list) {
		message, err := git("log", "-1", "--format=%B", c)
		if err != nil {
			return err
		}
		changed, err := git("diff-tree", "--root", "--no-commit-id", "--name-only", "-r", c)
		if err != nil {
			return err
		}
		if needsNote(message, strings.Split(changed, "\n")) {
			subject, _, _ := strings.Cut(message, "\n")
			bad = append(bad, fmt.Errorf("%.7s %q changes what is released and has no note.\n  Add one to %s/, or the line %q to its message", c, subject, dir, noNote))
		}
	}
	return errors.Join(bad...)
}
