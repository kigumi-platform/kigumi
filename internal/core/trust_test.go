package core

import (
	"os"
	"path/filepath"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/config"
)

// An external plugin's token comes from tokenFile when set, trimmed; an
// empty or missing file stops core starting.
func TestPluginTokenFile(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "tok")
	if err := os.WriteFile(f, []byte("  s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if tok, err := pluginToken(config.PluginRef{Name: "p", TokenFile: f}); err != nil || tok != "s3cret" {
		t.Errorf("file: %q %v", tok, err)
	}
	if tok, err := pluginToken(config.PluginRef{Name: "p", Token: "t"}); err != nil || tok != "t" {
		t.Errorf("token: %q %v", tok, err)
	}
	empty := filepath.Join(dir, "empty")
	os.WriteFile(empty, []byte("\n"), 0o600)
	for _, file := range []string{empty, filepath.Join(dir, "none")} {
		if _, err := pluginToken(config.PluginRef{Name: "p", TokenFile: file}); err == nil {
			t.Errorf("%s: no error", file)
		}
	}
}
