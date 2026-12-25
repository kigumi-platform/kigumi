package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func long(n int) string { return strings.TrimSpace(strings.Repeat("word ", n)) }

func TestMeasure(t *testing.T) {
	short := "Fine words here. "
	for _, tt := range []struct {
		name, src string
		want      counts
	}{
		{"short", "# Title\n\nA short one. Another.\n", counts{}},
		{"at the limit", long(maxSentence) + ".\n", counts{}},
		{"sentence", long(maxSentence+1) + ".\n", counts{sentences: 1}},
		{"sentence over lines", long(20) + "\n" + long(20) + ".\n", counts{sentences: 1}},
		{"two sentences", long(20) + ". " + long(20) + ".\n", counts{}},
		{"bold sentence end", "**" + long(20) + ".** " + long(20) + ".\n", counts{}},
		{"list items apart", "- " + long(20) + "\n- " + long(20) + "\n", counts{}},
		{"paragraph", strings.Repeat(short, 31) + "\n", counts{paragraphs: 1}},
		{"cell", "| a | " + strings.Repeat(short, 17) + " |\n|---|---|\n", counts{cells: 1}},
		{"code is a word", "Use `" + long(60) + "` here.\n", counts{}},
		{"a pipe in code", "| `a|b` | " + long(5) + " |\n", counts{}},
		{"code block", "```sh\n" + long(60) + "\n```\n", counts{}},
		{"after a code block", "```sh\nx\n```\n" + long(60) + "\n", counts{sentences: 1}},
	} {
		if got, _ := measure(tt.src); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestLinks(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("b.md", []byte("# Say `hi`, now\n\n## Twice\n\n## Twice\n\n```\n# not a heading\n```\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for l, broken := range map[string]bool{
		"b.md": false, "b.md#say-hi-now": false, "b.md#twice-1": false, "#here": false,
		"https://example.com/x": false, "../elsewhere.md": false,
		"c.md": true, "b.md#twice-2": true, "b.md#not-a-heading": true, "#there": true,
	} {
		src := "# Here\n\nSee [it](" + l + ").\n"
		if err := os.WriteFile("a.md", []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := len(brokenLinks("a.md", src)) > 0; got != broken {
			t.Errorf("%s: broken %v, want %v", l, got, broken)
		}
	}
}

// The floors only go down: more long ones fail, with -update too, and fewer
// must be written down.
func TestFloors(t *testing.T) {
	t.Chdir(t.TempDir())
	write := func(n int) {
		t.Helper()
		if err := os.WriteFile("a.md", []byte(strings.Repeat(long(40)+".\n\n", n)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	step := func(what string, update, want bool) {
		t.Helper()
		var out bytes.Buffer
		if got := run(&out, "floors.txt", update, []string{"a.md"}); got != want {
			t.Fatalf("%s: passes %v, want %v\n%s", what, got, want, &out)
		}
	}
	write(2)
	step("no floors", false, false)
	step("first floors", true, true)
	step("as many", false, true)
	write(3)
	step("more", false, false)
	step("more, with -update", true, false)
	write(1)
	step("fewer, not written down", false, false)
	step("fewer, with -update", true, true)
	step("fewer, written down", false, true)
	write(2)
	step("back up", false, false)
	write(0)
	step("none, with -update", true, true)
	step("none", false, true)
}
