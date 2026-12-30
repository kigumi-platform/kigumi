package audit

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"kigumi.sadman.xyz/kigumi/spec/audit"
)

// clock is a time tests move on.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// aged writes n events, moves the clock on by age and writes a few more,
// signed, so the files of the first are past a retention shorter than age.
func aged(t *testing.T, l *Log, c *clock, n int, age time.Duration) {
	t.Helper()
	ctx := context.Background()
	for range n {
		if err := l.Write(ctx, restart("catalog")); err != nil {
			t.Fatal(err)
		}
	}
	c.add(age)
	for range 6 {
		if err := l.Write(ctx, restart("catalog")); err != nil {
			t.Fatal(err)
		}
	}
}

func (l *Log) pruneWait() {
	ack := make(chan struct{})
	l.pruneNow <- ack
	<-ack
}

func blockedBy(l *Log, reason string) float64 {
	return testutil.ToFloat64(l.m.blocked.WithLabelValues(reason))
}

func retained(o *Options, c *clock) {
	o.SegmentSize, o.CheckpointEvery, o.Retention, o.Now = 2048, 5, 30*24*time.Hour, c.now
	o.pruneByHand = true
}

// The writer looks for files past retention by itself.
func TestPruneByItself(t *testing.T) {
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	l := open(t, t.TempDir(), func(o *Options) { retained(o, c); o.pruneByHand = false })
	defer l.Close()
	aged(t, l, c, 40, 31*24*time.Hour)
	waitFor(t, "old files to be deleted", func() bool { return testutil.ToFloat64(l.m.prunedFiles) > 0 })
}

