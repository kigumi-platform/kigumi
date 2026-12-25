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
