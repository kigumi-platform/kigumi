package audit

import (
	"fmt"
	"strings"
	"time"
)

// Condition is one aspect of the log's state, as a plugin reports its
// own: core shows them on its status and health notifications tell
// people of the False ones not of severity Info.
type Condition struct {
	Type, Status, Reason, Message, Severity string
	LastTransitionTime                      time.Time
}

// The log's conditions, each named for what is well.
const (
	// CondRecording: the log takes events.
	CondRecording = "AuditRecording"
	// CondSinksCurrent: every sink takes events as they are written.
	CondSinksCurrent = "AuditSinksCurrent"
	// CondSigned: checkpoints sign events as often as they should.
	CondSigned = "AuditSigned"
	// CondPruning: files past retention are deleted.
	CondPruning = "AuditPruning"
)

const (
	// nearlyFull is the share of MaxSize past which Recording warns.
	nearlyFull = 0.8
	// sinkLate is how long a sink without a MaxDelay may be behind before
	// SinksCurrent warns; one with a MaxDelay warns at half of it.
	sinkLate = 5 * time.Minute
	// minUnsigned is the least time events may wait for a checkpoint
	// before Signed warns, when CheckpointInterval is shorter.
	minUnsigned = 5 * time.Minute
)

// Conditions answers the log's conditions now: AuditRecording,
// AuditSinksCurrent, AuditSigned and, with a Retention, AuditPruning.
func (l *Log) Conditions() []Condition {
	now := l.now()
	l.mu.Lock()
	total, failure, unsigned, blocked := l.total, l.failure, l.unsigned, l.blocked
	ss := l.shippers
	l.mu.Unlock()

	rec := Condition{Type: CondRecording, Status: "True", Reason: "Writing"}
	switch {
	case failure != nil:
		rec = Condition{Type: CondRecording, Status: "False", Reason: "WriteFailed", Message: "The audit log cannot write: " + failure.Error()}
	case l.o.MaxSize > 0 && total >= l.o.MaxSize:
		rec = Condition{Type: CondRecording, Status: "False", Reason: "Full", Message: fmt.Sprintf("The audit log holds %d bytes, its audit.maxSize", total)}
	case l.o.MaxSize > 0 && float64(total) >= nearlyFull*float64(l.o.MaxSize):
		rec = Condition{Type: CondRecording, Status: "False", Reason: "NearlyFull", Severity: "Warning",
			Message: fmt.Sprintf("The audit log holds %d of its %d bytes (audit.maxSize); past it, it takes no events", total, l.o.MaxSize)}
	}

	sinks := Condition{Type: CondSinksCurrent, Status: "True", Reason: "Current"}
	var late, failing []string
	for _, sh := range ss {
		sh.mu.Lock()
		behind, err := sh.behind, sh.err
		sh.mu.Unlock()
		if behind.IsZero() {
			continue
		}
		d := now.Sub(behind)
		limit := sinkLate
		if sh.sink.MaxDelay > 0 {
			limit = sh.sink.MaxDelay / 2
		}
		if d < limit {
			continue
		}
		msg := fmt.Sprintf("%s for %s", sh.sink.Name, d.Round(time.Second))
		if err != nil {
			msg += " (" + err.Error() + ")"
		}
		if sh.sink.MaxDelay > 0 && d > sh.sink.MaxDelay {
			failing = append(failing, msg)
		} else {
			late = append(late, msg)
		}
	}
	switch {
	case len(failing) > 0:
		sinks = Condition{Type: CondSinksCurrent, Status: "False", Reason: "PastMaxDelay",
			Message: "Past their maxDelay, so the log takes no events: " + strings.Join(append(failing, late...), "; ")}
	case len(late) > 0:
		sinks = Condition{Type: CondSinksCurrent, Status: "False", Reason: "Behind", Severity: "Warning",
			Message: "Not taking events: " + strings.Join(late, "; ")}
	}

	signed := Condition{Type: CondSigned, Status: "True", Reason: "Signed"}
	if wait := max(2*l.o.CheckpointInterval, minUnsigned); !unsigned.IsZero() && now.Sub(unsigned) > wait {
		signed = Condition{Type: CondSigned, Status: "False", Reason: "CheckpointLate", Severity: "Warning",
			Message: fmt.Sprintf("Events have waited %s for a checkpoint to sign them", now.Sub(unsigned).Round(time.Second))}
	}

	out := []Condition{rec, sinks, signed}
	if l.o.Retention > 0 {
		p := Condition{Type: CondPruning, Status: "True", Reason: "Pruning"}
		switch blocked {
		case "hold":
			p = Condition{Type: CondPruning, Status: "False", Reason: "Held", Severity: "Info",
				Message: "A legal hold keeps files past retention"}
		case blockedHoldsUnread:
			p = Condition{Type: CondPruning, Status: "False", Reason: "HoldsUnknown", Severity: "Warning",
				Message: "The legal holds can't be read, so files past retention are kept"}
		case "sink_behind":
			p = Condition{Type: CondPruning, Status: "False", Reason: "SinkBehind", Severity: "Warning",
				Message: "A sink has not taken files past retention, so they are kept"}
		case "unsigned":
			p = Condition{Type: CondPruning, Status: "False", Reason: "Unsigned", Severity: "Warning",
				Message: "No checkpoint signs files past retention yet, so they are kept"}
		}
		out = append(out, p)
	}

	// Each keeps when its status last changed.
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conds == nil {
		l.conds = map[string]Condition{}
	}
	for i, c := range out {
		if was, ok := l.conds[c.Type]; ok && was.Status == c.Status {
			c.LastTransitionTime = was.LastTransitionTime
		} else {
			c.LastTransitionTime = now
		}
		l.conds[c.Type] = c
		out[i] = c
	}
	return out
}
