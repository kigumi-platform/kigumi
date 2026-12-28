package main

import (
	"runtime/debug"
	"testing"
)

func TestBuildVersion(t *testing.T) {
	vcs := func(rev, modified string) []debug.BuildSetting {
		return []debug.BuildSetting{{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: rev}, {Key: "vcs.modified", Value: modified}}
	}
	info := func(v string, s []debug.BuildSetting) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Path: "kigumi.sadman.xyz/kigumi", Version: v}, Settings: s}
	}
	for _, tc := range []struct {
		name, stamped string
		bi            *debug.BuildInfo
		want          string
	}{
		{"stamped wins", "1.4.0", info("v1.3.0", nil), "v1.4.0"},
		{"stamped with v", "v1.4.0", nil, "v1.4.0"},
		{"stamped with a commit", "dev-b20082e843b7", nil, "dev-b20082e843b7"},
		{"release", "dev", info("v1.4.0", nil), "v1.4.0"},
		{"dirty release", "dev", info("v1.4.0+dirty", vcs("b20082e843b7fae7", "true")), "v1.4.0+dirty"},
		{"commit", "dev", info("v0.0.0-20261122020307-b20082e843b7", vcs("b20082e843b7fae7", "false")), "dev+b20082e"},
		{"dirty commit", "dev", info("v0.0.0-20261122020307-b20082e843b7+dirty", vcs("b20082e843b7fae7", "true")), "dev+b20082e-dirty"},
		{"after a tag", "dev", info("v1.4.1-0.20261122020307-b20082e843b7", vcs("b20082e843b7fae7", "false")), "dev+b20082e"},
		{"devel", "dev", info("(devel)", vcs("b20082e843b7fae7", "false")), "dev+b20082e"},
		{"nothing", "dev", info("(devel)", nil), "dev"},
		{"no build info", "dev", nil, "dev"},
	} {
		if got := buildVersion(tc.stamped, tc.bi); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
