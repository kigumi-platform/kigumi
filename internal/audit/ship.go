package audit

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi/spec/audit"
)

// Sinks keep the log somewhere else as well (audit-sink.v1). Each sink is
// sent the log in order, from its first event, by a shipper of its own that
// keeps how far the sink has taken it (its cursor) in the log's directory:
// a sink that is down or slow falls behind, and catches up, without holding
// up the log or the other sinks. An event is never skipped; one may be sent
// again, after a crash between the sink taking it and the cursor being
// kept.

// Sink is where a shipper sends the log.
type Sink struct {
	// Name names the sink, such as its plugin; it names the cursor file.
	Name string
	// Send keeps a batch, returning nil only once it is kept.
	Send func(ctx context.Context, b Batch) error
	// MaxDelay, when set, makes Ready fail while the oldest event the sink
	// has not taken is older: an action that must be recorded is then
	// refused, as for a log that cannot write.
	MaxDelay time.Duration
	// BatchWait is how long to wait for more events before sending fewer
	// than a full batch: a sink that keeps each batch as one object wants
	// fewer, bigger ones. 0 sends at once.
	BatchWait time.Duration
}

// Batch is events of one instance, in seq order with no gap: the lines of
// the log as written.
type Batch struct {
	Instance string            `json:"instance"`
	First    uint64            `json:"first"`
	Last     uint64            `json:"last"`
	Events   []json.RawMessage `json:"events"`
	// Keys are the public keys, PEM, of the checkpoints among Events, by
	// key id.
	Keys map[string]string `json:"keys,omitempty"`
	// Log says how core keeps its own log, for a sink to show.
	Log *BatchLog `json:"log,omitempty"`
}

// BatchLog is how core keeps the log a batch is from.
type BatchLog struct {
	// RetentionDays is audit.retentionDays; 0 keeps the whole log.
	RetentionDays int `json:"retentionDays"`
	// Holds are the active legal holds, which a sink keeps what they
	// cover for, as core does. Each change is an event, so the batch that
	// holds it brings the holds as they are after it.
	Holds []audit.Hold `json:"holds"`
	// HoldsAt is when they were read, by the clock of what replicas share:
	// a sink keeps the latest it was sent.
	HoldsAt time.Time `json:"holdsAt,omitzero"`
}

// Batches are at most shipBatch events and about shipBytes.
const (
	shipBatch = 500
	shipBytes = 4 << 20
)

// How long a send may take, and how long a shipper waits after a failed
// one: twice as long each time, up to shipRetryMax. Variables for tests.
var (
	shipTimeout  = 30 * time.Second
	shipRetryMin = time.Second
	shipRetryMax = time.Minute
	// shipPoll is how often a shipper looks for events without being told
	// of them.
	shipPoll = 5 * time.Second
	// shipDrain is how long Close gives the shippers to send what is left,
	// the stop checkpoint included, batchWait or not.
	shipDrain = 10 * time.Second
)

// cursorsDir holds a cursor file per sink in the instance's directory.
const cursorsDir = "sinks"

var sinkName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)

// shipper sends the log to one sink.
type shipper struct {
	l    *Log
	sink Sink
	kick chan struct{}

	mu     sync.Mutex
	cursor uint64    // the last seq the sink took
	behind time.Time // when the oldest event not taken was written; zero when none
	err    error     // the last send's error, nil after one went through
}

// Ship starts sending the log to sinks, until Close. Call it once.
func (l *Log) Ship(sinks ...Sink) error {
	seen := map[string]bool{}
	var ss []*shipper
	for _, s := range sinks {
		if !sinkName.MatchString(s.Name) || seen[s.Name] {
			return fmt.Errorf("audit: sink %q: a plugin's name, once", s.Name)
		}
		seen[s.Name] = true
		sh := &shipper{l: l, sink: s, kick: make(chan struct{}, 1)}
		c, err := sh.loadCursor()
		if err != nil {
			return err
		}
		sh.cursor = c
		ss = append(ss, sh)
	}
	l.mu.Lock()
	l.shippers = ss
	l.mu.Unlock()
	for _, sh := range ss {
		l.m.sinks.add(sh)
		l.shipping.Add(1)
		go func() {
			defer l.shipping.Done()
			sh.run()
		}()
	}
	return nil
}

