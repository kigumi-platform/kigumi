package main

import (
	"bytes"
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestAliases: commands are in the singular, and each alias stands for one
// there is, hides none, and is in the help and the docs.
func TestAliases(t *testing.T) {
	b, err := os.ReadFile("../../docs/cli.md")
	if err != nil {
		t.Fatal(err)
	}
	command := func(name string) bool {
		return regexp.MustCompile(`(?m)^  ` + regexp.QuoteMeta(name) + `\s`).MatchString(usage())
	}
	for _, m := range regexp.MustCompile(`(?m)^  ([a-z-]+) `).FindAllStringSubmatch(usage(), -1) {
		if name := m[1]; strings.HasSuffix(name, "s") && name != "status" {
			t.Errorf("the command %s is in the plural: name it in the singular, and add the plural to aliases", name)
		}
	}
	for alias, full := range aliases {
		if !command(full) || command(alias) {
			t.Errorf("%s stands for %s: the help has to list the second, and not the first", alias, full)
		}
		for _, args := range [][]string{{alias, "--help"}, {"help", alias}} {
			var got, want, errs bytes.Buffer
			code := run(args, &got, &errs)
			run([]string{full, "--help"}, &want, &errs)
			if code != 0 || got.Len() == 0 || got.String() != want.String() {
				t.Errorf("kigumi %s isn't the help of %s: exit %d", strings.Join(args, " "), full, code)
			}
		}
		if row := "| `" + full + "` |"; !regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(row) + ".*`" + alias + "`").Match(b) {
			t.Errorf("docs/cli.md does not have %s for %s", alias, full)
		}
		if len(alias) <= 3 && !strings.Contains(usage(), alias+" ("+full+")") {
			t.Errorf("the help does not have the short form %s (%s)", alias, full)
		}
	}
}
