//go:build unix && !linux && !darwin

package plugin

import "syscall"

// waitExited is not implemented here, so the supervisor takes its fallback:
// reap first and skip the group kill, never signalling a reaped pgid.
func waitExited(pid int) error {
	return syscall.ENOSYS
}
