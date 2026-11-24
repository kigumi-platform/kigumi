package logging

import (
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// File is a log file core appends to: rotated by size when maxSize is set,
// keeping maxFiles of the last ones as name.1 (newest) to name.<maxFiles>,
// and opened again on Reopen, after logrotate moved it. It is safe for
// concurrent use; a write that fails is counted and lost, never retried,
// so a full disk never holds core up.
type File struct {
	path     string
	maxSize  int64
	maxFiles int

	mu   sync.Mutex
	f    *os.File
	size int64

	errors   atomic.Uint64
	reported atomic.Int64 // when a failed write was last told of, in Unix nanoseconds
}

// reportDue reports whether a failed write at now is to be told of: the
// first, then one a minute.
func (f *File) reportDue(now time.Time) bool {
	last := f.reported.Load()
	if last != 0 && now.Sub(time.Unix(0, last)) < reportEvery {
		return false
	}
	return f.reported.CompareAndSwap(last, now.UnixNano())
}

// fileMode keeps logs from other users of the host: they hold who called
// what, and from where.
const fileMode = 0o640

// OpenFile opens path for appending, creating it if need be; its
// directory must exist. maxSize 0 never rotates.
func OpenFile(path string, maxSize int64, maxFiles int) (*File, error) {
	f := &File{path: path, maxSize: maxSize, maxFiles: maxFiles}
	if err := f.open(); err != nil {
		return nil, err
	}
	return f, nil
}

func (f *File) open() error {
	fh, err := os.OpenFile(f.path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, fileMode)
	if err != nil {
		return err
	}
	st, err := fh.Stat()
	if err != nil {
		fh.Close()
		return err
	}
	f.f, f.size = fh, st.Size()
	return nil
}

// Path is the file's path.
func (f *File) Path() string { return f.path }

// Errors is how many writes failed since the file was opened.
func (f *File) Errors() uint64 { return f.errors.Load() }

// Write appends p, one log line, rotating first when it would pass
// maxSize. A file that could not be opened again is tried on each write.
func (f *File) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.f != nil && f.maxSize > 0 && f.size > 0 && f.size+int64(len(p)) > f.maxSize {
		if err := f.rotate(); err != nil {
			f.errors.Add(1)
			return 0, err
		}
	}
	if f.f == nil {
		if err := f.open(); err != nil {
			f.errors.Add(1)
			return 0, err
		}
	}
	n, err := f.f.Write(p)
	f.size += int64(n)
	if err != nil {
		f.errors.Add(1)
	}
	return n, err
}

// rotate moves name.<i> to name.<i+1>, dropping the oldest, and name to
// name.1, then starts name afresh.
func (f *File) rotate() error {
	f.f.Close()
	f.f = nil
	os.Remove(fmt.Sprintf("%s.%d", f.path, f.maxFiles))
	for i := f.maxFiles - 1; i >= 1; i-- {
		os.Rename(fmt.Sprintf("%s.%d", f.path, i), fmt.Sprintf("%s.%d", f.path, i+1))
	}
	if err := os.Rename(f.path, f.path+".1"); err != nil {
		return err
	}
	return f.open()
}

// Reopen closes the file and opens its path again, as after logrotate
// moved it (kill -HUP from its postrotate).
func (f *File) Reopen() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.f != nil {
		f.f.Close()
		f.f = nil
	}
	return f.open()
}

// Close closes the file.
func (f *File) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.f == nil {
		return nil
	}
	err := f.f.Close()
	f.f = nil
	return err
}
