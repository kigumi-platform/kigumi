package core

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/naming"
)

// ErrInUse is a data directory another running core has.
var ErrInUse = errors.New("another kigumi runs with this data directory")

// LockDataDir takes the data directory for one core, or one command that
// changes core's files, waiting up to wait for another to let go of it. A
// file system without locks has it unlocked.
func LockDataDir(dir string, wait time.Duration) (unlock func(), err error) {
	path := filepath.Join(dir, naming.ReservedPluginName, "lock")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for end := time.Now().Add(wait); ; time.Sleep(100 * time.Millisecond) {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil, errors.Is(err, syscall.ENOLCK), errors.Is(err, syscall.ENOTSUP), errors.Is(err, syscall.ENOSYS):
			return func() { f.Close() }, nil
		case !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR):
			f.Close()
			return nil, fmt.Errorf("%s: %w", path, err)
		case time.Now().After(end):
			f.Close()
			return nil, fmt.Errorf("%s: %w: each needs its own", dir, ErrInUse)
		}
	}
}

// lockWait is how long a core that starts waits for the one before it to
// end.
const lockWait = 5 * time.Second
