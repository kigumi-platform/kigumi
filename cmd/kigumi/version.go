package main

import (
	"regexp"
	"runtime/debug"
)

// version is set at build time via -ldflags "-X main.version=...". Left
// as dev, it is taken from what Go records in the binary (buildVersion),
// so the version a tool reports, such as in kigumi auth login's User-Agent,
// always says which build it is.
var version = "dev"

func init() {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		bi = nil
	}
	version = buildVersion(version, bi)
}

// pseudoVersion matches a Go pseudo-version's time and commit, such as
// v0.0.0-20261122020307-b20082e843b7: a build of a commit, not a release.
var pseudoVersion = regexp.MustCompile(`-(?:\d+\.)?\d{14}-[0-9a-f]{12}(?:\+|$)`)

// buildVersion is stamped when the build set one, with the v a release
// starts with, which image tags lack; else the module's
// release version, as go install …@v1.4.0 records it; else dev and the
// commit, such as dev+b20082e, with -dirty for uncommitted changes; else
// dev.
func buildVersion(stamped string, bi *debug.BuildInfo) string {
	if stamped != "dev" && stamped != "" && stamped[0] >= '0' && stamped[0] <= '9' {
		return "v" + stamped
	}
	if stamped != "dev" || bi == nil {
		return stamped
	}
	if v := bi.Main.Version; v != "" && v != "(devel)" && !pseudoVersion.MatchString(v) {
		return v
	}
	var rev, dirty string
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			if s.Value == "true" {
				dirty = "-dirty"
			}
		}
	}
	if rev == "" {
		return stamped
	}
	return "dev+" + rev[:min(7, len(rev))] + dirty
}
