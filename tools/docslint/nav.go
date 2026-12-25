package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// menu is the part of mkdocs.yml the check reads.
type menu struct {
	NotInNav string    `yaml:"not_in_nav"`
	Nav      yaml.Node `yaml:"nav"`
}

// checkNav compares mkdocs.yml's nav, the menu readers find pages by, with
// files: a page that isn't in it, and one that is in it but gone. Files its
// not_in_nav names, or folders as dir/**, are left out on purpose. Without a
// mkdocs.yml there is nothing to check.
func checkNav(file string, files []string) ([]string, error) {
	src, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m menu
	if err := yaml.Unmarshal(src, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	var listed []string
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		switch n.Kind {
		case yaml.ScalarNode:
			listed = append(listed, path.Clean(n.Value))
		case yaml.MappingNode:
			for i := 1; i < len(n.Content); i += 2 {
				walk(n.Content[i])
			}
		case yaml.SequenceNode:
			for _, c := range n.Content {
				walk(c)
			}
		}
	}
	walk(&m.Nav)
	var out []string
	for i, p := range listed {
		if strings.Contains(p, ":/") {
			continue // another site
		}
		if _, err := os.Stat(p); err != nil {
			out = append(out, fmt.Sprintf("%s: %s is in the nav, but there is no such page", file, p))
		}
		if slices.Contains(listed[:i], p) {
			out = append(out, fmt.Sprintf("%s: %s is in the nav twice", file, p))
		}
	}
	left := strings.Fields(m.NotInNav)
	for _, f := range files {
		if _, err := os.Stat(f); err != nil || slices.Contains(listed, f) {
			continue
		}
		if !slices.ContainsFunc(left, func(l string) bool {
			dir, all := strings.CutSuffix(l, "**")
			return l == f || all && strings.HasPrefix(f, dir)
		}) {
			out = append(out, fmt.Sprintf("%s: not in the nav of %s, so readers of the docs site don't find it", f, file))
		}
	}
	return out, nil
}
