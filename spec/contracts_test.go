package spec_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec"
)

const contractsPage = "../docs/plugins/contracts.md"

var areaTitles = map[string]string{
	"access":        "Sign-in and access",
	"catalog":       "Catalog",
	"delivery":      "Workflows and delivery",
	"secrets":       "Secrets",
	"docs":          "Docs",
	"notifications": "Notifications and calendar",
	"ui":            "User interface",
	"audit":         "Audit",
}

// TestContractsPage checks that docs/plugins/contracts.md is what the
// contracts say, so a contract is not added or changed without it.
// go test -run TestContractsPage -update writes it.
func TestContractsPage(t *testing.T) {
	var b strings.Builder
	b.WriteString("<!-- Made from spec/capabilities by `go test -run TestContractsPage -update` in spec/. Edit those, not this file. -->\n\n" +
		"# Contracts\n\n" +
		"Every capability a plugin can provide or call. Each name links to its contract, with every operation and field.\n\n" +
		"- **Providers** is how many plugins can provide it at once. With `many`, callers [name the one they want](capabilities.md#many-providers).\n" +
		"- **Pages** says whether a page in the browser can call it, or only plugins and core.\n\n" +
		"[Calling capabilities](capabilities.md) and [Providing capabilities](providing.md) explain how to use them.\n")
	contracts := spec.Contracts()
	for _, area := range spec.Areas {
		if areaTitles[area] == "" {
			t.Errorf("areaTitles has no %s", area)
		}
		fmt.Fprintf(&b, "\n## %s\n\n| Contract | What it is for | Providers | Pages |\n|---|---|---|---|\n", areaTitles[area])
		for _, c := range contracts {
			if c.Area != area {
				continue
			}
			providers, pages, summary := "One", "No", c.Summary
			if c.Many {
				providers = "Many"
			}
			if c.Browser {
				pages = "Yes"
			}
			if len(c.Callers) > 0 {
				summary += ". Only a provider of `" + strings.Join(c.Callers, "` or `") + "` can call it"
			}
			fmt.Fprintf(&b, "| [`%s`](../../spec/capabilities/%s/openapi.yml) | %s | %s | %s |\n", c.Name, c.Name, summary, providers, pages)
		}
	}
	for _, c := range contracts {
		if !slices.Contains(spec.Areas, c.Area) {
			t.Errorf("%s: x-kigumi-area is %q, want one of %v", c.Name, c.Area, spec.Areas)
		}
		if c.Summary == "" || len(c.Summary) > 60 || strings.HasSuffix(c.Summary, ".") {
			t.Errorf("%s: info.summary is %q, want a few words with no full stop", c.Name, c.Summary)
		}
	}
	if *updateAudit {
		if err := os.WriteFile(contractsPage, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if old, err := os.ReadFile(contractsPage); err != nil || string(old) != b.String() {
		t.Errorf("%s is not what the contracts say: run go test -run TestContractsPage -update in spec/ (%v)", contractsPage, err)
	}
}

// Every contract a diagram of the docs names exists. The plugins'
// repository checks who provides and calls it.
func TestDiagramsNameContracts(t *testing.T) {
	var names []string
	for _, c := range spec.Contracts() {
		names = append(names, c.Name)
	}
	docs, _ := filepath.Glob("../docs/*.md")
	more, _ := filepath.Glob("../docs/*/*.md")
	docs = append(append(docs, more...), "../README.md")
	diagram := regexp.MustCompile("(?s)```mermaid\n.*?\n```")
	contract := regexp.MustCompile(`[a-z][a-z0-9-]*\.v[0-9]+\b`)
	found := 0
	for _, d := range docs {
		src, err := os.ReadFile(d)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range diagram.FindAllString(string(src), -1) {
			// A long name is broken after a hyphen: catalog-<br/>source.v1.
			for _, c := range contract.FindAllString(strings.ReplaceAll(m, "-<br/>", "-"), -1) {
				if c == "x.v1" { // stands for any
					continue
				}
				found++
				if !slices.Contains(names, c) {
					t.Errorf("a diagram in %s names %s, which has no contract", d, c)
				}
			}
		}
	}
	if found == 0 {
		t.Error("found no contract in the docs' diagrams")
	}
}
