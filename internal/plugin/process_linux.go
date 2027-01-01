package plugin

import (
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

// waitid(2) constants from <linux/wait.h>.
const (
	pPID     = 1
	wEXITED  = 0x4
	wNOWAIT  = 0x1000000
	siginfoN = 128 // sizeof(siginfo_t)
)

// spawner is a goroutine that starts every plugin from one thread, which it
// keeps for as long as core runs.
var spawner = sync.OnceValue(func() chan<- func() {
	todo := make(chan func())
	go func() {
		runtime.LockOSThread()
		for f := range todo {
			f()
		}
	}()
	return todo
})

// startChild starts cmd so that the kernel sends it SIGTERM when core ends,
// even by SIGKILL or for lack of memory. The kernel does so when the thread
// that started it ends, and Go ends threads at will: hence spawner.
func startChild(cmd *exec.Cmd) error {
	cmd.SysProcAttr.Pdeathsig = syscall.SIGTERM
	err := make(chan error)
	spawner() <- func() { err <- cmd.Start() }
	return <-err
}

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
