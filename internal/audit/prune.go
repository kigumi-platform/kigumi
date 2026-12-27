package audit

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"time"

	"kigumi.sadman.xyz/kigumi/spec/audit"
)

// pruneType is the event core writes before deleting files past retention.
const pruneType = "core.audit.prune"

// pruneEvery is how often the writer looks for files past retention.
const pruneEvery = 10 * time.Minute

// Why files past retention are kept, as kigumi_audit_prune_blocked says.
const (
	blockedHold        = "hold"          // a legal hold covers one of their events
	blockedSinkBehind  = "sink_behind"   // a sink has not taken their events
	blockedUnsigned    = "unsigned"      // no checkpoint signs them yet
	blockedHoldsUnread = "holds_unknown" // the legal holds cannot be read, so one may cover them
)

var blockedReasons = []string{blockedHold, blockedHoldsUnread, blockedSinkBehind, blockedUnsigned}

// head is the first event of a file, as prune reads it.
type head struct {
	Time     time.Time `json:"time"`
	PrevHash string    `json:"prevHash"`
}

// prune deletes the oldest files whose events are all older than
// Options.Retention, as long as every sink took them, a checkpoint signs
// them and no legal hold covers any of them, or could while they cannot be
// read. It deletes from the oldest on and stops at
// the first file it must keep, so the log stays one chain from its first
// event; that chain then starts after a gap, which the core.audit.prune
// event written before the deletion explains to Verify. The newest file,
// the one written to, is never deleted. Run by the writer.
func (l *Log) prune() {
	if l.o.Retention <= 0 {
		return
	}
	segs, err := segments(l.dir)
	if err != nil {
		l.log.Error("audit log files cannot be listed for retention", "error", err)
		return
	}
	cutoff := l.now().Add(-l.o.Retention)
	shipped := l.shipped()
	var holds []audit.Hold
	var unread error
	if l.o.Holds != nil {
		holds, _, unread = l.o.Holds()
	}
	var (
		del      []string
		to       uint64
		lastHash string
		size     int64
		blocked  string
	)
	for i := 0; i+1 < len(segs); i++ {
		// A file's events are those before the next file's first, so the
		// next file's first event is newer than all of them and its
		// prevHash is the hash of their last.
		next, err := readHead(segs[i+1])
		if errors.Is(err, errNoEvents) {
			break // the newest file, just started
		}
		if err != nil {
			l.log.Error("audit log file cannot be read for retention", "file", segs[i+1], "error", err)
			break
		}
		if !next.Time.Before(cutoff) {
			break
		}
		last := startOf(segs[i+1]) - 1
		switch {
		case last > shipped:
			blocked = blockedSinkBehind
		case last > l.signed:
			blocked = blockedUnsigned
		case unread != nil:
			blocked = blockedHoldsUnread
		}
		if blocked == "" && len(holds) > 0 {
			held, err := heldIn(segs[i], holds)
			if err != nil {
				l.log.Error("audit log file cannot be read for legal holds", "file", segs[i], "error", err)
				break
			}
			if held {
				blocked = blockedHold
			}
		}
		if blocked != "" {
			break
		}
		st, err := os.Stat(segs[i])
		if err != nil {
			l.log.Error("audit log file cannot be read for retention", "file", segs[i], "error", err)
			break
		}
		del, to, lastHash, size = append(del, segs[i]), last, next.PrevHash, size+st.Size()
	}
	l.m.setBlocked(blocked)
	l.mu.Lock()
	l.blocked = blocked
	l.mu.Unlock()
	if len(del) == 0 {
		return
	}
	e, err := l.event(Record{
		Type: pruneType, Outcome: "success",
		Actor: audit.Actor{Type: "system", Sub: "core"},
		Data: map[string]any{
			"fromSeq": int64(startOf(del[0])), "toSeq": int64(to), "lastHash": lastHash,
			"files": int64(len(del)), "bytes": size, "retentionDays": int64(l.o.Retention / (24 * time.Hour)),
		},
	})
	if err == nil {
		err = l.writeBatch([]*pending{{recs: []*audit.Event{e}}})
	}
	if err != nil {
		// Nothing is deleted that the log does not say it deleted.
		l.log.Error("audit log files past retention kept: their deletion could not be recorded", "error", err)
		return
	}
	var freed int64
	for _, name := range del {
		st, _ := os.Stat(name)
		if err := os.Remove(name); err != nil && !os.IsNotExist(err) {
			// The event says more went than did; the files left go next
			// time, under another event that covers them too.
			l.log.Error("audit log file past retention not deleted", "file", name, "error", err)
			break
		}
		if st != nil {
			freed += st.Size()
		}
		l.m.prunedFiles.Inc()
	}
	if d, err := os.Open(l.dir); err == nil {
		d.Sync()
		d.Close()
	}
	l.mu.Lock()
	l.total -= freed
	total := l.total
	l.mu.Unlock()
	l.m.bytes.Set(float64(total))
	l.m.prunedBytes.Add(float64(freed))
	l.log.Info("audit log files past retention deleted", "files", len(del), "bytes", freed, "to_seq", to)
}

// heldIn reports whether a hold covers an event of the file. Each file is
// read whole, but only while it is due for deletion.
func heldIn(name string, holds []audit.Hold) (bool, error) {
	f, err := os.Open(name)
	if err != nil {
		return false, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 16<<20)
	for sc.Scan() {
		var e audit.Event
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return false, fmt.Errorf("%s: %v", name, err)
		}
		for i := range holds {
			if holds[i].Covers(&e) {
				return true, nil
			}
		}
	}
	return false, sc.Err()
}

// shipped is the last seq every sink took; the most there is without sinks.
func (l *Log) shipped() uint64 {
	l.mu.Lock()
	ss := l.shippers
	l.mu.Unlock()
	out := uint64(math.MaxUint64)
	for _, sh := range ss {
		sh.mu.Lock()
		out = min(out, sh.cursor)
		sh.mu.Unlock()
	}
	return out
}

// errNoEvents is readHead's error for a file with no events yet.
var errNoEvents = errors.New("no events")

// readHead reads the first event of a file.
func readHead(name string) (head, error) {
	f, err := os.Open(name)
	if err != nil {
		return head{}, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 16<<20)
	if !sc.Scan() {
		if err := sc.Err(); err != nil {
			return head{}, err
		}
		return head{}, errNoEvents
	}
	var h head
	if err := json.Unmarshal(sc.Bytes(), &h); err != nil {
		return head{}, fmt.Errorf("%s: first event: %v", name, err)
	}
	return h, nil
}
