package openapitest

import (
	"os"
	"sort"
	"strings"
)

// Untested lists the documented operations CheckResponse has not seen, so a
// test suite can fail on documentation nothing exercises. Operations marked
// x-kigumi-optional are left out unless seen.
func (d *Doc) Untested() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []string
	for _, op := range d.ops {
		if !op.Optional && !d.hit[op.Method+" "+op.Path] {
			out = append(out, op.Method+" "+op.Path)
		}
	}
	sort.Strings(out)
	return out
}

// RunAll reports whether the whole test binary runs, not a -run or -skip
// selection, so a "no test calls it" check is meaningful.
func RunAll() bool {
	for _, a := range os.Args[1:] {
		if strings.HasPrefix(a, "-test.run") || strings.HasPrefix(a, "-test.skip") {
			return false
		}
	}
	return true
}