// written tells the shippers that events are on disk.
func (l *Log) written(seq uint64) {
	l.durable.Store(seq)
	l.mu.Lock()
	ss := l.shippers
	l.mu.Unlock()
	for _, sh := range ss {
		select {
		case sh.kick <- struct{}{}:
		default:
		}
	}
}

// sinksReady returns why a sink holds up actions: it has not taken an
// event older than its MaxDelay.
func (l *Log) sinksReady() error {
	l.mu.Lock()
	ss := l.shippers
	l.mu.Unlock()
	now := l.now()
	for _, sh := range ss {
		if sh.sink.MaxDelay <= 0 {
			continue
		}
		sh.mu.Lock()
		behind, err := sh.behind, sh.err
		sh.mu.Unlock()
		if !behind.IsZero() && now.Sub(behind) > sh.sink.MaxDelay {
			msg := fmt.Sprintf("audit sink %s has not taken events for %s, more than its maxDelay %s", sh.sink.Name, now.Sub(behind).Round(time.Second), sh.sink.MaxDelay)
			if err != nil {
				msg += ": " + err.Error()
			}
			return errors.New(msg)
		}
	}
	return nil
}

func (sh *shipper) cursorFile() string {
	return filepath.Join(sh.l.dir, cursorsDir, sh.sink.Name+".json")
}

func (sh *shipper) loadCursor() (uint64, error) {
	data, err := os.ReadFile(sh.cursorFile())
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("audit: sink %s: %w", sh.sink.Name, err)
	}
	var c struct {
		Seq uint64 `json:"seq"`
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return 0, fmt.Errorf("audit: sink %s: %s: %v", sh.sink.Name, sh.cursorFile(), err)
	}
	return c.Seq, nil
}

// saveCursor keeps seq as the last event the sink took, so that it
// survives a crash: written aside, synced, then renamed over the old one.
func (sh *shipper) saveCursor(seq uint64) error {
	dir := filepath.Dir(sh.cursorFile())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := sh.cursorFile() + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, `{"seq":%d}`+"\n", seq)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, sh.cursorFile())
	}
	if err == nil {
		if d, derr := os.Open(dir); derr == nil {
			d.Sync()
			d.Close()
		}
	}
	return err
}

func (sh *shipper) run() {
	r := &reader{dir: sh.l.dir, keys: filepath.Join(sh.l.o.Dir, keysDir)}
	defer r.close()
	sh.ship(r)
	sh.drain(r)
}

// ship sends events as they are written until the log closes.
func (sh *shipper) ship(r *reader) {
	l := sh.l
	poll := time.NewTicker(shipPoll)
	defer poll.Stop()
	wait := time.Duration(0)
	failing := false
	for {
		if wait > 0 {
			select {
			case <-l.done:
				return
			case <-time.After(wait):
			}
		}
		sh.mu.Lock()
		from := sh.cursor + 1
		sh.mu.Unlock()
		durable := l.durable.Load()
		if from > durable {
			sh.setBehind(time.Time{}, nil)
			wait = 0
			select {
			case <-l.done:
				return
			case <-sh.kick:
			case <-poll.C:
			}
			continue
		}
		if sh.sink.BatchWait > 0 && durable-from+1 < shipBatch {
			// Let more come, unless the oldest has waited long enough.
			if t, err := r.timeOf(from); err == nil && l.now().Sub(t) < sh.sink.BatchWait {
				sh.setBehind(t, nil)
				select {
				case <-l.done:
					return
				case <-time.After(sh.sink.BatchWait - l.now().Sub(t)):
				}
				continue
			}
		}
		if r.f == nil {
			if first := r.first(); first > from {
				// Retention deleted files this sink never took, as when it
				// was added after: it starts at the oldest event kept, after
				// the gap the core.audit.prune event it will get explains.
				l.log.Warn("audit sink starts after events deleted for retention it never took", "sink", sh.sink.Name, "from", from, "first", first)
				sh.took(Batch{Last: first - 1})
				continue
			}
		}
		b, oldest, err := r.read(from, durable, l.o)
		if err != nil {
			l.log.Error("audit log cannot be read for a sink", "sink", sh.sink.Name, "from", from, "error", err)
			sh.fail(err)
			wait = retry(wait)
			continue
		}
		sh.setBehind(oldest, nil)
		ctx, cancel := context.WithTimeout(context.Background(), shipTimeout)
		err = sh.sink.Send(ctx, b)
		cancel()
		if err != nil {
			if !failing {
				l.log.Warn("audit sink did not take events; sending them again until it does", "sink", sh.sink.Name, "first", b.First, "last", b.Last, "error", err)
			}
			failing = true
			sh.fail(err)
			wait = retry(wait)
			continue
		}
		if failing {
			l.log.Info("audit sink takes events again", "sink", sh.sink.Name, "first", b.First)
		}
		failing, wait = false, 0
		sh.took(b)
	}
}

