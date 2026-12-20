package main

import (
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// uiTextBanned are phrases that read like a machine, not a product: tools
// that "say" or "answer", hedges, and stilted "cannot be shown". Core's
// errors reach people on plugin pages, so its strings keep clear of them
// too. The same list guards kigumi-plugins (ui-shell's TestUIText).
var uiTextBanned = regexp.MustCompile(`(?i)as far as (it|any|the)|says anything|cannot be (shown|asked|drawn|told)|could not be (shown|loaded|listed|saved)|\byou may not\b|did not answer|could not answer|the newest are|that did not work|the server answered|there is nothing at|there is no such|is not allowed to view`)

// Every string in core's Go code, tests aside, keeps clear of uiTextBanned.
// Comments are left out: they are for us.
func TestUIText(t *testing.T) {
	seen := 0
	for _, root := range []string{"../../internal", "../../cmd", "../../spec"} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || filepath.Ext(p) != ".go" || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			seen++
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for _, s := range goStrings(b) {
				if m := uiTextBanned.FindString(s); m != "" {
					t.Errorf("%s: %q in %s: write it the way a product would, such as \"plugin x timed out\"", strings.TrimPrefix(p, "../../"), m, s)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if seen < 100 {
		t.Errorf("only %d Go files read", seen)
	}
}

// goStrings are the string literals in Go source, comments left out.
func goStrings(src []byte) []string {
	var s scanner.Scanner
	fset := token.NewFileSet()
	s.Init(fset.AddFile("", fset.Base(), len(src)), src, nil, 0)
	var out []string
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			return out
		}
		if tok == token.STRING {
			out = append(out, lit)
		}
	}
}

// The guard bites: each kind of phrase it is for is caught, and plain copy
// is not.
func TestUITextBanned(t *testing.T) {
	for _, s := range []string{"plugin x did not answer in time", "You may not see it.", "The audit trail cannot be shown (x).", "as far as it knows"} {
		if !uiTextBanned.MatchString(s) {
			t.Errorf("%q is not caught", s)
		}
	}
	for _, s := range []string{"plugin x timed out", "You don't have permission to read audit events."} {
		if uiTextBanned.MatchString(s) {
			t.Errorf("%q is caught", s)
		}
	}
	if got := goStrings([]byte("package x\n// \"you may not\" in a comment\nvar a = `raw` + \"b\"\n")); len(got) != 2 {
		t.Errorf("goStrings = %q", got)
	}
}
