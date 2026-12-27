package audit

import (
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/spec/audit"
)

// Holds are kept across restarts, released never deleted, and listed the
// active ones first.
func TestHolds(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	h, err := OpenHolds(dir, c.now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Place(audit.Hold{Reason: "two\nlines"}, "user:default/alice"); err == nil {
		t.Error("a reason of two lines taken")
	}
	a, err := h.Place(audit.Hold{Reason: "Matter 1", Actor: "user:default/bob"}, "user:default/alice")
	if err != nil {
		t.Fatal(err)
	}
	c.add(time.Hour)
	b, _ := h.Place(audit.Hold{Reason: "Matter 2"}, "user:default/alice")
	if a.Source != audit.HoldAPI || a.CreatedBy != "user:default/alice" || a.ID == b.ID {
		t.Errorf("placed %+v %+v", a, b)
	}
	if _, err := h.Release(b.ID, "user:default/carol", "Settled"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Release(b.ID, "user:default/carol", "Again"); err != ErrHoldNotFound {
		t.Errorf("released twice: %v", err)
	}

	h, err = OpenHolds(dir, c.now)
	if err != nil {
		t.Fatal(err)
	}
	list, _ := h.List()
	if len(list) != 2 || list[0].ID != a.ID || list[1].ReleasedBy != "user:default/carol" || list[1].ReleaseReason != "Settled" {
		t.Errorf("list %+v", list)
	}
	if act, _, _ := h.Active(); len(act) != 1 || act[0].ID != a.ID {
		t.Errorf("active %+v", act)
	}
}
