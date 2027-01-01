//go:build unix && !linux

package plugin

import "os/exec"

// startChild starts cmd. This system can't end it when core does, so that is
// up to the plugin: see child.lifeline.
func startChild(cmd *exec.Cmd) error { return cmd.Start() }
