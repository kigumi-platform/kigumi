package main

import (
	"os"
	"strings"
	"testing"
)

func TestDiagrams(t *testing.T) {
	core := "classDef core " + palette["core"] + "\n"
	long := strings.Repeat("x", maxLabel+1)
	for _, tt := range []struct {
		name, src, want string
	}{
		{"good", "flowchart TB\na(\"<b>kigumi core</b><br/>" + long[1:] + "\"):::core\n" + core, ""},
		{"sideways", "flowchart LR\na --> b\n", "top to bottom"},
		{"long label", "flowchart TB\na(\"" + long + "\")\n", "characters"},
		{"long edge", "flowchart TB\na -- \"" + long + "\" --> b\n", "characters"},
		{"other colour", "flowchart TB\nclassDef core fill:#fff\n", "the colour core is"},
		{"unknown colour", "flowchart TB\nclassDef pink fill:#fff\n", "no diagram colour"},
		{"style", "flowchart TB\nstyle a fill:#fff\n", "not with style"},
		{"no classDef", "flowchart TB\na:::core\n", "no classDef"},
		{"sequence", "sequenceDiagram\nA->>B: hi<br/>there\n", ""},
		{"long message", "sequenceDiagram\nA-->>B: " + long + "\n", "characters"},
		{"long note", "sequenceDiagram\nNote over A,B: " + long + "\n", "characters"},
		{"other diagrams", "pie\n\"" + long + "\" : 3\n", ""},
	} {
		got := diagrams("Text.\n\n```mermaid\n" + tt.src + "```\n")
		switch {
		case tt.want == "" && len(got) > 0:
			t.Errorf("%s: %v, want none", tt.name, got)
		case tt.want != "" && (len(got) != 1 || !strings.Contains(got[0].text, tt.want)):
			t.Errorf("%s: %v, want one with %q", tt.name, got, tt.want)
		}
	}
	if got := diagrams("```text\nflowchart LR\n```\n"); len(got) > 0 {
		t.Errorf("not a diagram: %v", got)
	}
}

// STYLE.md is where writers copy the colours from.
func TestStyleListsPalette(t *testing.T) {
	style, err := os.ReadFile("../../docs/STYLE.md")
	if err != nil {
		t.Fatal(err)
	}
	for name, colour := range palette {
		if !strings.Contains(string(style), "\nclassDef "+name+" "+colour+"\n") {
			t.Errorf("docs/STYLE.md doesn't list: classDef %s %s", name, colour)
		}
	}
	if n := strings.Count(string(style), "\nclassDef "); n != len(palette) {
		t.Errorf("docs/STYLE.md lists %d colours, want %d", n, len(palette))
	}
}
