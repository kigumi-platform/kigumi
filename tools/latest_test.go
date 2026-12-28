package tools

import (
	"os/exec"
	"strings"
	"testing"
)

// TestNewest checks which release the images' latest tag goes to.
func TestNewest(t *testing.T) {
	for tags, want := range map[string]string{
		"v0.1.0-alpha.2 v0.1.0-alpha.10 v0.1.0-alpha.9": "v0.1.0-alpha.10",
		"v0.1.0-alpha.10 v0.1.0-beta.1":                 "v0.1.0-beta.1",
		"v0.1.0 v0.2.0-beta.1":                          "v0.1.0",
		"v1.10.0 v1.9.3 v2 vnext":                       "v1.10.0",
	} {
		cmd := exec.Command("./latest.sh", "--newest")
		cmd.Stdin = strings.NewReader(strings.ReplaceAll(tags, " ", "\n") + "\n")
		out, err := cmd.CombinedOutput()
		if got := strings.TrimSpace(string(out)); err != nil || got != want {
			t.Errorf("%s: %q, want %s (%v)", tags, got, want, err)
		}
	}
}
