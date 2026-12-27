// Command docslint checks Markdown files for what docs/STYLE.md asks: links
// that lead somewhere, and sentences, table cells and paragraphs short enough
// to read. Files listed in docs/lint-floors.txt may have as many long ones as
// it says and no more; -update lowers those numbers and never raises them.
// Mermaid diagrams must fit a page and use the colours of docs/STYLE.md.
// Where there is a mkdocs.yml, every page must be in its nav.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	maxSentence  = 35
	maxCell      = 50
	maxParagraph = 90
)

// counts is how many long sentences, cells and paragraphs a file has.
type counts struct{ sentences, cells, paragraphs int }

func (c counts) over(floor counts) bool {
	return c.sentences > floor.sentences || c.cells > floor.cells || c.paragraphs > floor.paragraphs
}

type problem struct {
	line int
	text string
}

func main() {
	floorsFile := flag.String("floors", "docs/lint-floors.txt", "how many long ones older files still have")
	update := flag.Bool("update", false, "lower the floors to what the files have now")
	flag.Parse()
	if !run(os.Stdout, *floorsFile, *update, flag.Args()) {
		os.Exit(1)
	}
}

// run checks files and reports whether they pass.
func run(out io.Writer, floorsFile string, update bool, files []string) bool {
	floors, err := readFloors(floorsFile)
	first := errors.Is(err, fs.ErrNotExist)
	if err != nil && !first {
		fmt.Fprintln(out, err)
		return false
	}
	ok := len(files) > 0
	if !ok {
		fmt.Fprintln(out, "docslint: no files given")
	}
	menu, err := checkNav("mkdocs.yml", files)
	if err != nil {
		fmt.Fprintln(out, err)
		return false
	}
	for _, p := range menu {
		fmt.Fprintln(out, p)
		ok = false
	}
	now := map[string]counts{}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if errors.Is(err, fs.ErrNotExist) {
			continue // deleted, not yet committed
		}
		if err != nil {
			fmt.Fprintln(out, err)
			return false
		}
		for _, p := range append(brokenLinks(f, string(src)), diagrams(string(src))...) {
			fmt.Fprintf(out, "%s:%d: %s\n", f, p.line, p.text)
			ok = false
		}
		c, long := measure(string(src))
		if c != (counts{}) {
			now[f] = c
		}
		switch floor := floors[f]; {
		case c.over(floor) && !(update && first):
			ok = false
			for _, p := range long {
				fmt.Fprintf(out, "%s:%d: %s\n", f, p.line, p.text)
			}
			if floor != (counts{}) {
				fmt.Fprintf(out, "%s: %s; it had %s. Some of those above are new.\n", f, c, floor)
			}
		case c != floor && !update:
			ok = false
			fmt.Fprintf(out, "%s: %s, down from %s. Run make docs-lint-update and commit %s.\n", f, c, floor, floorsFile)
		}
	}
	for f := range floors {
		if !update && !slices.Contains(files, f) {
			fmt.Fprintf(out, "%s: listed in %s, but there is no such file. Run make docs-lint-update.\n", f, floorsFile)
			ok = false
		}
	}
	if ok && update {
		if err := writeFloors(floorsFile, now); err != nil {
			fmt.Fprintln(out, err)
			return false
		}
	}
	if !ok {
		fmt.Fprintln(out, "docs/STYLE.md says how to write docs.")
	}
	return ok
}

func (c counts) String() string {
	return fmt.Sprintf("%d long sentences, %d long cells, %d long paragraphs", c.sentences, c.cells, c.paragraphs)
}

const floorsHead = "# Long sentences, table cells and paragraphs each file still has.\n# make docs-lint-update lowers these; nothing raises them. See docs/STYLE.md.\n"

func readFloors(file string) (map[string]counts, error) {
	src, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	floors := map[string]counts{}
	for i, l := range strings.Split(string(src), "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		var f string
		var c counts
		if _, err := fmt.Sscanf(l, "%s %d %d %d", &f, &c.sentences, &c.cells, &c.paragraphs); err != nil {
			return nil, fmt.Errorf("%s:%d: want a file and three numbers", file, i+1)
		}
		floors[f] = c
	}
	return floors, nil
}

func writeFloors(file string, now map[string]counts) error {
	var lines []string
	for f, c := range now {
		lines = append(lines, fmt.Sprintf("%s %d %d %d\n", f, c.sentences, c.cells, c.paragraphs))
	}
	slices.Sort(lines)
	return os.WriteFile(file, []byte(floorsHead+strings.Join(lines, "")), 0o644)
}

var (
	fence       = regexp.MustCompile("^\\s*(```+|~~~+)")
	listItem    = regexp.MustCompile(`^\s*([-*+]|\d+[.)])\s+`)
	code        = regexp.MustCompile("(`+)(.+?)(`+)")
	link        = regexp.MustCompile(`!?\[([^\]]*)\]\(([^)\s]*)[^)]*\)`)
	comment     = regexp.MustCompile(`<!--.*?-->`)
	sentenceEnd = regexp.MustCompile(`[.!?]["')*_]*(\s+|$)`)
	heading     = regexp.MustCompile(`^#{1,6}\s+(.*?)\s*#*$`)
	word        = regexp.MustCompile(`[\pL\pN]`)
)

