package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{"version", []string{"version"}, 0, "kigumi dev\n", ""},
		{"no args", nil, 2, "", "usage:"},
		{"unknown command", []string{"bogus"}, 2, "", "usage:"},
		{"run not implemented", []string{"run"}, 1, "", "not implemented"},
		{"validate not implemented", []string{"validate"}, 1, "", "not implemented"},
		{"plugins list not implemented", []string{"plugins", "list"}, 1, "", "not implemented"},
		{"plugins health not implemented", []string{"plugins", "health"}, 1, "", "not implemented"},
		{"plugins no subcommand", []string{"plugins"}, 2, "", "usage:"},
		{"plugins unknown subcommand", []string{"plugins", "x"}, 2, "", "usage:"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(tt.args, &stdout, &stderr)
			if code != tt.wantCode {
				t.Errorf("exit code = %d, want %d", code, tt.wantCode)
			}
			if stdout.String() != tt.wantStdout {
				t.Errorf("stdout = %q, want %q", stdout.String(), tt.wantStdout)
			}
			if !strings.Contains(stderr.String(), tt.wantStderr) {
				t.Errorf("stderr = %q, want to contain %q", stderr.String(), tt.wantStderr)
			}
		})
	}
}
