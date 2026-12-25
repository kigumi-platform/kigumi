package server

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestMetricsDocumented keeps docs/operations/metrics.md's tables and core's
// metrics the same: every metric core's code names has a row, and every row
// names one core has.
func TestMetricsDocumented(t *testing.T) {
	root := filepath.Join("..", "..")
	named := regexp.MustCompile(`(?:Name:\s*|NewDesc\()"(kigumi_[a-z_]+)"`)
	var inCode []string
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		b, err := os.ReadFile(p)
		for _, m := range named.FindAllStringSubmatch(string(b), -1) {
			inCode = append(inCode, m[1])
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(inCode) < 10 {
		t.Fatalf("found only %v in core's code", inCode)
	}
	doc, err := os.ReadFile(filepath.Join(root, "docs", "operations", "metrics.md"))
	if err != nil {
		t.Fatal(err)
	}
	var inDoc []string
	for _, m := range regexp.MustCompile("(?m)^\\| `(kigumi_[a-z_]+)` \\|").FindAllStringSubmatch(string(doc), -1) {
		inDoc = append(inDoc, m[1])
	}
	for _, m := range inCode {
		if !slices.Contains(inDoc, m) {
			t.Errorf("docs/operations/metrics.md has no row for %s", m)
		}
	}
	for _, m := range inDoc {
		if !slices.Contains(inCode, m) {
			t.Errorf("docs/operations/metrics.md lists %s, which core does not have", m)
		}
	}
}
