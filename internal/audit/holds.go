package audit

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi/spec/audit"
)

// holdsFile, in the audit directory, keeps the legal holds placed through
// core's API, released ones too. Each placing and release is an event in
// the log as well, so the holds can be read back from it.
const holdsFile = "holds.json"

// MaxHolds is how many holds, released ones included, the store keeps.
const MaxHolds = 1000

// ErrHoldNotFound is Release's error for an id no active hold has.
var ErrHoldNotFound = errors.New("no active legal hold with that id")

// ErrTooManyHolds is Place's error once MaxHolds are kept.
var ErrTooManyHolds = fmt.Errorf("at most %d legal holds are kept, released ones included", MaxHolds)

// Holds keeps the legal holds: in a file of the audit directory or, once
// shared, in core's database. Retention deletes nothing an active one
// covers, in the log and in the sinks that honour them.
type Holds struct {
	file *fileHolds
	now  func() time.Time
	warn func(error) // of a file that could not be written, with a database

	mu sync.Mutex
	in holdStore
}

// holdStore is where the holds are, in the order they were placed. Holds
// change and are added; none ever goes.
type holdStore interface {
	// read answers the holds and when they were read, by a clock all that
	// share them go by.
	read() ([]audit.Hold, time.Time, error)
	// change replaces the holds by what f makes of them, unless f fails.
	change(f func([]audit.Hold) ([]audit.Hold, error)) error
}

// OpenHolds reads the holds kept in dir, none when there are none yet.
func OpenHolds(dir string, now func() time.Time) (*Holds, error) {
	if now == nil {
		now = time.Now
	}
	f := &fileHolds{path: filepath.Join(dir, holdsFile), now: now}
	h := &Holds{file: f, in: f, now: now, warn: func(err error) {
		slog.Warn("legal holds are in the database, but not in the audit directory too", "error", err)
	}}
	b, err := os.ReadFile(f.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return h, nil
	case err != nil:
		return nil, err
	}
	if err := json.Unmarshal(b, &f.holds); err != nil {
		// Holds must not vanish quietly: core does not start on a file it
		// cannot read.
		return nil, fmt.Errorf("%s: %v", f.path, err)
	}
	return h, nil
}

func (h *Holds) setStore(in holdStore) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.in = in
}

func (h *Holds) store() holdStore {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.in
}

// List is every hold, the active ones first, each newest first. It fails
// with store.ErrUnavailable while the database is away, as all calls do.
func (h *Holds) List() ([]audit.Hold, error) {
	out, _, err := h.store().read()
	if err != nil {
		return nil, err
	}
	out = append([]audit.Hold{}, out...)
	slices.SortStableFunc(out, func(a, b audit.Hold) int {
		if a.Active() != b.Active() {
			if a.Active() {
				return -1
			}
			return 1
		}
		return b.Created.Compare(a.Created)
	})
	return out, nil
}

// Active are the holds not released, and when they were read. After an
// error any event may be held: delete none.
func (h *Holds) Active() ([]audit.Hold, time.Time, error) {
	all, at, err := h.store().read()
	if err != nil {
		return nil, time.Time{}, err
	}
	out := []audit.Hold{}
	for _, x := range all {
		if x.Active() {
			out = append(out, x)
		}
	}
	return out, at, nil
}

// Place keeps a new hold of scope x, placed by by. Its id, source and
// times are set here.
func (h *Holds) Place(x audit.Hold, by string) (audit.Hold, error) {
	b := make([]byte, 8)
	rand.Read(b)
	x.ID, x.Source, x.CreatedBy = "hold-"+hex.EncodeToString(b), audit.HoldAPI, by
	x.Created = h.now().UTC().Truncate(time.Second)
	x.Released, x.ReleasedBy, x.ReleaseReason = nil, "", ""
	if err := x.Check(); err != nil {
		return audit.Hold{}, err
	}
	err := h.store().change(func(holds []audit.Hold) ([]audit.Hold, error) {
		if len(holds) >= MaxHolds {
			return nil, ErrTooManyHolds
		}
		return append(holds, x), nil
	})
	if err != nil {
		return audit.Hold{}, err
	}
	return x, nil
}

// Release releases the active hold id, by by, for reason.
func (h *Holds) Release(id, by, reason string) (released audit.Hold, err error) {
	if err := audit.CheckReason(reason); err != nil {
		return audit.Hold{}, err
	}
	now := h.now().UTC().Truncate(time.Second)
	err = h.store().change(func(holds []audit.Hold) ([]audit.Hold, error) {
		i := slices.IndexFunc(holds, func(x audit.Hold) bool { return x.ID == id && x.Active() })
		if i < 0 {
			return nil, ErrHoldNotFound
		}
		holds[i].Released, holds[i].ReleasedBy, holds[i].ReleaseReason = &now, by, reason
		released = holds[i]
		return holds, nil
	})
	if err != nil {
		return audit.Hold{}, err
	}
	return released, nil
}

// fileHolds is the holds in a file.
type fileHolds struct {
	path string
	now  func() time.Time

	mu    sync.Mutex
	holds []audit.Hold
}

func (f *fileHolds) all() []audit.Hold {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.holds)
}

func (f *fileHolds) read() ([]audit.Hold, time.Time, error) { return f.all(), f.now(), nil }

func (f *fileHolds) change(g func([]audit.Hold) ([]audit.Hold, error)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	next, err := g(slices.Clone(f.holds))
	if err != nil {
		return err
	}
	return f.saveLocked(next)
}

// keep makes the file hold these.
func (f *fileHolds) keep(holds []audit.Hold) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if reflect.DeepEqual(f.holds, holds) || len(f.holds)+len(holds) == 0 {
		return nil
	}
	return f.saveLocked(slices.Clone(holds))
}

// saveLocked writes holds whole, synced, so a crash leaves the old file or
// the new one.
func (f *fileHolds) saveLocked(holds []audit.Hold) error {
	b, err := json.MarshalIndent(holds, "", "  ")
	if err != nil {
		return err
	}
	tmp := f.path + ".tmp"
	w, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	if err == nil {
		err = w.Sync()
	}
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, f.path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if d, err := os.Open(filepath.Dir(f.path)); err == nil {
		d.Sync()
		d.Close()
	}
	f.holds = holds
	return nil
}
