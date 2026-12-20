package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigShowFromEnvironment(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("KIGUMI__PLUGINS__AUTH_BASIC__RUN", "./auth-basic")
	t.Setenv("KIGUMI__PLUGINS__AUTH_BASIC__CONFIG__PASSWORD", "hunter2")
	t.Setenv("KIGUMI__TIMEZONE", "Asia/Tokyo")
	var out, errOut bytes.Buffer
	if code := run([]string{"config", "show", "--origin"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	s := out.String()
	for _, want := range []string{"timezone: Asia/Tokyo # KIGUMI__TIMEZONE", "password: <redacted> # KIGUMI__PLUGINS__AUTH_BASIC__CONFIG__PASSWORD", "name: auth-basic"} {
		if !strings.Contains(s, want) {
			t.Errorf("lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "hunter2") {
		t.Errorf("secret shown:\n%s", s)
	}
}

// A file that is missing, the -c one too, leaves the variables alone; an
// error then says the file was missing.
func TestConfigMissingFile(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "etc", "kigumi.yml")
	t.Setenv("KIGUMI__PLUGINS__A__RUN", "./a")
	if _, err := loadConfig(missing); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KIGUMI__SERVER__LISTEN__PORT", "1")
	_, err := loadConfig(missing)
	if err == nil || !strings.Contains(err.Error(), "no config file at "+missing) || !strings.Contains(err.Error(), "KIGUMI__SERVER__LISTEN__PORT") {
		t.Errorf("err = %v", err)
	}
	os.Unsetenv("KIGUMI__SERVER__LISTEN__PORT")
	os.Unsetenv("KIGUMI__PLUGINS__A__RUN")
	if _, err := loadConfig(missing); err == nil || !strings.Contains(err.Error(), "read config") {
		t.Errorf("no variables: err = %v", err)
	}
}

func TestConfigShowUsage(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"config"}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "kigumi config show") {
		t.Errorf("exit %d: %s", code, errOut.String())
	}
	out.Reset()
	if code := run([]string{"config", "show", "--help"}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "--origin") {
		t.Errorf("help exit %d: %s", code, out.String())
	}
}