// drain sends what is left once the log is closed, the stop checkpoint
// included, without waiting for bigger batches: core may not start again
// on this disk. What the sink does not take within shipDrain waits in the
// log for the next start.
func (sh *shipper) drain(r *reader) {
	l := sh.l
	<-l.gone
	deadline := time.Now().Add(shipDrain)
	for {
		sh.mu.Lock()
		from := sh.cursor + 1
		sh.mu.Unlock()
		durable := l.durable.Load()
		if from > durable {
			return
		}
		left := time.Until(deadline)
		var b Batch
		err := context.DeadlineExceeded
		if left > 0 {
			if b, _, err = r.read(from, durable, l.o); err == nil {
				ctx, cancel := context.WithTimeout(context.Background(), min(shipTimeout, left))
				err = sh.sink.Send(ctx, b)
				cancel()
			}
		}
		if err != nil {
			l.log.Warn("audit sink did not take the last events before core stopped; they are sent when core starts again", "sink", sh.sink.Name, "first", from, "last", durable, "error", err)
			return
		}
		sh.took(b)
	}
}

// took moves the cursor past b, which the sink has.
func (sh *shipper) took(b Batch) {
	if err := sh.saveCursor(b.Last); err != nil {
		// The sink has them; they are sent again after a restart.
		sh.l.log.Error("audit sink cursor not kept", "sink", sh.sink.Name, "error", err)
	}
	sh.mu.Lock()
	sh.cursor, sh.err = b.Last, nil
	sh.mu.Unlock()
	sh.l.m.sinks.sent.WithLabelValues(sh.sink.Name).Add(float64(len(b.Events)))
}

func retry(d time.Duration) time.Duration {
	if d == 0 {
		return shipRetryMin
	}
	return min(2*d, shipRetryMax)
}

func (sh *shipper) setBehind(t time.Time, err error) {
	sh.mu.Lock()
	sh.behind = t
	if err != nil {
		sh.err = err
	}
	sh.mu.Unlock()
}

func (sh *shipper) fail(err error) {
	sh.mu.Lock()
	sh.err = err
	sh.mu.Unlock()
	sh.l.m.sinks.errors.WithLabelValues(sh.sink.Name).Inc()
}

// state is what the metrics say of the shipper.
func (sh *shipper) state(durable uint64, now time.Time) (lag uint64, delay time.Duration) {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if durable > sh.cursor {
		lag = durable - sh.cursor
	}
	if !sh.behind.IsZero() {
		delay = now.Sub(sh.behind)
	}
	return lag, delay
}

// reader reads the log's events by seq. The events of a file are those
// before the next file's first: a file a failed write could not be taken
// back from may hold, past its last whole event, lines that were never
// acknowledged, and the next file starts again from the seq after the
// last acknowledged one.
type reader struct {
	dir  string // the instance's files
	keys string // the public keys of checkpoints
	// Where the last read stopped, to go on from without reading the file
	// from its start: the file, the offset of the next line and its seq.
	f      *os.File
	name   string
	until  uint64 // the next file's first seq; 0 for the last file
	offset int64
	next   uint64
}

