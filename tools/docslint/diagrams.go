package main

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// maxLabel is how many characters a line in a diagram may have, so that the
// diagram fits a page.
const maxLabel = 42

// palette is the diagram colours, by class. docs/STYLE.md lists them too.
var palette = map[string]string{
	"user":     "fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px",
	"core":     "fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px",
	"signin":   "fill:#db27771f,stroke:#db2777,stroke-width:1.5px",
	"platform": "fill:#d977061f,stroke:#d97706,stroke-width:1.5px",
	"plugin":   "fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px",
	"workflow": "fill:#16a34a1f,stroke:#16a34a,stroke-width:1.5px",
	"docs":     "fill:#0d94881f,stroke:#0d9488,stroke-width:1.5px",
	"data":     "fill:#64748b1f,stroke:#64748b,stroke-width:1.5px",
	"ext":      "fill:#64748b14,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3",
	"ok":       "fill:#16a34a2e,stroke:#16a34a,stroke-width:1.5px",
	"warn":     "fill:#d977062e,stroke:#d97706,stroke-width:1.5px",
	"bad":      "fill:#dc26262e,stroke:#dc2626,stroke-width:1.5px",
}

var (
	mermaidStart = regexp.MustCompile("^\\s*```+\\s*mermaid\\s*$")
	classDef     = regexp.MustCompile(`^classDef\s+(\S+)\s+(.*)$`)
	classUse     = regexp.MustCompile(`:::([\w-]+)`)
	quoted       = regexp.MustCompile(`"([^"]*)"`)
	message      = regexp.MustCompile(`^(?:Note [^:]*|[\w-]+\s*<?<?--?(?:>>?|x|\))\s*[+-]?[\w-]+)\s*:\s*(.*)$`)
	lineBreak    = regexp.MustCompile(`<br\s*/?>`)
	tag          = regexp.MustCompile(`</?\w+>`)
)

// diagrams names what is wrong with a document's Mermaid flowcharts and
// sequence diagrams: long lines, sideways flowcharts and other colours.
func diagrams(src string) []problem {
	var out []problem
	add := func(line int, format string, args ...any) {
		out = append(out, problem{line + 1, fmt.Sprintf(format, args...)})
	}
	lines := strings.Split(src, "\n")
	for i := 0; i < len(lines); i++ {
		if !mermaidStart.MatchString(lines[i]) {
			continue
		}
		kind := ""
		defined := map[string]bool{}
		used := map[string]int{}
		for i++; i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "```"); i++ {
			l := strings.TrimSpace(lines[i])
			if l == "" || strings.HasPrefix(l, "%%") {
				continue
			}
			if kind == "" {
				kind = strings.Fields(l)[0]
				if (kind == "flowchart" || kind == "graph") && !strings.HasSuffix(l, " TB") && !strings.HasSuffix(l, " TD") {
					add(i, "a flowchart goes from top to bottom: flowchart TB")
				}
				continue
			}
			var labels []string
			switch kind {
			case "flowchart", "graph":
				if m := classDef.FindStringSubmatch(l); m != nil {
					defined[m[1]] = true
					if want, ok := palette[m[1]]; !ok {
						add(i, "no diagram colour is called %s", m[1])
					} else if m[2] != want {
						add(i, "the colour %s is: classDef %s %s", m[1], m[1], want)
					}
					continue
				}
				if f := strings.Fields(l)[0]; f == "style" || f == "linkStyle" {
					add(i, "colour a box with a class, not with %s", f)
				}
				for _, m := range classUse.FindAllStringSubmatch(l, -1) {
					if _, ok := used[m[1]]; !ok {
						used[m[1]] = i
					}
				}
				for _, m := range quoted.FindAllStringSubmatch(l, -1) {
					labels = append(labels, m[1])
				}
			case "sequenceDiagram":
				if m := message.FindStringSubmatch(l); m != nil {
					labels = append(labels, m[1])
				}
			}
			for _, label := range labels {
				for _, part := range lineBreak.Split(label, -1) {
					part = tag.ReplaceAllString(part, "")
					if n := utf8.RuneCountInString(part); n > maxLabel {
						add(i, "diagram line of %d characters, at most %d: %s", n, maxLabel, part)
					}
				}
			}
		}
		for class, line := range used {
			if !defined[class] {
				add(line, "class %s has no classDef in this diagram", class)
			}
		}
	}
	return out
}
