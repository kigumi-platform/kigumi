package audit

import (
	"context"
	"errors"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/store"
	"kigumi.sadman.xyz/kigumi/internal/store/storetest"
	"kigumi.sadman.xyz/kigumi/spec/audit"
)

// Replicas share the holds: one placed on any counts for all, what a
// replica's file had is added once, and the file goes on without the
// database. While it is away nothing says which holds there are.
func TestHoldsShared(t *testing.T) {
	raw := storetest.URL(t)
	open := func(dir string) *Holds {
		t.Helper()
		h, err := OpenHolds(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	dirA, dirB := t.TempDir(), t.TempDir()
	old, err := open(dirA).Place(audit.Hold{Reason: "Before the database"}, "user:default/alice")
	if err != nil {
		t.Fatal(err)
	}

	a, b := open(dirA), open(dirB)
	a.Wait()
	b.Wait()
	if _, _, err := a.Active(); !errors.Is(err, store.ErrUnavailable) {
		t.Fatalf("before the database: %v", err)
	}
	if _, err := a.Place(audit.Hold{Reason: "r"}, "x"); !errors.Is(err, store.ErrUnavailable) {
		t.Fatalf("placed before the database: %v", err)
	}
	dbA, dbB := storetest.New(t, raw), storetest.New(t, raw)
	a.Share(dbA)
	b.Share(dbB)
	storetest.Run(t, dbA)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); dbB.Run(ctx) }()
	<-dbB.Ready()

	placed, err := b.Place(audit.Hold{Reason: "Matter 2", Actor: "user:default/bob"}, "user:default/alice")
	if err != nil {
		t.Fatal(err)
	}
	act, at, err := a.Active()
	if err != nil || len(act) != 2 || time.Since(at).Abs() > time.Minute {
		t.Fatalf("active %+v at %v, %v", act, at, err)
	}
	if _, err := a.Release(old.ID, "user:default/carol", "Settled"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Release(old.ID, "user:default/carol", "Again"); !errors.Is(err, ErrHoldNotFound) {
		t.Errorf("released twice: %v", err)
	}
	if list, err := b.List(); err != nil || len(list) != 2 || list[0].ID != placed.ID || list[1].ReleaseReason != "Settled" {
		t.Errorf("list %+v, %v", list, err)
	}

	// Each has them in its file, and one that says otherwise changes
	// nothing: the database's count.
	for _, dir := range []string{dirA, dirB} {
		if act, _, _ := open(dir).Active(); len(act) != 1 || act[0].ID != placed.ID {
			t.Errorf("the file has %+v", act)
		}
	}
	stop()
	<-done
	if _, _, err := b.Active(); err == nil {
		t.Error("the holds are known without the database")
	}
	if _, err := b.List(); err == nil {
		t.Error("holds listed without the database")
	}
}
