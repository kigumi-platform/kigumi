package dev

import (
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// maxHashed is the largest file whose content is compared; a larger one
// changed when its size or time did.
const maxHashed = 8 << 20

// seen is a file as it was last looked at.
type seen struct {
	size int64
	mod  time.Time
	sum  string
}

// skipped are the folders no source is in.
var skipped = []string{"node_modules", "__pycache__", "bin"}

// compiled are the endings of the files go build reads.
var compiled = []string{".go", ".c", ".cc", ".cpp", ".cxx", ".h", ".hh", ".hpp", ".s", ".S", ".syso", ".m"}

// scan is every file of r, and whether anything differs from before. Files
// are compared by content, so saving one unchanged, or a build that writes
// the same file again, changes nothing. skip holds paths to leave out.
//
// It looks rather than being told: system calls that report changes differ
// between systems, miss network and container mounts, and run out on big
// trees, while looking at a few thousand files takes milliseconds.
func scan(r root, before map[string]seen, skip map[string]bool) (now map[string]seen, changed bool) {
	now = make(map[string]seen, len(before))
	add := func(path string, fi fs.FileInfo) {
		old, ok := before[path]
		f := seen{size: fi.Size(), mod: fi.ModTime(), sum: old.sum}
		if !ok || old.size != f.size || !old.mod.Equal(f.mod) {
			f.sum = sum(path, fi)
			changed = changed || !ok || f.sum != old.sum
		}
		now[path] = f
	}
	wanted := func(name string) bool {
		if strings.HasPrefix(name, ".") || strings.HasSuffix(name, "~") {
			return false // an editor's, mostly
		}
		return !r.code || !strings.HasSuffix(name, "_test.go") && slices.Contains(compiled, filepath.Ext(name))
	}
	fi, err := os.Stat(r.path)
	switch {
	case err != nil:
	case !fi.IsDir():
		add(r.path, fi)
	default:
		_ = filepath.WalkDir(r.path, func(path string, d fs.DirEntry, err error) error {
			if err != nil || path == r.path {
				return nil // gone meanwhile: the next look tells
			}
			if d.IsDir() {
				if !r.deep || skip[path] || strings.HasPrefix(d.Name(), ".") || slices.Contains(skipped, d.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			if skip[path] || !wanted(d.Name()) {
				return nil
			}
			if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
				add(path, fi)
			}
			return nil
		})
	}
	return now, changed || len(now) != len(before)
}

// differ says whether two looks at a root found different files or content.
func differ(a, b map[string]seen) bool {
	if len(a) != len(b) {
		return true
	}
	for path, f := range a {
		if g, ok := b[path]; !ok || f.sum != g.sum {
			return true
		}
	}
	return false
}

// newest is when the last of files changed.
func newest(files map[string]seen) time.Time {
	var t time.Time
	for _, f := range files {
		if f.mod.After(t) {
			t = f.mod
		}
	}
	return t
}

func sum(path string, fi fs.FileInfo) string {
	if fi.Size() > maxHashed {
		return fmt.Sprint(fi.Size(), fi.ModTime().UnixNano())
	}
	return contentSum(path)
}

// contentSum is path's content, hashed; "" when it can't be read.
func contentSum(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return string(h.Sum(nil))
}
