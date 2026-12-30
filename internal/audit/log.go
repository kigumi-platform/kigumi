// Package audit is core's audit trail: the events of spec/audit, written to
// a log on disk before anything else sees them. The log is append-only
// files of JSON lines, one directory per core instance, each event chained
// to the one before by hash and every so often signed (a checkpoint), so a
// changed, removed or reordered event is found by Verify.
//
// Write returns once the event is on disk (fsync), so an action that must
// not go unrecorded can be refused when the log cannot take its event:
// Ready says whether it can.
package audit

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi/spec"
	"kigumi.sadman.xyz/kigumi/spec/audit"
)

// Emitter is core's name as the writer of its events.
const Emitter = "core"

// Options configures a Log.
type Options struct {
	// Dir holds the log; the instance's events go in Dir/<Instance>.
	Dir string
	// Instance names this core among its replicas, such as its host name.
	Instance string
	// SegmentSize starts a new file once one grows past it.
	SegmentSize int64
	// MaxSize, when set, is how much the log may hold: past it, Write
	// refuses events and Ready says why.
	MaxSize int64
	// KeyFile holds the Ed25519 key checkpoints are signed with, PKCS #8
	// PEM; "" makes and keeps one in Dir.
	KeyFile string
	// CheckpointEvery signs a checkpoint after so many events, and
	// CheckpointInterval after so long when any were written.
	CheckpointEvery    int
	CheckpointInterval time.Duration
	// Retention, when set, deletes the oldest files once their events are
	// older, every sink took them and a checkpoint signs them, unless a
	// legal hold Holds answers covers one of their events.
	Retention time.Duration
	// Holds answers the active legal holds and when they were read; nil is
	// none. Sinks get them with each batch, and retention keeps the files
	// they cover. While it fails, retention deletes nothing, and batches
	// say nothing of holds.
	Holds func() ([]audit.Hold, time.Time, error)
	// pruneByHand leaves pruning to pruneNow, for tests that look at the
	// files before it.
	pruneByHand bool
	// Logger takes core's own warnings about the log; nil discards them.
	Logger *slog.Logger
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// Record is what the one writing an event knows of it; Write makes it an
// event.
type Record struct {
	Type    string
	Outcome string
	Reason  string
	// Severity raises the type's, such as for a denial; "" keeps it.
	Severity string
	Actor    audit.Actor
	Resource *audit.Resource
	Source   *audit.Source
	Request  *audit.Request
	Data     map[string]any
	// Changes are the fields the action changed, as the type declares
	// them; CorrelationID ties the event to others of the same action.
	Changes       []audit.Change
	CorrelationID string
	// Declared is the type as a plugin's manifest declares it, for an
	// event a plugin reports; nil looks Type up in the contracts.
	Declared *spec.AuditType
	// Reporter is the plugin that reported the event, "" for core's own.
	Reporter string
}

// ErrClosed is Write's error after Close.
var ErrClosed = errors.New("audit log closed")

// writeTimeout bounds how long Write waits for its event to reach the disk.
const writeTimeout = 5 * time.Second

// maxBatch is how many events one write and fsync take at most.
const maxBatch = 256

// Log is one instance's audit log. It is safe for concurrent use.
type Log struct {
	o    Options
	dir  string
	key  ed25519.PrivateKey
	kid  string
	log  *slog.Logger
	now  func() time.Time
	reqs chan *pending
	done chan struct{} // closed by Close
	gone chan struct{} // closed by run as it ends
	stop sync.Once
	m    *metrics

	// Held by the writer goroutine only, except as noted.
	f       *os.File
	segSize int64
	seq     uint64
	prev    string
	since   int       // events since the last checkpoint
	lastCP  time.Time // when the last checkpoint was signed
	signed  uint64    // the seq the last checkpoint signs
	pruned  time.Time // when prune last looked; zero to look at once

	// failWrite, set by tests, fails the next writes as a disk would.
	failWrite func() error
	// pruneNow has the writer prune at once, for tests.
	pruneNow chan chan struct{}

	// durable is the seq of the last event on disk; shippers send the
	// log to sinks (see ship.go), and Close waits for them.
	durable  atomic.Uint64
	shippers []*shipper // guarded by mu
	shipping sync.WaitGroup

	mu       sync.Mutex // guards total and failure, read by Ready
	total    int64
	failure  error
	closeErr error
	// unsigned is when the oldest event no checkpoint signs yet was
	// written, zero when every one is signed; blocked is why files past
	// retention are kept, "" when none are. Guarded by mu, for Conditions.
	unsigned time.Time
	blocked  string
	// conds are the last conditions Conditions answered, by type, for
	// their lastTransitionTime.
	conds map[string]Condition
}

// pending is events handed to the writer, all written or none, or a
// checkpoint (a reason and no event), which the writer makes as it writes
// it.
type pending struct {
	recs       []*audit.Event
	checkpoint string
	done       chan error
}

// Open opens the instance's log, making it if need be, and carries on its
// chain from the last event in it. A last line cut short, as by a crash
// mid-write, was never acknowledged and is dropped.
func Open(o Options) (*Log, error) {
	if o.Instance == "" || strings.ContainsAny(o.Instance, `/\`) || o.Instance == "." || o.Instance == ".." {
		return nil, fmt.Errorf("audit: instance %q: a name, without slashes", o.Instance)
	}
	l := &Log{
		o: o, dir: filepath.Join(o.Dir, o.Instance), log: o.Logger, now: o.Now,
		reqs: make(chan *pending, 1024), done: make(chan struct{}), gone: make(chan struct{}), m: newMetrics(),
		pruneNow: make(chan chan struct{}),
	}
	l.m.sinks = newSinkMetrics(l)
	l.m.log = l
	l.m.maxBytes.Set(float64(o.MaxSize))
	if l.log == nil {
		l.log = slog.New(slog.DiscardHandler)
	}
	if l.now == nil {
		l.now = time.Now
	}
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return nil, fmt.Errorf("audit: %w", err)
	}
	var err error
	if l.key, l.kid, err = loadKey(o.KeyFile, o.Dir); err != nil {
		return nil, fmt.Errorf("audit: signing key: %w", err)
	}
	if err := l.recover(); err != nil {
		return nil, fmt.Errorf("audit: %w", err)
	}
	l.lastCP = l.now()
	// A checkpoint as the log opens marks every start in the chain, so a
	// stretch written while this core was not the one writing stands out.
	if err := l.writeBatch([]*pending{{checkpoint: "start"}}); err != nil {
		l.closeFile()
		return nil, fmt.Errorf("audit: %w", err)
	}
	go l.run()
	return l, nil
}

// segments lists the log's files, oldest first.
func segments(dir string) ([]string, error) {
	names, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		return nil, err
	}
	slices.Sort(names) // named by their first seq, zero-padded
	return names, nil
}

func (l *Log) recover() error {
	segs, err := segments(l.dir)
	if err != nil {
		return err
	}
	var total int64
	for _, s := range segs {
		st, err := os.Stat(s)
		if err != nil {
			return err
		}
		total += st.Size()
	}
	l.total = total
	if len(segs) == 0 {
		return l.newSegment(1)
	}
	last := segs[len(segs)-1]
	f, err := os.OpenFile(last, os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		f.Close()
		return err
	}
	keep := bytes.LastIndexByte(data, '\n') + 1
	if keep < len(data) {
		l.log.Warn("audit log ends in a part of an event, as after a crash while writing it; dropping it, it was never acknowledged", "file", last, "bytes", len(data)-keep)
		if err := f.Truncate(int64(keep)); err != nil {
			f.Close()
			return err
		}
		l.total -= int64(len(data) - keep)
		data = data[:keep]
	}
	if len(data) == 0 && len(segs) > 1 {
		// An empty newest file, as when a crash came right after it was
		// made: the chain goes on from the file before.
		f.Close()
		os.Remove(last)
		segs = segs[:len(segs)-1]
		last = segs[len(segs)-1]
		if f, err = os.OpenFile(last, os.O_RDWR|os.O_APPEND, 0o600); err != nil {
			return err
		}
		if data, err = io.ReadAll(f); err != nil {
			f.Close()
			return err
		}
	}
	if lines := bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n")); len(data) > 0 {
		var e struct {
			Emitter audit.Emitter `json:"emitter"`
			Hash    string        `json:"hash"`
		}
		if err := json.Unmarshal(lines[len(lines)-1], &e); err != nil {
			f.Close()
			return fmt.Errorf("%s: last event: %v", last, err)
		}
		l.seq, l.prev = e.Emitter.Seq, e.Hash
	}
	l.f, l.segSize = f, int64(len(data))
	return nil
}

// newSegment starts the file whose first event is seq.
func (l *Log) newSegment(seq uint64) error {
	name := filepath.Join(l.dir, fmt.Sprintf("%020d.jsonl", seq))
	f, err := os.OpenFile(name, os.O_RDWR|os.O_APPEND|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		// A file a failed write could not be taken back from starts at
		// seq too; this one sorts after it.
		name = filepath.Join(l.dir, fmt.Sprintf("%020d.%d.jsonl", seq, time.Now().UnixNano()))
		f, err = os.OpenFile(name, os.O_RDWR|os.O_APPEND|os.O_CREATE|os.O_EXCL, 0o600)
	}
	if err != nil {
		return err
	}
	if d, err := os.Open(l.dir); err == nil {
		d.Sync() // the new file's name must survive a crash too
		d.Close()
	}
	if l.f != nil {
		l.f.Close()
	}
	l.f, l.segSize = f, 0
	return nil
}

func (l *Log) closeFile() {
	if l.f != nil {
		l.f.Close()
		l.f = nil
	}
}

// Write records r and returns once it is on disk, or why it is not. The
// event's type must be one a contract declares, or r.Declared, and its
// data what the type's schema allows.
func (l *Log) Write(ctx context.Context, r Record) error {
	return l.WriteAll(ctx, r)
}

// WriteAll writes rs as Write does one, all or none: when one is not a
// valid event, or the log cannot take them, none is written.
func (l *Log) WriteAll(ctx context.Context, rs ...Record) error {
	es := make([]*audit.Event, len(rs))
	for i, r := range rs {
		e, err := l.event(r)
		if err != nil {
			l.m.invalid.Inc()
			if len(rs) > 1 {
				err = fmt.Errorf("event %d: %w", i, err)
			}
			return err
		}
		es[i] = e
	}
	if err := l.Ready(); err != nil {
		l.m.refused.Inc()
		return err
	}
	p := &pending{recs: es, done: make(chan error, 1)}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	select {
	case l.reqs <- p:
	case <-l.done:
		return ErrClosed
	case <-ctx.Done():
		l.m.refused.Inc()
		return errors.New("audit log too busy: the event was not recorded")
	}
	select {
	case err := <-p.done:
		return err
	case <-ctx.Done():
		// It may still reach the disk; the caller must not count on it.
		return errors.New("audit log too slow: the event may not be recorded")
	}
}

// Check returns why r would not be written, nil when it would be but for
// the log's state.
func (l *Log) Check(r Record) error {
	_, err := l.event(r)
	return err
}

// event checks r and makes it an event, but for its place in the chain.
func (l *Log) event(r Record) (*audit.Event, error) {
	t, ok := spec.ContractAuditType(r.Type)
	if r.Declared != nil {
		t, ok = *r.Declared, r.Declared.Type == r.Type
	}
	if !ok {
		return nil, fmt.Errorf("audit: type %q is declared by no contract", r.Type)
	}
	if !slices.Contains(audit.Outcomes, r.Outcome) {
		return nil, fmt.Errorf("audit: %s: outcome %q", r.Type, r.Outcome)
	}
	sev := t.Severity
	if r.Severity != "" {
		if slices.Index(audit.Severities, r.Severity) < slices.Index(audit.Severities, t.Severity) {
			return nil, fmt.Errorf("audit: %s: severity %s is below the type's %s", r.Type, r.Severity, t.Severity)
		}
		sev = r.Severity
	}
	if err := checkData(t, r.Data); err != nil {
		return nil, fmt.Errorf("audit: %s: %w", r.Type, err)
	}
	changes, err := t.FitChanges(r.Changes)
	if err != nil {
		return nil, fmt.Errorf("audit: %s: %w", r.Type, err)
	}
	if r.CorrelationID != "" && !audit.CorrelationID.MatchString(r.CorrelationID) {
		return nil, fmt.Errorf("audit: %s: correlationId %q: 1 to 256 letters, digits and . _ : ~ / -", r.Type, r.CorrelationID)
	}
	activity := t.Activity
	if activity == "" {
		activity = "other"
	}
	return &audit.Event{
		SchemaVersion: audit.SchemaVersion, ID: newULID(l.now()), Time: l.now().UTC(),
		Type: r.Type, Class: t.Class, Activity: activity, Outcome: r.Outcome, Severity: sev, Reason: r.Reason,
		CorrelationID: r.CorrelationID, Actor: r.Actor, Resource: r.Resource, Source: r.Source, Request: r.Request,
		Data: r.Data, Changes: changes,
		Emitter: audit.Emitter{Reporter: r.Reporter},
	}, nil
}

// Ready returns nil when Write can take events, else why not: the last
// write failed and the disk has not taken one since, the log holds
// MaxSize, or a sink with a MaxDelay is further behind.
func (l *Log) Ready() error {
	if err := l.logReady(); err != nil {
		return err
	}
	return l.sinksReady()
}

func (l *Log) logReady() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failure != nil {
		return fmt.Errorf("audit log cannot write: %w", l.failure)
	}
	if l.o.MaxSize > 0 && l.total >= l.o.MaxSize {
		return fmt.Errorf("audit log is full: it holds %d bytes, audit.maxSize %d", l.total, l.o.MaxSize)
	}
	return nil
}

func (l *Log) run() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case p := <-l.reqs:
			batch := []*pending{p}
		more:
			for len(batch) < maxBatch {
				select {
				case p := <-l.reqs:
					batch = append(batch, p)
				default:
					break more
				}
			}
			err := l.writeBatch(batch)
			for _, p := range batch {
				p.done <- err
			}
		case ack := <-l.pruneNow:
			l.prune()
			close(ack)
		case <-tick.C:
			// A log that failed to write tries again, by signing a
			// checkpoint, and takes events once it could.
			if l.failing() {
				if err := l.writeBatch([]*pending{{checkpoint: "recover"}}); err == nil {
					l.log.Info("audit log writes again")
				}
				continue
			}
			if l.since > 0 && l.o.CheckpointInterval > 0 && l.now().Sub(l.lastCP) >= l.o.CheckpointInterval {
				if err := l.writeBatch([]*pending{{checkpoint: "interval"}}); err != nil {
					l.log.Error("audit checkpoint not written", "error", err)
				}
			}
			if !l.o.pruneByHand && l.now().Sub(l.pruned) >= pruneEvery {
				l.pruned = l.now()
				l.prune()
			}
		case <-l.done:
			// Take what was handed over before Close, then sign the end.
		drain:
			for {
				select {
				case p := <-l.reqs:
					p.done <- l.writeBatch([]*pending{p})
				default:
					break drain
				}
			}
			l.closeErr = l.writeBatch([]*pending{{checkpoint: "stop"}})
			l.closeFile()
			close(l.gone)
			return
		}
	}
}

func (l *Log) failing() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.failure != nil
}

// writeBatch chains the events, adds a checkpoint when one is due, writes
// them and syncs the file. On a failure it takes back what it wrote, so the
// file and the chain stay as they were.
func (l *Log) writeBatch(batch []*pending) error {
	start := time.Now()
	seq, prev, since, size := l.seq, l.prev, l.since, l.segSize
	var buf bytes.Buffer
	var counted []*audit.Event
	add := func(e *audit.Event) error {
		l.seq++
		e.Emitter = audit.Emitter{Name: Emitter, Instance: l.o.Instance, Seq: l.seq, Reporter: e.Emitter.Reporter}
		raw, err := audit.Seal(e, l.prev)
		if err != nil {
			return err
		}
		l.prev = e.Hash
		buf.Write(raw)
		buf.WriteByte('\n')
		counted = append(counted, e)
		return nil
	}
	err := func() error {
		if l.f == nil {
			if err := l.newSegment(l.seq + 1); err != nil {
				return err
			}
			size = 0
		}
		for _, p := range batch {
			if p.checkpoint != "" {
				if err := add(l.checkpoint(p.checkpoint)); err != nil {
					return err
				}
				l.since = 0
				continue
			}
			for _, e := range p.recs {
				if err := add(e); err != nil {
					return err
				}
				l.since++
				if l.o.CheckpointEvery > 0 && l.since >= l.o.CheckpointEvery {
					if err := add(l.checkpoint("count")); err != nil {
						return err
					}
					l.since = 0
				}
			}
		}
		if l.failWrite != nil {
			if err := l.failWrite(); err != nil {
				// As a disk that took half the batch.
				l.f.Write(buf.Bytes()[:buf.Len()/2])
				return err
			}
		}
		if _, err := l.f.Write(buf.Bytes()); err != nil {
			return err
		}
		return l.f.Sync()
	}()
	if err != nil {
		if l.f != nil {
			if terr := l.f.Truncate(size); terr != nil {
				// The file holds a part of the batch it cannot take back:
				// start a new one, after the last event that was whole.
				l.log.Error("audit log could not take back a failed write; starting a new file", "error", terr)
				l.closeFile()
			}
		}
		l.seq, l.prev, l.since, l.segSize = seq, prev, since, size
		l.m.writeErrors.Inc()
		l.setFailure(err)
		l.log.Error("audit events not written", "events", len(batch), "error", err)
		return fmt.Errorf("audit log: %w", err)
	}
	l.segSize += int64(buf.Len())
	l.mu.Lock()
	l.total += int64(buf.Len())
	l.failure = nil
	total := l.total
	switch {
	case l.since == 0:
		l.unsigned = time.Time{}
	case l.unsigned.IsZero():
		l.unsigned = l.now()
	}
	l.mu.Unlock()
	l.m.bytes.Set(float64(total))
	l.m.writeSeconds.Observe(time.Since(start).Seconds())
	l.written(l.seq)
	for _, e := range counted {
		l.m.events.WithLabelValues(e.Type, e.Outcome).Inc()
		if e.Type == checkpointType {
			l.lastCP = l.now()
			l.m.checkpointTime.Set(float64(l.lastCP.Unix()))
			seq, _ := e.Data["seq"].(int64)
			l.signed = uint64(seq)
		}
	}
	if l.o.SegmentSize > 0 && l.segSize >= l.o.SegmentSize {
		if err := l.newSegment(l.seq + 1); err != nil {
			// The next batch tries again; this one is safely written.
			l.log.Error("audit log could not start a new file", "error", err)
			l.closeFile()
		}
	}
	return nil
}

func (l *Log) setFailure(err error) {
	l.mu.Lock()
	l.failure = err
	l.mu.Unlock()
}

// Close writes the events handed over, signs a last checkpoint and closes
// the log.
func (l *Log) Close() error {
	l.stop.Do(func() { close(l.done) })
	<-l.gone
	l.shipping.Wait()
	return l.closeErr
}

// Dir is the directory of this instance's files.
func (l *Log) Dir() string { return l.dir }

// readLines calls fn with each line of the log's files, oldest first.
func readLines(files []string, fn func(file string, line int, raw []byte) error) error {
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			return err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64*1024), 16<<20)
		n := 0
		for sc.Scan() {
			n++
			if err := fn(name, n, sc.Bytes()); err != nil {
				f.Close()
				return err
			}
		}
		err = sc.Err()
		f.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}
