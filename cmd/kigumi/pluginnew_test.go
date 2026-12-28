package main

import (
	"bytes"
	"context"
	"go/format"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

// The starter builds and passes its test in e2e, which has the SDK.
func TestNewPlugin(t *testing.T) {
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOMODCACHE", t.TempDir())
	t.Chdir(t.TempDir())
	var out, errs bytes.Buffer
	if code := newPluginCmd(context.Background(), []string{"shop-floor"}, &out, &errs); code != 1 {
		t.Fatalf("without the SDK: exit %d", code)
	}
	for _, want := range []string{"cd shop-floor && go mod tidy", "- name: shop-floor", "run: ./shop-floor/bin/shop-floor", "kigumi dev"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the next steps lack %q:\n%s", want, out.String())
		}
	}
	files, err := os.ReadDir("shop-floor")
	if err != nil || len(files) != 8 {
		t.Fatalf("files: %v %v", files, err)
	}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join("shop-floor", f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if s := strings.ToLower(string(b)); strings.Contains(s, "my-plugin") || strings.Contains(s, "my plugin") {
			t.Errorf("%s still names the starter:\n%s", f.Name(), b)
		}
		if strings.HasSuffix(f.Name(), ".go") {
			if nice, err := format.Source(b); err != nil || !bytes.Equal(nice, b) {
				t.Errorf("%s is not formatted: %v", f.Name(), err)
			}
		}
	}
	m, err := manifest.LoadFile("shop-floor/plugin.yml")
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "shop-floor" || m.UI.Nav.Label != "Shop floor" || m.Validate() != nil {
		t.Errorf("manifest %+v", m)
	}
	mod, _ := os.ReadFile("shop-floor/go.mod")
	if !strings.HasPrefix(string(mod), "module example.com/shop-floor\n\ngo "+starterGo+"\n") {
		t.Errorf("go.mod:\n%s", mod)
	}

	// It never writes over anything.
	if code := newPluginCmd(context.Background(), []string{"shop-floor"}, &out, &errs); code != 1 || !strings.Contains(errs.String(), "is not empty") {
		t.Errorf("a second time: exit %d, %s", code, errs.String())
	}
	for _, args := range [][]string{{}, {"a", "b"}, {"Shop"}, {"../x"}, {"kigumi"}} {
		if code := newPluginCmd(context.Background(), args, &out, &errs); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
}

func TestStarterGoVersion(t *testing.T) {
	b, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\ngo "+starterGo) {
		t.Errorf("the starter asks for Go %s, core's go.mod for another", starterGo)
	}
}

func TestForDev(t *testing.T) {
	for listen, want := range map[string]string{
		":8080": "127.0.0.1:8080", "0.0.0.0:80": "127.0.0.1:80", "[::]:80": "127.0.0.1:80", "10.0.0.5:80": "127.0.0.1:80", "example.com:80": "127.0.0.1:80",
		"127.0.0.1:1": "127.0.0.1:1", "localhost:1": "localhost:1", "[::1]:1": "[::1]:1",
	} {
		cfg := &config.Config{Server: config.Server{Listen: listen}}
		if forDev(cfg); cfg.Server.Listen != want {
			t.Errorf("%s: listens on %s, want %s", listen, cfg.Server.Listen, want)
		}
	}
}
