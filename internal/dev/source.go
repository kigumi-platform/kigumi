package dev

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi/internal/config"
)

// source is where a program of kigumi.yml is built from. Plugins with the
// same program, such as two auth-oidc, share it.
type source struct {
	run     string
	plugins []string
	dir     string   // where build runs
	build   []string // nil when there is nothing to build: the plugins are only restarted
	pkg     string   // the folder of its Go main package, "" without one
	tree    bool     // plugins[].dev names dir: all of it is the source
}

// noSource is why a plugin is not watched.
var (
	errScript   = errors.New("it is a script")
	errNoSource = errors.New("there is no source next to its program")
)

// find is where ref's program is built from: as plugins[].dev says, else by
// the layouts people use, for a program bin/<name> or <name> in a folder:
// the source is in that folder, in <name> or in cmd/<name>.
func find(ref config.PluginRef) (*source, error) {
	name := filepath.Base(ref.Run)
	s := &source{run: ref.Run, plugins: []string{ref.Name}}
	if d := ref.Dev; d != nil {
		if !isDir(d.Dir) {
			return nil, errors.New("plugins[].dev.dir is not a folder: " + d.Dir)
		}
		s.dir, s.tree = d.Dir, true
		for _, p := range []string{d.Dir, filepath.Join(d.Dir, "cmd", name)} {
			if s.pkg == "" && isMain(p) {
				s.pkg = p
			}
		}
		switch {
		case d.Build != "":
			s.build = []string{"sh", "-c", d.Build}
		case makesBuild(d.Dir, ""):
			s.build = []string{"make", "build"}
		case s.pkg != "":
			s.build = []string{"go", "build", "-o", s.run, s.pkg}
		}
		return s, nil
	}
	// A script is its own source, and a build must never overwrite it.
	if isScript(ref.Run) {
		return nil, errScript
	}
	top := filepath.Dir(ref.Run)
	if filepath.Base(top) == "bin" {
		top = filepath.Dir(top)
	}
	own, cmd := filepath.Join(top, name), filepath.Join(top, "cmd", name)
	// top may hold several programs: it is this one's only when it is named
	// after it, or its Makefile names it.
	named := filepath.Base(top) == name || moduleName(top) == name
	for _, p := range []string{own, cmd, top} {
		if (p != top || named) && isMain(p) {
			s.pkg = p
			break
		}
	}
	switch {
	case makesBuild(own, ""):
		s.dir, s.build = own, []string{"make", "build"}
	case makesBuild(top, "bin/"+name) || named && makesBuild(top, ""):
		s.dir, s.build = top, []string{"make", "build"}
	case s.pkg != "":
		s.dir, s.build = s.pkg, []string{"go", "build", "-o", s.run, "."}
	default:
		return nil, errNoSource
	}
	s.tree = s.pkg == ""
	return s, nil
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func isScript(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	var head [2]byte
	_, err = io.ReadFull(f, head[:])
	return err == nil && string(head[:]) == "#!"
}

// isMain reports whether dir holds a Go command.
func isMain(dir string) bool {
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		if a, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.PackageClauseOnly); err == nil && a.Name.Name == "main" {
			return true
		}
	}
	return false
}

var (
	buildRule  = regexp.MustCompile(`(?m)^build[ \t]*:([^=]|$)`)
	moduleLine = regexp.MustCompile(`(?m)^module[ \t]+"?([^\s"]+)`)
)

// makesBuild reports whether make build works in dir, with a Makefile that
// mentions text.
func makesBuild(dir, text string) bool {
	if _, err := exec.LookPath("make"); err != nil {
		return false
	}
	for _, n := range []string{"GNUmakefile", "makefile", "Makefile"} {
		if b, err := os.ReadFile(filepath.Join(dir, n)); err == nil {
			return buildRule.Match(b) && bytes.Contains(b, []byte(text))
		}
	}
	return false
}

// moduleName is the last part of the path of the Go module in dir.
func moduleName(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return ""
	}
	if m := moduleLine.FindSubmatch(b); m != nil {
		return filepath.Base(string(m[1]))
	}
	return ""
}

// root is a file or folder whose changes concern a source.
type root struct {
	path string
	// deep takes the folders below too; code only the files Go compiles,
	// tests aside.
	deep, code bool
}

// roots are what s is built from. For Go these are the packages it
// compiles, in this module and in others on this computer (a replace or a
// go.work), with the files they embed: never the downloaded ones, which
// don't change.
func (s *source) roots(ctx context.Context) []root {
	var out []root
	if s.tree {
		out = append(out, root{path: s.dir, deep: true})
	} else {
		for _, n := range []string{"GNUmakefile", "makefile", "Makefile"} {
			out = append(out, root{path: filepath.Join(s.dir, n)})
		}
	}
	if s.pkg == "" {
		return out
	}
	cmd := exec.CommandContext(ctx, "go", "list", "-e", "-deps", "-json=Dir,Standard,Module,EmbedPatterns", ".")
	cmd.Dir = s.pkg
	raw, err := cmd.Output()
	found := false
	for dec := json.NewDecoder(bytes.NewReader(raw)); err == nil; {
		var p struct {
			Dir           string
			Standard      bool
			EmbedPatterns []string
			Module        *struct {
				Dir     string
				Main    bool
				Replace *struct{ Version string }
			}
		}
		if err = dec.Decode(&p); err != nil {
			break
		}
		m := p.Module
		if p.Standard || p.Dir == "" || m != nil && !m.Main && (m.Replace == nil || m.Replace.Version != "") {
			continue
		}
		found = true
		out = append(out, root{path: p.Dir, code: true})
		if m != nil {
			out = append(out, root{path: filepath.Join(m.Dir, "go.mod")}, root{path: filepath.Join(m.Dir, "go.sum")})
		}
		for _, e := range p.EmbedPatterns {
			out = append(out, embedded(p.Dir, e))
		}
	}
	if !found { // no Go here, or a module Go can't read yet
		out = append(out, root{path: s.pkg, deep: true})
	}
	cmd = exec.CommandContext(ctx, "go", "env", "GOWORK")
	cmd.Dir = s.pkg
	if b, err := cmd.Output(); err == nil {
		if w := strings.TrimSpace(string(b)); w != "" && w != "off" {
			out = append(out, root{path: w})
		}
	}
	slices.SortFunc(out, func(a, b root) int { return strings.Compare(a.path, b.path) })
	return slices.Compact(out)
}

// embedded is what a go:embed pattern of the package in dir takes files
// from: the part before its first wildcard.
func embedded(dir, pattern string) root {
	pattern = strings.TrimPrefix(pattern, "all:")
	i := strings.IndexAny(pattern, `*?[\`)
	if i < 0 {
		return root{path: filepath.Join(dir, pattern), deep: true}
	}
	sub, _, ok := cutLast(pattern[:i], "/")
	if !ok {
		return root{path: dir}
	}
	return root{path: filepath.Join(dir, sub), deep: true}
}

func cutLast(s, sep string) (before, after string, ok bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return "", s, false
	}
	return s[:i], s[i+len(sep):], true
}

// ignored are the paths below dir that git ignores, such as what a build
// writes.
func ignored(ctx context.Context, dir string) map[string]bool {
	cmd := exec.CommandContext(ctx, "git", "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	cmd.Dir = dir
	b, err := cmd.Output()
	if err != nil {
		return nil
	}
	out := map[string]bool{}
	for p := range strings.SplitSeq(string(b), "\x00") {
		if p != "" {
			out[filepath.Join(dir, p)] = true
		}
	}
	return out
}