func (r *reader) close() {
	if r.f != nil {
		r.f.Close()
		r.f = nil
	}
}

var segmentName = regexp.MustCompile(`^(\d{20})(\.\d+)?\.jsonl$`)

// locate opens the file holding seq, positioned at the line of seq.
func (r *reader) locate(seq uint64) error {
	if r.f != nil && r.next == seq && (r.until == 0 || seq < r.until) {
		if r.until == 0 {
			// The file was the last; a newer one may have started since.
			if until, err := r.untilOf(r.name); err != nil {
				return err
			} else if until != 0 && seq >= until {
				return r.open(seq)
			} else {
				r.until = until
			}
		}
		return nil
	}
	return r.open(seq)
}

// untilOf is the first seq of the file after name, 0 when it is the last.
func (r *reader) untilOf(name string) (uint64, error) {
	segs, err := segments(r.dir)
	if err != nil {
		return 0, err
	}
	for i, s := range segs {
		if s == name && i+1 < len(segs) {
			return startOf(segs[i+1]), nil
		}
	}
	return 0, nil
}

// first is the seq of the oldest event the log keeps; 0 when it cannot
// tell.
func (r *reader) first() uint64 {
	segs, err := segments(r.dir)
	if err != nil || len(segs) == 0 {
		return 0
	}
	return startOf(segs[0])
}

func startOf(path string) uint64 {
	m := segmentName.FindStringSubmatch(filepath.Base(path))
	if m == nil {
		return 0
	}
	n, _ := strconv.ParseUint(m[1], 10, 64)
	return n
}

func (r *reader) open(seq uint64) error {
	r.close()
	segs, err := segments(r.dir)
	if err != nil {
		return err
	}
	for i, s := range segs {
		until := uint64(0)
		if i+1 < len(segs) {
			until = startOf(segs[i+1])
		}
		if startOf(s) > seq || (until != 0 && seq >= until) {
			continue
		}
		f, err := os.Open(s)
		if err != nil {
			return err
		}
		r.f, r.name, r.until, r.offset, r.next = f, s, until, 0, 0
		// Find seq's line.
		br := bufio.NewReaderSize(f, 64<<10)
		for {
			line, err := br.ReadBytes('\n')
			if err != nil {
				break
			}
			s, ok := seqOf(line)
			if !ok {
				break
			}
			if s == seq {
				r.next = seq
				return nil
			}
			r.offset += int64(len(line))
		}
	}
	r.close()
	return fmt.Errorf("event %d is not in the log", seq)
}

// lineHead is what the reader needs of an event.
type lineHead struct {
	Time    time.Time `json:"time"`
	Type    string    `json:"type"`
	Emitter struct {
		Seq uint64 `json:"seq"`
	} `json:"emitter"`
	Data struct {
		KeyID string `json:"keyId"`
	} `json:"data"`
}

func seqOf(line []byte) (uint64, bool) {
	var h lineHead
	if len(line) == 0 || line[len(line)-1] != '\n' || json.Unmarshal(line, &h) != nil || h.Emitter.Seq == 0 {
		return 0, false
	}
	return h.Emitter.Seq, true
}

// timeOf is when event seq was written.
func (r *reader) timeOf(seq uint64) (time.Time, error) {
	if err := r.locate(seq); err != nil {
		return time.Time{}, err
	}
	line, err := r.lineAt(r.offset)
	if err != nil {
		return time.Time{}, err
	}
	var h lineHead
	if err := json.Unmarshal(line, &h); err != nil {
		return time.Time{}, err
	}
	return h.Time, nil
}

func (r *reader) lineAt(off int64) ([]byte, error) {
	br := bufio.NewReader(io.NewSectionReader(r.f, off, 1<<40))
	line, err := br.ReadBytes('\n')
	if err != nil {
		return nil, fmt.Errorf("%s: event at %d cut short: %v", r.name, off, err)
	}
	return line, nil
}

