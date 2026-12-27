package audit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"kigumi.sadman.xyz/kigumi/spec/audit"
)

func init() {
	shipRetryMin, shipRetryMax, shipPoll = 10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond
}

// memSink keeps what it is sent; fail makes it refuse.
type memSink struct {
	mu      sync.Mutex
	batches []Batch
	seqs    []uint64
	keys    map[string]string
	fail    error
}

func (m *memSink) send(_ context.Context, b Batch) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return m.fail
	}
	if b.Last-b.First+1 != uint64(len(b.Events)) {
		return fmt.Errorf("batch %d-%d of %d events", b.First, b.Last, len(b.Events))
	}
	m.batches = append(m.batches, b)
	for i, raw := range b.Events {
		var h lineHead
		if err := json.Unmarshal(raw, &h); err != nil || h.Emitter.Seq != b.First+uint64(i) {
			return fmt.Errorf("event %d of batch %d: seq %d", i, b.First, h.Emitter.Seq)
		}
		m.seqs = append(m.seqs, h.Emitter.Seq)
	}
	for k, v := range b.Keys {
		if m.keys == nil {
			m.keys = map[string]string{}
		}
		m.keys[k] = v
	}
	return nil
}

func (m *memSink) setFail(err error) {
	m.mu.Lock()
	m.fail = err
	m.mu.Unlock()
}

func (m *memSink) taken() []uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]uint64(nil), m.seqs...)
}

// waitFor waits until cond holds.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("waited for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// contiguous reports whether seqs are 1..n, each once.
func contiguous(seqs []uint64, n uint64) bool {
	if uint64(len(seqs)) != n {
		return false
	}
	for i, s := range seqs {
		if s != uint64(i)+1 {
			return false
		}
	}
	return true
}

