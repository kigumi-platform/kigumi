package audit

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

// Holds keeps the legal holds. Retention deletes nothing an active one
// covers, in the log and in the sinks that honour them.
type Holds struct {
	mu    sync.Mutex
	path  string
	holds []audit.Hold
	now   func() time.Time
}

// OpenHolds reads the holds kept in dir, none when there are none yet.
func OpenHolds(dir string, now func() time.Time) (*Holds, error) {
	if now == nil {
		now = time.Now
	}
	h := &Holds{path: filepath.Join(dir, holdsFile), now: now}
	b, err := os.ReadFile(h.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return h, nil
	case err != nil:
		return nil, err
	}
	if err := json.Unmarshal(b, &h.holds); err != nil {
		// Holds must not vanish quietly: core does not start on a file it
		// cannot read.
		return nil, fmt.Errorf("%s: %v", h.path, err)
	}
	return h, nil
}

// List is every hold, the active ones first, each newest first.
func (h *Holds) List() []audit.Hold {
	h.mu.Lock()
	out := slices.Clone(h.holds)
	h.mu.Unlock()
	slices.SortStableFunc(out, func(a, b audit.Hold) int {
		if a.Active() != b.Active() {
			if a.Active() {
				return -1
			}
			return 1
		}
		return b.Created.Compare(a.Created)
	})
	return out
}

// Active are the holds not released.
func (h *Holds) Active() []audit.Hold {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []audit.Hold{}
	for _, x := range h.holds {
		if x.Active() {
			out = append(out, x)
		}
	}
	return out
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
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.holds) >= MaxHolds {
		return audit.Hold{}, ErrTooManyHolds
	}
	next := append(slices.Clone(h.holds), x)
	if err := h.save(next); err != nil {
		return audit.Hold{}, err
	}
	h.holds = next
	return x, nil
}

// Release releases the active hold id, by by, for reason.
func (h *Holds) Release(id, by, reason string) (audit.Hold, error) {
	if err := audit.CheckReason(reason); err != nil {
		return audit.Hold{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	i := slices.IndexFunc(h.holds, func(x audit.Hold) bool { return x.ID == id && x.Active() })
	if i < 0 {
		return audit.Hold{}, ErrHoldNotFound
	}
	next := slices.Clone(h.holds)
	now := h.now().UTC().Truncate(time.Second)
	next[i].Released, next[i].ReleasedBy, next[i].ReleaseReason = &now, by, reason
	if err := h.save(next); err != nil {
		return audit.Hold{}, err
	}
	h.holds = next
	return next[i], nil
}

// save writes holds whole, synced, so a crash leaves the old file or the
// new one.
func (h *Holds) save(holds []audit.Hold) error {
	b, err := json.MarshalIndent(holds, "", "  ")
	if err != nil {
		return err
	}
	tmp := h.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, h.path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	if d, err := os.Open(filepath.Dir(h.path)); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}
