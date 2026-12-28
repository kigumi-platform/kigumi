package core

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/testplugin"
)

// Rebuilt runs what is on disk now, tells when that doesn't run, and starts
// a program that was missing or kept crashing without waiting.
func TestRebuilt(t *testing.T) {
	echo := testplugin.Build(t)
	run := filepath.Join(t.TempDir(), "shop")
	c, _ := liveCore(t, guestPlugins(t)+"  - name: shop\n    run: "+run+"\n", nil)
	script := func(version, first string) {
		t.Helper()
		body := "#!/bin/sh\n" + first + "\nexport ECHO_MANIFEST='apiVersion: kigumi/v1\nname: shop\nversion: " + version + "\n'\nexec " + echo + "\n"
		if err := os.WriteFile(run+".new", []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(run+".new", run); err != nil {
			t.Fatal(err)
		}
	}
	rebuilt := func(within time.Duration) error {
		t.Helper()
		start := time.Now()
		err := c.Rebuilt(context.Background(), "shop")
		if d := time.Since(start); d > within {
			t.Errorf("it took %v", d)
		}
		return err
	}
	version := func() string {
		e, ok := c.reg.Get("shop")
		if !ok {
			return ""
		}
		return e.Manifest.Version
	}

	time.Sleep(time.Second) // its backoff has grown
	script("1.0.0", "")
	if err := rebuilt(5 * time.Second); err != nil || version() != "1.0.0" || c.reg.Status("shop") != registry.StatusReady {
		t.Fatalf("a program that was missing: %v, version %q, %s", err, version(), c.reg.Status("shop"))
	}
	script("2.0.0", "")
	if err := rebuilt(5 * time.Second); err != nil || version() != "2.0.0" {
		t.Fatalf("another version: %v, runs %q", err, version())
	}
	script("3.0.0", "exit 3")
	if err := rebuilt(10 * time.Second); err == nil || !strings.Contains(err.Error(), "stops soon after") {
		t.Fatalf("a program that stops: %v", err)
	}
	time.Sleep(time.Second)
	script("4.0.0", "")
	if err := rebuilt(5 * time.Second); err != nil || version() != "4.0.0" {
		t.Fatalf("after it was fixed: %v, runs %q", err, version())
	}
	if err := c.Rebuilt(context.Background(), "nobody"); err == nil {
		t.Error("a plugin kigumi.yml doesn't have was restarted")
	}
}
