package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestTroubleshootingErrors holds the errors docs/troubleshooting.md explains
// to those kigumi gives: a reader searches the page for what they see.
func TestTroubleshootingErrors(t *testing.T) {
	b, err := os.ReadFile("../../docs/troubleshooting.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(b), "\n## kigumi doesn't start\n")
	section, _, _ = strings.Cut(section, "\n## ")
	var source strings.Builder
	for _, dir := range []string{".", "../../internal"} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			b, err := os.ReadFile(path)
			source.Write(b)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// Not kigumi's own: the operating system's, and the schema library's.
	others := []string{"no such file or directory", "address already in use", "additional properties 'titel' not allowed"}
	varies := regexp.MustCompile(`"[^"]*"|\bNAME\b`)
	rows := regexp.MustCompile("(?m)^\\| `([^`]+)`").FindAllStringSubmatch(section, -1)
	if len(rows) < 5 {
		t.Fatalf("found %d errors in the page's table", len(rows))
	}
	for _, row := range rows {
		if slices.Contains(others, row[1]) {
			continue
		}
		for _, part := range varies.Split(row[1], -1) {
			if part = strings.TrimSpace(part); part != "" && !strings.Contains(source.String(), part) {
				t.Errorf("the page explains %q, but kigumi has no error with %q", row[1], part)
			}
		}
	}
}
