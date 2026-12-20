package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// kigumi.yml's timezone is only for text people read: loading it leaves
// the process zone alone, and no code outside the zone check and Schedule
// entities loads a zone or sets the process's, so API answers, audit
// events, events and logs stay UTC whatever it says. AGENTS.md names this
// test.
func TestTimezoneOnlyForPeople(t *testing.T) {
	before := time.Local
	c, err := Parse([]byte("apiVersion: kigumi/v1\ntimezone: Asia/Tokyo\n"+okPlugin), "/d", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Timezone != "Asia/Tokyo" || time.Local != before {
		t.Fatalf("timezone %q, time.Local %v (was %v)", c.Timezone, time.Local, before)
	}
	allowed := map[string]bool{"spec/timezone.go": true, "spec/schedule/schedule.go": true}
	zoneUse := regexp.MustCompile(`time\.LoadLocation\(|time\.Local\s*=|Setenv\("TZ"`)
	root := filepath.Join("..", "..")
	files := 0
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".worktrees", "node_modules", "bin", "data":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		files++
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if m := zoneUse.Find(b); m != nil && !allowed[rel] {
			t.Errorf("%s: %s: core keeps machine times in UTC; kigumi.yml's timezone is for text people read (docs/time-zones.md)", rel, m)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 100 {
		t.Errorf("only %d Go files read", files)
	}
}