// Files past retention, taken by every sink and signed, are deleted, the
// oldest first, after an event saying so; the log still verifies as a
// whole, and the newest file stays.
func TestPrune(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	l := open(t, dir, func(o *Options) { retained(o, c) })
	sink := &memSink{}
	if err := l.Ship(Sink{Name: "audit-sink-test", Send: sink.send}); err != nil {
		t.Fatal(err)
	}
	aged(t, l, c, 40, 31*24*time.Hour)
	waitFor(t, "the sink to take everything", func() bool { return l.shipped() >= l.durable.Load() })
	inst := filepath.Join(dir, "kigumi-0")
	before, _ := Files(inst)
	l.pruneWait()
	after, _ := Files(inst)
	gone := 0
	for _, f := range before {
		if !slices.Contains(after, f) {
			gone++
		}
	}
	// The newest files hold the recent events; the prune event may start
	// one more.
	if gone == 0 || !slices.Contains(after, before[len(before)-1]) || !slices.Contains(after, before[len(before)-2]) {
		t.Fatalf("files %v, then %v: want the old deleted, the recent kept", before, after)
	}
	if got := testutil.ToFloat64(l.m.prunedFiles); got != float64(gone) {
		t.Errorf("pruned files %v, want %d", got, gone)
	}
	l.Close()

	r := verify(t, dir)
	r.RequireWhole()
	c0 := r.Chains["core/kigumi-0"]
	if !r.OK() || c0.First <= 1 || c0.PrunedTo != c0.First-1 {
		t.Fatalf("report %+v %+v", c0, r.Problems)
	}
	var prune map[string]any
	readLines(after, func(_ string, _ int, raw []byte) error {
		var e struct {
			Type string         `json:"type"`
			Data map[string]any `json:"data"`
		}
		json.Unmarshal(raw, &e)
		if e.Type == pruneType {
			prune = e.Data
		}
		return nil
	})
	if prune == nil || prune["fromSeq"] != 1.0 || uint64(prune["toSeq"].(float64)) != c0.First-1 || prune["retentionDays"] != 30.0 {
		t.Errorf("prune event %v", prune)
	}

	// A sink added later starts at the oldest event kept.
	l = open(t, dir, func(o *Options) { retained(o, c) })
	defer l.Close()
	late := &memSink{}
	if err := l.Ship(Sink{Name: "audit-sink-late", Send: late.send}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the late sink", func() bool { return len(late.taken()) > 0 })
	if got := late.taken()[0]; got != c0.First {
		t.Errorf("late sink starts at %d, want %d", got, c0.First)
	}
}

// A hold keeps the file holding the oldest event it covers, and every file
// after it: the log stays one chain. Files before it go.
func TestPruneStopsAtHeldFile(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	hold := audit.Hold{ID: "matter-1", Reason: "Case 7", Actor: "user:default/bob"}
	l := open(t, dir, func(o *Options) {
		retained(o, c)
		o.Holds = func() ([]audit.Hold, time.Time, error) { return []audit.Hold{hold}, time.Time{}, nil }
	})
	defer l.Close()
	ctx := context.Background()
	for range 20 {
		l.Write(ctx, restart("catalog"))
	}
	bob := restart("docs")
	bob.Actor.Sub = "user:default/bob"
	if err := l.Write(ctx, bob); err != nil {
		t.Fatal(err)
	}
	aged(t, l, c, 20, 31*24*time.Hour)
	inst := filepath.Join(dir, "kigumi-0")
	before, _ := Files(inst)
	l.pruneWait()
	after, _ := Files(inst)
	if slices.Contains(after, before[0]) {
		t.Errorf("the oldest file, before the held event, was kept")
	}
	found := false
	readLines(after, func(_ string, _ int, raw []byte) error {
		var e audit.Event
		json.Unmarshal(raw, &e)
		found = found || e.Actor.Sub == "user:default/bob"
		return nil
	})
	if !found {
		t.Fatal("the held event was deleted")
	}
	if blockedBy(l, blockedHold) != 1 {
		t.Error("not said blocked by the hold")
	}
	l.Close()
	r := verify(t, dir)
	if r.RequireWhole(); !r.OK() {
		t.Errorf("verify %v", r.Problems)
	}
}

// Nothing is deleted while a legal hold is set, a sink has not taken the
// events or no checkpoint signs them; the metric says which.
func TestPruneBlocked(t *testing.T) {
	for _, tc := range []struct {
		reason string
		opt    func(*Options)
	}{
		{blockedHold, func(o *Options) {
			o.Holds = func() ([]audit.Hold, time.Time, error) {
				return []audit.Hold{{ID: "matter-1", Reason: "Every event"}}, time.Time{}, nil
			}
		}},
		{blockedHoldsUnread, func(o *Options) {
			o.Holds = func() ([]audit.Hold, time.Time, error) { return nil, time.Time{}, errors.New("no database") }
		}},
		{blockedSinkBehind, func(*Options) {}},
		{blockedUnsigned, func(o *Options) { o.CheckpointEvery = 1000000 }},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			dir := t.TempDir()
			c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
			l := open(t, dir, func(o *Options) {
				retained(o, c)
				tc.opt(o)
			})
			defer l.Close()
			if tc.reason == blockedSinkBehind {
				sink := &memSink{fail: errors.New("down")}
				if err := l.Ship(Sink{Name: "audit-sink-down", Send: sink.send}); err != nil {
					t.Fatal(err)
				}
			}
			aged(t, l, c, 40, 31*24*time.Hour)
			inst := filepath.Join(dir, "kigumi-0")
			before, _ := Files(inst)
			l.pruneWait()
			if after, _ := Files(inst); len(after) != len(before) {
				t.Errorf("%d files, then %d: want all kept", len(before), len(after))
			}
			for _, r := range blockedReasons {
				want := 0.0
				if r == tc.reason {
					want = 1
				}
				if got := blockedBy(l, r); got != want {
					t.Errorf("blocked %s = %v, want %v", r, got, want)
				}
			}
			// The conditions say so too, Held as no problem.
			conds := conditionsOf(l)
			want := map[string]string{blockedHold: "Held", blockedHoldsUnread: "HoldsUnknown", blockedSinkBehind: "SinkBehind", blockedUnsigned: "Unsigned"}[tc.reason]
			if p := conds[CondPruning]; p.Status != "False" || p.Reason != want || (p.Severity == "Info") != (tc.reason == blockedHold) {
				t.Errorf("AuditPruning %+v, want False %s", p, want)
			}
			if s := conds[CondSinksCurrent]; (s.Status == "False") != (tc.reason == blockedSinkBehind) || (s.Status == "False" && s.Reason != "Behind") {
				t.Errorf("AuditSinksCurrent %+v", s)
			}
			if s := conds[CondSigned]; (s.Status == "False") != (tc.reason == blockedUnsigned) {
				t.Errorf("AuditSigned %+v", s)
			}
		})
	}
}

// Files not yet past retention stay, and nothing is said blocked.
func TestPruneKeepsRecent(t *testing.T) {
	dir := t.TempDir()
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	l := open(t, dir, func(o *Options) { retained(o, c) })
	defer l.Close()
	aged(t, l, c, 40, 29*24*time.Hour)
	inst := filepath.Join(dir, "kigumi-0")
	before, _ := Files(inst)
	l.pruneWait()
	if after, _ := Files(inst); len(after) != len(before) {
		t.Errorf("%d files, then %d", len(before), len(after))
	}
	for _, r := range blockedReasons {
		if blockedBy(l, r) != 0 {
			t.Errorf("blocked %s", r)
		}
	}
}

// Files deleted from the start without a prune event are found when the
// log is verified as a whole, not when given as an export.
func TestVerifyWholeFindsMissingStart(t *testing.T) {
	dir := t.TempDir()
	l := open(t, dir, func(o *Options) { o.SegmentSize = 2048 })
	for range 40 {
		if err := l.Write(context.Background(), restart("catalog")); err != nil {
			t.Fatal(err)
		}
	}
	l.Close()
	files, _ := Files(filepath.Join(dir, "kigumi-0"))
	if err := os.Remove(files[0]); err != nil {
		t.Fatal(err)
	}
	r := verify(t, dir)
	if !r.OK() {
		t.Fatalf("as given: %v", r.Problems)
	}
	r.RequireWhole()
	if r.OK() || !strings.Contains(r.Problems[0], "no core.audit.prune event") {
		t.Errorf("as a whole: %v", r.Problems)
	}
}
