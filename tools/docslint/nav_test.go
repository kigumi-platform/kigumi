package main

import (
	"os"
	"slices"
	"testing"
)

func TestCheckNav(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, f := range []string{"README.md", "a.md", "lost.md", "AGENTS.md"} {
		if err := os.WriteFile(f, []byte("# x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll("demo/x", 0o755)
	os.WriteFile("demo/x/y.md", nil, 0o644)
	files := []string{"README.md", "a.md", "lost.md", "AGENTS.md", "demo/x/y.md", "deleted.md"}
	if got, err := checkNav("mkdocs.yml", files); got != nil || err != nil {
		t.Errorf("without a mkdocs.yml: %v %v", got, err)
	}
	os.WriteFile("mkdocs.yml", []byte(`not_in_nav: |
  AGENTS.md
  demo/**
nav:
  - README.md
  - Section:
      - A: a.md
      - Again: a.md
      - Gone: gone.md
      - Site: https://example.com/x
`), 0o644)
	want := []string{
		"mkdocs.yml: a.md is in the nav twice",
		"mkdocs.yml: gone.md is in the nav, but there is no such page",
		"lost.md: not in the nav of mkdocs.yml, so readers of the docs site don't find it",
	}
	if got, err := checkNav("mkdocs.yml", files); err != nil || !slices.Equal(got, want) {
		t.Errorf("got %q %v, want %q", got, err, want)
	}
}

// A page moved in the nav moves in the pages that introduce it too.
func TestCheckSections(t *testing.T) {
	t.Chdir(t.TempDir())
	files := map[string]string{
		"README.md":   "# x\n\n## Plugins\n\n### Access\n\n[a](a/README.md)\n\n#### More\n\n[b](b.md)\n\n### Other\n\n[c](c.md)\n",
		"a/README.md": "# a\n\n[one](one.md#part) and [deep](deep.md)\n",
		"a/one.md":    "", "a/two.md": "", "a/deep.md": "", "b.md": "", "c.md": "",
		"mkdocs.yml": `nav:
  - Overview: README.md
  - Access:
      - a:
          - Overview: a/README.md
          - One: a/one.md
          - Two: a/two.md
          - Group:
              - Deep: a/deep.md
      - b: b.md
      - c: c.md
  - No such heading:
      - Site: https://example.com/x
`,
	}
	os.Mkdir("a", 0o755)
	var pages []string
	for f, src := range files {
		if err := os.WriteFile(f, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		if f != "mkdocs.yml" {
			pages = append(pages, f)
		}
	}
	want := []string{
		"mkdocs.yml: a/two.md is under a in the nav, but a/README.md doesn't link it",
		"mkdocs.yml: c.md is under Access in the nav, but README.md doesn't link it under Access",
	}
	if got, err := checkNav("mkdocs.yml", pages); err != nil || !slices.Equal(got, want) {
		t.Errorf("got %q %v, want %q", got, err, want)
	}
}
