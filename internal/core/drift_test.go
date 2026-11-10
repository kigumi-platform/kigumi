package core

import (
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

func TestManifestDrift(t *testing.T) {
	parse := func(src string) *manifest.Manifest {
		t.Helper()
		m, err := manifest.Parse([]byte("apiVersion: kigumi/v1\nname: p\n" + src))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	base := "version: 1.0.0\nprovides: [a.v1, b.v1]\nconfigSchema: {type: object, properties: {n: {type: integer, maximum: 5}}}\n"
	running := parse(base)
	same := parse("version: 1.0.0\nprovides: [b.v1, a.v1]\nconfigSchema: {properties: {n: {maximum: 5, type: integer}}, type: object}\n")
	if d := manifestDrift(running, same); d != nil {
		t.Errorf("same manifest: %v", d)
	}
	old := parse("version: 0.9.0\nprovides: [a.v1]\nrequires: [c.v1]\nconfigSchema: {type: object}\n")
	if got := strings.Join(manifestDrift(running, old), "; "); got != "version 1.0.0, the copy has 0.9.0; provides differ; requires differ; configSchema differs" {
		t.Errorf("drift: %q", got)
	}
}