// Every event reaches the sink, in order, checkpoints with their keys; a
// restart goes on from the cursor, sending nothing twice.
func TestShipEverything(t *testing.T) {
	dir := t.TempDir()
	l := open(t, dir, func(o *Options) { o.SegmentSize = 2048; o.CheckpointEvery = 5 })
	sink := &memSink{}
	if err := l.Ship(Sink{Name: "audit-sink-test", Send: sink.send}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for range 40 {
		if err := l.Write(ctx, restart("catalog")); err != nil {
			t.Fatal(err)
		}
	}
	n := l.durable.Load()
	waitFor(t, "every event", func() bool { return len(sink.taken()) >= int(n) })
	l.Close() // writes a stop checkpoint, which may be sent before it ends
	if got := sink.taken(); len(got) < int(n) || !contiguous(got, uint64(len(got))) {
		t.Fatalf("taken %v, want 1..%d at least", got, n)
	}
	keys, _ := PublicKeys(dir)
	if len(sink.keys) != 1 || len(keys) != 1 {
		t.Fatalf("keys sent %v, log %v", sink.keys, keys)
	}
	if files, _ := Files(filepath.Join(dir, "kigumi-0")); len(files) < 3 {
		t.Errorf("%d files: want several, read across", len(files))
	}

	l = open(t, dir, func(o *Options) { o.SegmentSize = 2048 })
	defer l.Close()
	if err := l.Ship(Sink{Name: "audit-sink-test", Send: sink.send}); err != nil {
		t.Fatal(err)
	}
	all := l.durable.Load()
	waitFor(t, "the rest", func() bool { return len(sink.taken()) >= int(all) })
	if !contiguous(sink.taken(), all) {
		t.Errorf("after restart taken %v, want 1..%d", sink.taken(), all)
	}
}

// A sink that refuses falls behind without losing anything, holds actions
// up past its MaxDelay, and catches up; another sink is not held up.
func TestShipRetriesAndMaxDelay(t *testing.T) {
	now := time.Now()
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	l := open(t, t.TempDir(), func(o *Options) { o.Now = clock })
	defer l.Close()
	down, up := &memSink{}, &memSink{}
	down.setFail(errors.New("connection refused"))
	if err := l.Ship(Sink{Name: "down", Send: down.send, MaxDelay: time.Minute}, Sink{Name: "up", Send: up.send}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for range 3 {
		l.Write(ctx, restart("catalog"))
	}
	n := l.durable.Load()
	waitFor(t, "the other sink", func() bool { return len(up.taken()) == int(n) })
	waitFor(t, "a failed send", func() bool { return testutil.ToFloat64(l.m.sinks.errors.WithLabelValues("down")) > 1 })
	if err := l.Ready(); err != nil {
		t.Fatalf("within maxDelay: %v", err)
	}
	mu.Lock()
	now = now.Add(2 * time.Minute)
	mu.Unlock()
	if err := l.Ready(); err == nil || !strings.Contains(err.Error(), "audit sink down") || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("past maxDelay: %v", err)
	}
	if got := lagOf(l, "down"); got != n {
		t.Errorf("lag %v, want %d", got, n)
	}
	down.setFail(nil)
	waitFor(t, "catching up", func() bool { return len(down.taken()) == int(n) })
	waitFor(t, "ready", func() bool { return l.Ready() == nil })
	if !contiguous(down.taken(), n) {
		t.Errorf("taken %v", down.taken())
	}
}

func lagOf(l *Log, sink string) uint64 {
	durable := l.durable.Load()
	for _, sh := range l.m.sinks.list {
		if sh.sink.Name == sink {
			lag, _ := sh.state(durable, l.now())
			return lag
		}
	}
	return 0
}

// BatchWait sends fewer, bigger batches.
func TestShipBatchWait(t *testing.T) {
	l := open(t, t.TempDir())
	defer l.Close()
	sink := &memSink{}
	l.Ship(Sink{Name: "s3", Send: sink.send, BatchWait: 300 * time.Millisecond})
	ctx := context.Background()
	for range 10 {
		l.Write(ctx, restart("catalog"))
		time.Sleep(5 * time.Millisecond)
	}
	n := l.durable.Load()
	waitFor(t, "every event", func() bool { return len(sink.taken()) == int(n) })
	sink.mu.Lock()
	batches := len(sink.batches)
	sink.mu.Unlock()
	if batches > 2 {
		t.Errorf("%d batches for %d events written within the wait", batches, n)
	}
}

// Close sends what is left, the stop checkpoint included, without
// waiting for a bigger batch; what a sink does not take in time is sent
// at the next start.
func TestShipDrainsOnClose(t *testing.T) {
	dir := t.TempDir()
	l := open(t, dir)
	sink := &memSink{}
	l.Ship(Sink{Name: "s3", Send: sink.send, BatchWait: time.Hour})
	ctx := context.Background()
	for range 5 {
		l.Write(ctx, restart("catalog"))
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	n := l.durable.Load()
	if got := sink.taken(); !contiguous(got, n) || uint64(len(got)) != n {
		t.Fatalf("taken %v of %d", got, n)
	}
	sink.mu.Lock()
	last := sink.batches[len(sink.batches)-1].Events
	sink.mu.Unlock()
	if !strings.Contains(string(last[len(last)-1]), `"reason":"stop"`) {
		t.Errorf("the stop checkpoint was not sent: %s", last[len(last)-1])
	}

	// A sink refusing at the close gets the rest at the next start.
	defer func(d time.Duration) { shipDrain = d }(shipDrain)
	shipDrain = 100 * time.Millisecond
	l = open(t, dir)
	sink.setFail(errors.New("down"))
	l.Ship(Sink{Name: "s3", Send: sink.send, BatchWait: time.Hour})
	l.Write(ctx, restart("catalog"))
	start := time.Now()
	l.Close()
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Close took %s with a sink down", d)
	}
	sink.setFail(nil)
	l = open(t, dir)
	defer l.Close()
	l.Ship(Sink{Name: "s3", Send: sink.send})
	m := l.durable.Load()
	waitFor(t, "the rest at the next start", func() bool { return uint64(len(sink.taken())) >= m })
	if got := sink.taken(); !contiguous(got, m) {
		t.Errorf("taken %v of %d", got, m)
	}
}

// The events of a file are those before the next file's first: lines a
// failed write left past the last acknowledged event are not sent.
func TestReaderSkipsUnacknowledged(t *testing.T) {
	dir := t.TempDir()
	line := func(seq int, tag string) string {
		return fmt.Sprintf(`{"time":"2026-01-01T00:00:00Z","type":"x","emitter":{"seq":%d},"data":{"tag":%q}}`+"\n", seq, tag)
	}
	var a, b strings.Builder
	for i := 1; i <= 5; i++ {
		a.WriteString(line(i, "a"))
	}
	a.WriteString(line(6, "never acknowledged"))
	a.WriteString(`{"time":"2026-01-01T00:00:00Z","ty`)
	for i := 6; i <= 8; i++ {
		b.WriteString(line(i, "b"))
	}
	os.WriteFile(filepath.Join(dir, fmt.Sprintf("%020d.jsonl", 1)), []byte(a.String()), 0o600)
	os.WriteFile(filepath.Join(dir, fmt.Sprintf("%020d.jsonl", 6)), []byte(b.String()), 0o600)
	r := &reader{dir: dir}
	defer r.close()
	batch, _, err := r.read(1, 8, Options{Instance: "i", Retention: 400 * 24 * time.Hour, Holds: func() ([]audit.Hold, time.Time, error) {
		return []audit.Hold{{ID: "matter-1", Reason: "r"}}, time.Unix(5, 0), nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	// Each batch says how core keeps its log, for the sink to show.
	if batch.Log == nil || batch.Log.RetentionDays != 400 || len(batch.Log.Holds) != 1 || batch.Log.Holds[0].ID != "matter-1" {
		t.Errorf("log %+v", batch.Log)
	}
	if batch.First != 1 || batch.Last != 8 || len(batch.Events) != 8 {
		t.Fatalf("%d-%d, %d events", batch.First, batch.Last, len(batch.Events))
	}
	if !strings.Contains(string(batch.Events[5]), `"tag":"b"`) {
		t.Errorf("event 6 from the file left by the failed write: %s", batch.Events[5])
	}
	// Reading on from the middle finds its place again.
	r2 := &reader{dir: dir}
	defer r2.close()
	if b, _, err := r2.read(7, 8, Options{Instance: "i"}); err != nil || b.First != 7 || len(b.Events) != 2 {
		t.Errorf("from 7: %+v %v", b, err)
	}
	if _, _, err := r2.read(9, 9, Options{Instance: "i"}); err == nil {
		t.Error("an event past the log was read")
	}
}

// A sink's name names its cursor file: once, and a plugin's name.
func TestShipNames(t *testing.T) {
	l := open(t, t.TempDir())
	defer l.Close()
	noop := func(context.Context, Batch) error { return nil }
	for _, ss := range [][]Sink{{{Name: "../x", Send: noop}}, {{Name: "a", Send: noop}, {Name: "a", Send: noop}}} {
		if err := l.Ship(ss...); err == nil {
			t.Errorf("%v taken", ss)
		}
	}
}
