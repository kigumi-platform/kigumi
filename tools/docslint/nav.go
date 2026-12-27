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
	missing, err := checkSections(&m.Nav)
	if err != nil {
		return nil, err
	}
	for _, l := range missing {
		out = append(out, file+": "+l)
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

// section is a group of the nav, or one page.
type section struct {
	title, page string
	in          []section
}

func sections(n *yaml.Node) []section {
	var out []section
	for _, item := range n.Content {
		if item.Kind != yaml.MappingNode || len(item.Content) < 2 {
			continue
		}
		s := section{title: item.Content[0].Value}
		if v := item.Content[1]; v.Kind == yaml.SequenceNode {
			s.in = sections(v)
		} else {
			s.page = path.Clean(v.Value)
		}
		out = append(out, s)
	}
	return out
}

// overview is the page that introduces a group, if it has one.
func overview(group []section) string {
	if len(group) > 0 && group[0].title == "Overview" {
		return group[0].page
	}
	return ""
}

// entries is the pages an overview of group links: a group in it stands by
// its own overview, or else by its pages.
func entries(group []section) []string {
	var out []string
	for _, s := range group {
		switch o := overview(s.in); {
		case s.page != "":
			out = append(out, s.page)
		case o != "":
			out = append(out, o)
		default:
			out = append(out, entries(s.in)...)
		}
	}
	return out
}

// checkSections compares the nav with the pages that introduce it, so both
// sort pages the same way: a group's overview links all its pages, and where
// the first page of all has a heading named like a group, that part does.
func checkSections(nav *yaml.Node) ([]string, error) {
	top := sections(nav)
	var out []string
	check := func(title, page, heading string, want []string) error {
		src, err := os.ReadFile(page)
		if errors.Is(err, fs.ErrNotExist) {
			return nil // named already
		}
		if err != nil {
			return err
		}
		linked, found := linksUnder(page, string(src), heading)
		if !found {
			return nil
		}
		for _, w := range want {
			if w != page && !slices.Contains(linked, w) {
				where := page
				if heading != "" {
					where += " doesn't link it under " + heading
				} else {
					where += " doesn't link it"
				}
				out = append(out, fmt.Sprintf("%s is under %s in the nav, but %s", w, title, where))
			}
		}
		return nil
	}
	var walk func(group []section) error
	walk = func(group []section) error {
		for _, s := range group {
			if o := overview(s.in); o != "" {
				if err := check(s.title, o, "", entries(s.in)); err != nil {
					return err
				}
			}
			if err := walk(s.in); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(top); err != nil {
		return nil, err
	}
	if first := overview(top); first != "" {
		for _, s := range top {
			if s.in != nil {
				if err := check(s.title, first, s.title, entries(s.in)); err != nil {
					return nil, err
				}
			}
		}
	}
	return out, nil
}

// linksUnder is the files page links under the heading, up to the next one
// as high, or anywhere when heading is empty; and whether it has the heading.
func linksUnder(page, src, name string) ([]string, bool) {
	var out []string
	level := 0
	for _, l := range proseLines(src) {
		if m := heading.FindStringSubmatch(l); m != nil && name != "" {
			switch n := strings.IndexByte(l, ' '); {
			case level == 0 && m[1] == name:
				level = n
			case level > 0 && n <= level:
				return out, true
			}
		}
		if name != "" && level == 0 {
			continue
		}
		for _, m := range link.FindAllStringSubmatch(l, -1) {
			target, _, _ := strings.Cut(m[2], "#")
			if target != "" && !strings.Contains(target, ":") {
				out = append(out, path.Join(path.Dir(page), target))
			}
		}
	}
	return out, name == "" || level > 0
}