// read reads the events from seq through at most last, as a batch, and
// when the first was written.
func (r *reader) read(seq, last uint64, o Options) (Batch, time.Time, error) {
	b := Batch{Instance: o.Instance, First: seq, Log: &BatchLog{RetentionDays: int(o.Retention / (24 * time.Hour)), Holds: []audit.Hold{}}}
	if o.Holds != nil {
		if holds, at, err := o.Holds(); err != nil {
			b.Log = nil // the sink goes on with those it has
		} else {
			b.Log.Holds, b.Log.HoldsAt = append(b.Log.Holds, holds...), at.UTC()
		}
	}
	var oldest time.Time
	size := 0
	for seq <= last && len(b.Events) < shipBatch && size < shipBytes {
		if err := r.locate(seq); err != nil {
			if len(b.Events) > 0 {
				break
			}
			return b, oldest, err
		}
		line, err := r.lineAt(r.offset)
		if err != nil {
			if len(b.Events) > 0 {
				break
			}
			return b, oldest, err
		}
		var h lineHead
		if err := json.Unmarshal(line, &h); err != nil || h.Emitter.Seq != seq {
			return b, oldest, fmt.Errorf("%s: expected event %d at %d", r.name, seq, r.offset)
		}
		if len(b.Events) == 0 {
			oldest = h.Time
		}
		if h.Type == checkpointType && h.Data.KeyID != "" {
			if b.Keys == nil {
				b.Keys = map[string]string{}
			}
			if _, ok := b.Keys[h.Data.KeyID]; !ok {
				pem, err := os.ReadFile(filepath.Join(r.keys, h.Data.KeyID+".pem"))
				if err != nil {
					return b, oldest, fmt.Errorf("checkpoint %d: key %s: %v", seq, h.Data.KeyID, err)
				}
				b.Keys[h.Data.KeyID] = string(pem)
			}
		}
		b.Events = append(b.Events, json.RawMessage(bytes.TrimSuffix(line, []byte("\n"))))
		size += len(line)
		b.Last = seq
		r.offset += int64(len(line))
		seq++
		r.next = seq
	}
	return b, oldest, nil
}

// sinkMetrics are the shippers' metrics.
type sinkMetrics struct {
	l      *Log
	mu     sync.Mutex
	list   []*shipper
	sent   *prometheus.CounterVec
	errors *prometheus.CounterVec
	lag    *prometheus.Desc
	delay  *prometheus.Desc
}

func newSinkMetrics(l *Log) *sinkMetrics {
	return &sinkMetrics{
		l: l,
		sent: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_audit_sink_events_total",
			Help: "Audit events a sink took, by sink.",
		}, []string{"sink"}),
		errors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_audit_sink_errors_total",
			Help: "Sends of audit events to a sink that failed and are tried again, by sink.",
		}, []string{"sink"}),
		lag: prometheus.NewDesc("kigumi_audit_sink_lag_events",
			"Audit events in the log a sink has not taken yet, by sink.", []string{"sink"}, nil),
		delay: prometheus.NewDesc("kigumi_audit_sink_delay_seconds",
			"How long ago the oldest audit event a sink has not taken was written, by sink; 0 when it has them all.", []string{"sink"}, nil),
	}
}

func (m *sinkMetrics) add(sh *shipper) {
	m.mu.Lock()
	m.list = append(m.list, sh)
	m.mu.Unlock()
}

func (m *sinkMetrics) Describe(ch chan<- *prometheus.Desc) {
	m.sent.Describe(ch)
	m.errors.Describe(ch)
	ch <- m.lag
	ch <- m.delay
}

func (m *sinkMetrics) Collect(ch chan<- prometheus.Metric) {
	m.sent.Collect(ch)
	m.errors.Collect(ch)
	m.mu.Lock()
	list := m.list
	m.mu.Unlock()
	durable, now := m.l.durable.Load(), m.l.now()
	for _, sh := range list {
		lag, delay := sh.state(durable, now)
		ch <- prometheus.MustNewConstMetric(m.lag, prometheus.GaugeValue, float64(lag), sh.sink.Name)
		ch <- prometheus.MustNewConstMetric(m.delay, prometheus.GaugeValue, delay.Seconds(), sh.sink.Name)
	}
}
