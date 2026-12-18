package audit

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// conditionsOf answers l's conditions by type.
func conditionsOf(l *Log) map[string]Condition {
	out := map[string]Condition{}
	for _, c := range l.Conditions() {
		out[c.Type] = c
	}
	return out
}

// A log that writes says so; one that fails, nearly fills or fills says
// why, an Error but for nearly full, and well again once it writes.
func TestRecordingCondition(t *testing.T) {
	l := open(t, t.TempDir(), func(o *Options) { o.MaxSize = 4000 })
	defer l.Close()
	conds := conditionsOf(l)
	for _, typ := range []string{CondRecording, CondSinksCurrent, CondSigned} {
		if conds[typ].Status != "True" {
			t.Errorf("%s at start: %+v", typ, conds[typ])
		}
	}
	if _, ok := conds[CondPruning]; ok {
		t.Error("AuditPruning without a retention")
	}
	since := conds[CondRecording].LastTransitionTime

	var fail atomic.Bool
	l.failWrite = func() error {
		if fail.Load() {
			return errors.New("no space left on device")
		}
		return nil
	}
	ctx := context.Background()
	fail.Store(true)
	l.Write(ctx, restart("catalog"))
	if c := conditionsOf(l)[CondRecording]; c.Status != "False" || c.Reason != "WriteFailed" || c.Severity != "" || !c.LastTransitionTime.After(since) && !c.LastTransitionTime.Equal(since) {
		t.Errorf("failing: %+v", c)
	}
	fail.Store(false)
	for i := 0; ; i++ {
		if err := l.Write(ctx, restart("catalog")); err == nil {
			break
		}
		if i == 50 {
			t.Fatal("the log does not write again")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if c := conditionsOf(l)[CondRecording]; c.Status != "True" && c.Reason != "NearlyFull" {
		t.Errorf("writing again: %+v", c)
	}
	var reasons []string
	for range 20 {
		if l.Write(ctx, restart("catalog")) != nil {
			break
		}
		if c := conditionsOf(l)[CondRecording]; c.Reason == "NearlyFull" && c.Severity == "Warning" && (len(reasons) == 0 || reasons[len(reasons)-1] != c.Reason) {
			reasons = append(reasons, c.Reason)
		}
	}
	if c := conditionsOf(l)[CondRecording]; len(reasons) == 0 || c.Reason != "Full" || c.Severity != "" {
		t.Errorf("filling: warned %v, then %+v", reasons, c)
	}
}

// A condition keeps when it last changed while its status stays.
func TestConditionKeepsItsTransition(t *testing.T) {
	c := &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	l := open(t, t.TempDir(), func(o *Options) { o.Now = c.now })
	defer l.Close()
	first := conditionsOf(l)[CondSigned].LastTransitionTime
	c.add(time.Minute)
	if again := conditionsOf(l)[CondSigned].LastTransitionTime; !again.Equal(first) {
		t.Errorf("moved from %v to %v with no change", first, again)
	}
}
