package main

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// docCommands are the kigumi command lines a doc gives: in code blocks
// and inline code, each as its words, without the comment after it.
func docCommands(t *testing.T, doc string) [][]string {
	t.Helper()
	b, err := os.ReadFile(doc)
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	add := func(line string) {
		line, _, _ = strings.Cut(line, " #")
		if words := shellWords(strings.TrimSpace(line)); len(words) > 1 && strings.TrimPrefix(words[0], "bin/") == "kigumi" {
			out = append(out, words[1:])
		}
	}
	inBlock := false
	for line := range strings.SplitSeq(string(b), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inBlock = !inBlock
			continue
		}
		if inBlock {
			add(line)
			continue
		}
		for _, m := range regexp.MustCompile("`(kigumi [^`]+)`").FindAllStringSubmatch(line, -1) {
			add(m[1])
		}
	}
	return out
}

// shellWords splits a command line as a shell would, quotes included.
func shellWords(s string) []string {
	var words []string
	var cur strings.Builder
	quote, in := rune(0), false
	for _, r := range s {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			cur.WriteRune(r)
		case r == '\'' || r == '"':
			quote, in = r, true
		case r == ' ':
			if in {
				words, cur, in = append(words, cur.String()), strings.Builder{}, false
			}
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	if in {
		words = append(words, cur.String())
	}
	return words
}

// The commands the docs give exist, with the
// flags they use: an auditor's evidence steps must not fail on a command
// renamed since. Each is asked for its help, so none runs.
func TestDocCommands(t *testing.T) {
	sub := regexp.MustCompile(`^[a-z][a-z-]*$`)
	for _, doc := range []string{"../../docs/compliance.md", "../../docs/operations.md", "../../docs/operations/alerts.md", "../../docs/operations/audit.md", "../../docs/operations/audit-sinks.md", "../../docs/operations/backup.md", "../../docs/operations/failures.md", "../../docs/operations/monitoring.md", "../../docs/operations/privacy.md", "../../docs/cli.md", "../../docs/configuration.md", "../../docs/configuration/environment.md", "../../README.md"} {
		cmds := docCommands(t, doc)
		if len(cmds) == 0 {
			t.Fatalf("%s: no commands found", doc)
		}
		for _, args := range cmds {
			n := 0
			for n < len(args) && n < 3 && sub.MatchString(args[n]) {
				n++
			}
			var help bytes.Buffer
			if code := run(append(append([]string{}, args[:n]...), "--help"), &help, &help); code != 0 {
				t.Errorf("%s: kigumi %s: no such command (%d)", filepath.Base(doc), strings.Join(args[:n], " "), code)
				continue
			}
			for _, a := range args[n:] {
				if !strings.HasPrefix(a, "-") {
					continue
				}
				name, _, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
				if !regexp.MustCompile(`(?m)^\s+-{1,2}` + regexp.QuoteMeta(name) + `\b`).Match(help.Bytes()) {
					t.Errorf("%s: kigumi %s takes no flag %s", filepath.Base(doc), strings.Join(args[:n], " "), a)
				}
			}
		}
	}
}

// slug is the anchor a Markdown heading gets, as GitHub makes it.
func slug(heading string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(heading) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteRune('-')
		}
	}
	return b.String()
}

func anchors(t *testing.T, path string) map[string]bool {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	inBlock := false
	for line := range strings.SplitSeq(string(b), "\n") {
		if strings.HasPrefix(line, "```") {
			inBlock = !inBlock
		}
		if !inBlock && strings.HasPrefix(line, "#") {
			out[slug(strings.TrimSpace(strings.TrimLeft(line, "#")))] = true
		}
	}
	return out
}

// The compliance doc's links lead to a file and a heading that exist: it
// is evidence's map, read by auditors.
func TestComplianceLinks(t *testing.T) {
	const doc = "../../docs/compliance.md"
	b, err := os.ReadFile(doc)
	if err != nil {
		t.Fatal(err)
	}
	links := regexp.MustCompile(`\]\(([^)\s]+)\)`).FindAllStringSubmatch(string(b), -1)
	if len(links) == 0 {
		t.Fatal("no links found")
	}
	for _, m := range links {
		target := m[1]
		if strings.HasPrefix(target, "http") {
			continue
		}
		file, anchor, _ := strings.Cut(target, "#")
		path := doc
		if file != "" {
			path = filepath.Join(filepath.Dir(doc), file)
		}
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s: no such file", target)
			continue
		}
		if anchor != "" && strings.HasSuffix(path, ".md") && !anchors(t, path)[anchor] {
			t.Errorf("%s: no such heading", target)
		}
	}
}

// No doc says kigumi is compliant or certified: auditors certify
// organisations, not software (docs/compliance.md, Wording). Quoted, the
// words may be named, as that rule does.
func TestNoComplianceClaims(t *testing.T) {
	claim := regexp.MustCompile(`(?i)(^|[^"a-z-])(compliant|certified|certification[a-z]*|compliance-ready)([^"a-z]|$)`)
	root := "../.."
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".worktrees", "plans", "bin", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".md") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(b), "\n") {
			if claim.MatchString(line) {
				t.Errorf("%s:%d: say what kigumi supports, never that it is compliant or certified: %s", path, i+1, strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
