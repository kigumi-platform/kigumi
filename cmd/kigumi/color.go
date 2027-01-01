package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"unicode/utf8"
)

// screen is a command's stdout or stderr, which knows whether to use color.
// Both of a run share their mode, which parse sets from --color.
type screen struct {
	io.Writer
	mode *string
}

// colorModes are what --color can be.
var colorModes = []string{"auto", "always", "never"}

// screens are stdout and stderr for a command. Until it has read --color,
// they are as without it.
func screens(stdout, stderr io.Writer) (io.Writer, io.Writer) {
	mode := new(colorModes[0])
	return &screen{stdout, mode}, &screen{stderr, mode}
}

// bare is w without what screen does, for a program that is given it, so
// that it writes to the terminal itself.
func bare(w io.Writer) io.Writer {
	if s, ok := w.(*screen); ok {
		return s.Writer
	}
	return w
}

// colors says whether to use color on w. By itself it is only for a
// terminal, and never with NO_COLOR (no-color.org).
func colors(w io.Writer) bool {
	s, ok := w.(*screen)
	if !ok || *s.mode == "never" {
		return false
	}
	if *s.mode == "always" {
		return true
	}
	f, ok := s.Writer.(*os.File)
	if !ok || os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// tone is how text looks: the terminal's own colors, so its theme decides
// what they are.
type tone string

const (
	noTone tone = ""
	strong tone = "1"
	bad    tone = "31"
	good   tone = "32"
	warn   tone = "33"
)

const toneEnd = "\x1b[0m"

// paint is text in t on w, or as it is where there is no color.
func paint(w io.Writer, t tone, text string) string {
	if t == noTone || text == "" || !colors(w) {
		return text
	}
	return "\x1b[" + string(t) + "m" + text + toneEnd
}

// Write makes the "error:" or "warning:" a message starts with stand out.
func (s *screen) Write(b []byte) (int, error) {
	for word, t := range map[string]tone{"error:": bad, "warning:": warn} {
		if rest, ok := bytes.CutPrefix(b, []byte(word)); ok && colors(s) {
			if _, err := io.WriteString(s.Writer, paint(s, t, word)+string(rest)); err != nil {
				return 0, err
			}
			return len(b), nil
		}
	}
	return s.Writer.Write(b)
}

// stateTones are the words for states that commands print. One that isn't
// here has no color: its meaning isn't known, or it is neither good nor bad.
var stateTones = map[string]tone{
	// plugins, replicas and core
	"ready": good, "healthy": good, "starting": warn, "waiting": warn, "degraded": warn, "half-open": warn,
	"not ready": bad, "unhealthy": bad, "unreachable": bad, "stopped": bad, "open": bad,
	// plugins' records
	"current": good, "migrated": good, "exported": good, "imported": good, "copied": good, "pending": warn, "skipped": warn, "failed": bad,
	// checks of scorecards
	"PASSES": good, "UPCOMING": warn, "UNKNOWN": warn, "FAILS": bad,
	// end of life
	"Supported": good, "Security fixes only": warn, "Ends soon": warn, "Out of support": bad,
	// security problems
	"No problems": good, "Plan": noTone, "Later": noTone, "Not scanned": warn, "Fix soon": warn, "Fix now": bad,
	// the audit trail
	"success": good, "signed": good, "failure": bad, "denied": bad,
	// checks of catalog files
	"warning": warn, "error": bad,
	// triggers and approvals
	"WAITING": warn, "STARTED": good, "SKIPPED": noTone, "FAILED": bad,
}

// stateText is a state's word in its color.
func stateText(w io.Writer, word string) string { return paint(w, stateTones[word], word) }

// table prints rows in columns, like text/tabwriter, which counts what
// colors a cell as part of its width. Write it lines with a tab after every
// cell but the last, then Flush.
type table struct {
	w    io.Writer
	text strings.Builder
}

func newTable(w io.Writer) *table { return &table{w: w} }

func (t *table) Write(b []byte) (int, error) { return t.text.Write(b) }

// head writes the names of the columns, as a row.
func (t *table) head(row string) {
	cells := strings.Split(row, "\t")
	for i, c := range cells {
		name := strings.TrimLeft(c, " ")
		cells[i] = c[:len(c)-len(name)] + paint(t.w, strong, name)
	}
	fmt.Fprintln(t, strings.Join(cells, "\t"))
}

// width is how many letters of cell are seen.
func width(cell string) int {
	n := utf8.RuneCountInString(cell)
	for rest := cell; ; {
		_, after, ok := strings.Cut(rest, "\x1b[")
		code, text, end := strings.Cut(after, "m")
		if !ok || !end {
			return n
		}
		n -= len("\x1b[") + len(code) + len("m")
		rest = text
	}
}

// Flush prints the rows written since the last one.
func (t *table) Flush() {
	var rows [][]string
	for l := range strings.Lines(t.text.String()) {
		rows = append(rows, strings.Split(strings.TrimSuffix(l, "\n"), "\t"))
	}
	t.text.Reset()
	var widths []int
	for _, r := range rows {
		widths = slices.Grow(widths, len(r))
		for i, c := range r[:len(r)-1] {
			if i == len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], width(c)+2)
		}
	}
	var out strings.Builder
	for _, r := range rows {
		for i, c := range r[:len(r)-1] {
			out.WriteString(c + strings.Repeat(" ", widths[i]-width(c)))
		}
		out.WriteString(r[len(r)-1] + "\n")
	}
	io.WriteString(t.w, out.String())
}