// words counts the words of prose: a run of code is one, a link its text.
func words(s string) int {
	n := 0
	for _, w := range strings.Fields(s) {
		if word.MatchString(w) {
			n++
		}
	}
	return n
}

func plain(s string) string {
	s = code.ReplaceAllString(s, "code")
	s = comment.ReplaceAllString(s, "")
	return link.ReplaceAllString(s, "$1")
}

// measure counts and names a document's long sentences, cells and paragraphs.
func measure(src string) (counts, []problem) {
	var c counts
	var long []problem
	add := func(line int, kind string, n, limit int, text string) {
		start := strings.Join(strings.Fields(text), " ")
		if r := []rune(start); len(r) > 60 {
			start = string(r[:60]) + "..."
		}
		long = append(long, problem{line, fmt.Sprintf("%s of %d words, at most %d: %s", kind, n, limit, start)})
	}
	sentences := func(line int, text string) {
		for _, s := range splitSentences(text) {
			if n := words(s); n > maxSentence {
				c.sentences++
				add(line, "sentence", n, maxSentence, s)
			}
		}
	}
	var para []string
	from := 0
	flush := func() {
		text := plain(strings.Join(para, " "))
		if n := words(text); n > maxParagraph {
			c.paragraphs++
			add(from, "paragraph", n, maxParagraph, text)
		}
		sentences(from, text)
		para = nil
	}
	for i, l := range proseLines(src) {
		trimmed := strings.TrimSpace(l)
		switch {
		case trimmed == "" || heading.MatchString(l):
			flush()
		case strings.HasPrefix(trimmed, "|"):
			flush()
			for _, cell := range strings.Split(strings.ReplaceAll(plain(trimmed), `\|`, "/"), "|") {
				if n := words(cell); n > maxCell {
					c.cells++
					add(i+1, "table cell", n, maxCell, cell)
				}
				sentences(i+1, cell)
			}
		default:
			if listItem.MatchString(l) {
				flush()
				l = listItem.ReplaceAllString(l, "")
			}
			if para == nil {
				from = i + 1
			}
			para = append(para, strings.TrimSpace(l))
		}
	}
	flush()
	return c, long
}

func splitSentences(text string) []string {
	var out []string
	last := 0
	for _, m := range sentenceEnd.FindAllStringIndex(text, -1) {
		out = append(out, text[last:m[1]])
		last = m[1]
	}
	return append(out, text[last:])
}

// proseLines is the document's lines with those of code blocks blank.
func proseLines(src string) []string {
	lines := strings.Split(src, "\n")
	open := ""
	for i, l := range lines {
		m := fence.FindStringSubmatch(l)
		switch {
		case open == "" && m != nil:
			open = m[1]
			lines[i] = ""
		case open != "":
			if m != nil && strings.HasPrefix(m[1], open) && strings.TrimSpace(l) == m[1] {
				open = ""
			}
			lines[i] = ""
		}
	}
	return lines
}

// brokenLinks names the links of file, whose content is src, to files and
// headings that do not exist. Links out of the repository are not checked.
func brokenLinks(file, src string) []problem {
	var out []problem
	for i, l := range proseLines(src) {
		for _, m := range link.FindAllStringSubmatch(code.ReplaceAllString(l, "code"), -1) {
			target, anchor, _ := strings.Cut(m[2], "#")
			if strings.Contains(m[2], ":") || strings.HasPrefix(target, "/") {
				continue
			}
			to := file
			if target != "" {
				to = path.Join(path.Dir(filepath.ToSlash(file)), target)
			}
			if strings.HasPrefix(to, "../") {
				continue
			}
			if _, err := os.Stat(to); err != nil {
				out = append(out, problem{i + 1, "no such file: " + m[2]})
				continue
			}
			if anchor == "" || path.Ext(to) != ".md" {
				continue
			}
			doc, err := os.ReadFile(to)
			if err != nil || !slices.Contains(anchors(string(doc)), anchor) {
				out = append(out, problem{i + 1, "no such heading: " + m[2]})
			}
		}
	}
	return out
}

var notSlug = regexp.MustCompile(`[^\pL\pN _-]`)

// anchors is the ids GitHub gives a document's headings.
func anchors(src string) []string {
	var out []string
	seen := map[string]int{}
	for _, l := range proseLines(src) {
		m := heading.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		text := link.ReplaceAllString(m[1], "$1")
		id := strings.ReplaceAll(notSlug.ReplaceAllString(strings.ToLower(text), ""), " ", "-")
		n := seen[id]
		seen[id]++
		if n > 0 {
			id = fmt.Sprintf("%s-%d", id, n)
		}
		out = append(out, id)
	}
	return out
}
