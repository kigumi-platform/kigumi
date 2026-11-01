package plugin

import (
	"runtime"
	"syscall"
	"unsafe"
)

// waitid(2) constants from the macOS SDK's <sys/wait.h>.
const (
	pPID     = 1
	wEXITED  = 0x4
	wNOWAIT  = 0x20
	siginfoN = 128 // larger than sizeof(siginfo_t)
)

// waitExited blocks until the process pid has exited but leaves it unreaped,
// so its pid and process group id stay reserved until Wait collects it.
func waitExited(pid int) error {
	var info [siginfoN]byte
	for {
		_, _, errno := syscall.Syscall6(syscall.SYS_WAITID, pPID, uintptr(pid),
			uintptr(unsafe.Pointer(&info)), wEXITED|wNOWAIT, 0, 0)
		runtime.KeepAlive(&info)
		switch errno {
		case 0:
			return nil
		case syscall.EINTR:
			continue
		}
		return errno
	}
}
