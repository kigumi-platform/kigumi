package catalog

import (
	"errors"
	"strings"
)

// Globs are a Workflow trigger's include and exclude globs, of branches,
// tags or file paths (kinds/workflow.yml's globs). Every plugin that
// matches them, such as the workflows plugin's trigger evaluator, uses
// this, so a glob means the same everywhere.
type Globs struct {
	Include []string `json:"include,omitempty" yaml:"include,omitempty"`
	Exclude []string `json:"exclude,omitempty" yaml:"exclude,omitempty"`
}

// Match reports whether name matches: an include (any name, when there is
// none) and no exclude. A glob that is not valid matches nothing; Check
// finds those.
func (g Globs) Match(name string) bool {
	for _, p := range g.Exclude {
		if MatchGlob(p, name) {
			return false
		}
	}
	if len(g.Include) == 0 {
		return true
	}
	for _, p := range g.Include {
		if MatchGlob(p, name) {
			return true
		}
	}
	return false
}

// Check answers the first glob that is not valid, with why.
func (g Globs) Check() error {
	for _, p := range append(append([]string(nil), g.Include...), g.Exclude...) {
		if err := CheckGlob(p); err != nil {
			return err
		}
	}
	return nil
}

// MatchGlob reports whether name matches the glob: `*` matches any text
// within one part between `/`, `**` as a whole part any number of parts,
// none included, `?` one character other than `/`, and `[abc]`, `[a-z]` or
// `[!abc]` one character of, or not of, those. Matching is case-sensitive
// and on the whole name. A glob that is not valid matches nothing.
func MatchGlob(glob, name string) bool {
	if CheckGlob(glob) != nil {
		return false
	}
	return matchParts(strings.Split(glob, "/"), strings.Split(name, "/"))
}

// CheckGlob says what is wrong with a glob, nil when nothing.
func CheckGlob(glob string) error {
	switch {
	case glob == "":
		return errors.New("a glob is empty")
	case strings.HasPrefix(glob, "/"):
		return errors.New("glob " + glob + " starts with /: paths are relative to the repository's root")
	}
	for _, part := range strings.Split(glob, "/") {
		if strings.Contains(part, "**") && part != "**" {
			return errors.New("glob " + glob + " has ** within a part: ** must be a whole part, as in a/**/b")
		}
		for i := 0; i < len(part); i++ {
			if part[i] == '[' {
				end := classEnd(part, i)
				if end < 0 {
					return errors.New("glob " + glob + " has a [ with no ]")
				}
				i = end
			}
		}
	}
	return nil
}

func matchParts(glob, name []string) bool {
	for len(glob) > 0 {
		if glob[0] == "**" {
			for i := 0; i <= len(name); i++ {
				if matchParts(glob[1:], name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 || !matchPart(glob[0], name[0]) {
			return false
		}
		glob, name = glob[1:], name[1:]
	}
	return len(name) == 0
}

// matchPart matches one part, with no /, of a glob.
func matchPart(p, s string) bool {
	for len(p) > 0 {
		switch p[0] {
		case '*':
			for i := 0; i <= len(s); i++ {
				if matchPart(p[1:], s[i:]) {
					return true
				}
			}
			return false
		case '?':
			if len(s) == 0 {
				return false
			}
			_, n := firstRune(s)
			p, s = p[1:], s[n:]
		case '[':
			end := classEnd(p, 0)
			if len(s) == 0 {
				return false
			}
			r, n := firstRune(s)
			if !inClass(p[1:end], r) {
				return false
			}
			p, s = p[end+1:], s[n:]
		default:
			if len(s) == 0 || p[0] != s[0] {
				return false
			}
			p, s = p[1:], s[1:]
		}
	}
	return len(s) == 0
}

// classEnd is the index of the ] closing the class that opens at i, -1
// when none does. A ] first in the class, or after its !, is one of its
// characters.
func classEnd(p string, i int) int {
	j := i + 1
	if j < len(p) && p[j] == '!' {
		j++
	}
	if j < len(p) && p[j] == ']' {
		j++
	}
	if k := strings.IndexByte(p[j:], ']'); k >= 0 {
		return j + k
	}
	return -1
}

func inClass(class string, r rune) bool {
	negate := strings.HasPrefix(class, "!")
	if negate {
		class = class[1:]
	}
	rs := []rune(class)
	in := false
	for i := 0; i < len(rs); i++ {
		if i+2 < len(rs) && rs[i+1] == '-' {
			if rs[i] <= r && r <= rs[i+2] {
				in = true
			}
			i += 2
		} else if rs[i] == r {
			in = true
		}
	}
	return in != negate
}

func firstRune(s string) (rune, int) {
	for _, r := range s {
		return r, len(string(r))
	}
	return 0, 0
}
