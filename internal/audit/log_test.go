package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/spec"
	"kigumi.sadman.xyz/kigumi/spec/audit"
)

func open(t *testing.T, dir string, change ...func(*Options)) *Log {
	t.Helper()
	o := Options{Dir: dir, Instance: "kigumi-0", SegmentSize: 1 << 20, CheckpointEvery: 1000, CheckpointInterval: time.Hour}
	for _, c := range change {
		c(&o)
	}
	l, err := Open(o)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func restart(name string) Record {
	return Record{
		Type: "core.plugin.restart", Outcome: "success",
		Actor:    audit.Actor{Type: "user", Sub: "user:default/alice", Credential: &audit.Credential{Type: "session"}},
		Resource: &audit.Resource{Type: "plugin", Name: name},
		Request:  &audit.Request{Method: "POST", Route: "/_kigumi/plugins/{name}/restart"},
	}
}

func verify(t *testing.T, dir string) *Report {
	t.Helper()
	files, err := Files(dir)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := PublicKeys(dir)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Verify(files, keys)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestWriteVerifyAndCarryOn(t *testing.T) {
	dir := t.TempDir()
	l := open(t, dir, func(o *Options) { o.SegmentSize = 2048; o.CheckpointEvery = 7 })
	for i := range 30 {
		if err := l.Write(context.Background(), restart("catalog")); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	files, _ := Files(dir)
	if len(files) < 3 {
		t.Errorf("%d files with a segment size of 2 KiB: want several", len(files))
	}

	// A restart carries the chain on.
	l = open(t, dir)
	if err := l.Write(context.Background(), restart("ui-shell")); err != nil {
		t.Fatal(err)
	}
	l.Close()

	r := verify(t, dir)
	if !r.OK() {
		t.Fatalf("problems: %v", r.Problems)
	}
	c := r.Chains["core/kigumi-0"]
	// 31 events, a start and stop for each opening, and one every 7.
	if c == nil || c.First != 1 || c.Events != int(c.Last) || c.Unsigned != 0 || c.Checkpoints < 8 {
		t.Errorf("chain %+v", c)
	}
	if st, _ := os.Stat(filepath.Join(dir, keyFile)); st == nil || st.Mode().Perm() != 0o600 {
		t.Errorf("signing key %v: want mode 0600", st)
	}
	if st, _ := os.Stat(filepath.Join(dir, "kigumi-0")); st == nil || st.Mode().Perm() != 0o700 {
		t.Errorf("log directory %v: want mode 0700", st)
	}
}

func TestVerifyFindsTampering(t *testing.T) {
	dir := t.TempDir()
	l := open(t, dir, func(o *Options) { o.CheckpointEvery = 4 })
	for range 10 {
		if err := l.Write(context.Background(), restart("catalog")); err != nil {
			t.Fatal(err)
		}
	}
	l.Close()
	files, _ := Files(dir)
	orig, _ := os.ReadFile(files[0])
	lines := bytes.Split(bytes.TrimSuffix(orig, []byte("\n")), []byte("\n"))

	for name, tc := range map[string]struct {
		edit func([][]byte) [][]byte
		want string
	}{
		"edited": {func(l [][]byte) [][]byte {
			l[3] = bytes.Replace(l[3], []byte(`"catalog"`), []byte(`"auth-basic"`), 1)
			return l
		}, "it was changed"},
		"removed": {func(l [][]byte) [][]byte { return append(l[:3], l[4:]...) }, "missing or out of order"},
		"re-hashed": {func(l [][]byte) [][]byte {
			// Changing an event and hashing the chain again from it does
			// not get past the checkpoint after it.
			var prev string
			for i := range l {
				if i >= 3 {
					if i == 3 {
						l[i] = bytes.Replace(l[i], []byte(`"catalog"`), []byte(`"auth-basic"`), 1)
					}
					l[i] = rehash(t, l[i], prev)
				}
				prev = hashOf(t, l[i])
			}
			return l
		}, "the events before it were changed"},
	} {
		t.Run(name, func(t *testing.T) {
			copied := make([][]byte, len(lines))
			for i := range lines {
				copied[i] = bytes.Clone(lines[i])
			}
			os.WriteFile(files[0], append(bytes.Join(tc.edit(copied), []byte("\n")), '\n'), 0o600)
			defer os.WriteFile(files[0], orig, 0o600)
			r := verify(t, dir)
			if r.OK() || !strings.Contains(strings.Join(r.Problems, "\n"), tc.want) {
				t.Errorf("problems %v, want one with %q", r.Problems, tc.want)
			}
		})
	}

	// Without the public key, nothing is vouched for.
	r, _ := Verify(files, nil)
	if r.OK() || !strings.Contains(r.Problems[0], "not among the public keys") {
		t.Errorf("no keys: %v", r.Problems)
	}
}

// A copy kept as OCSF, such as by a sink with schema ocsf, verifies as the
// log does, from the events it holds whole; an event changed in it is
// found.
func TestVerifyOCSFCopy(t *testing.T) {
	dir := t.TempDir()
	l := open(t, dir, func(o *Options) { o.CheckpointEvery = 4 })
	for range 10 {
		if err := l.Write(context.Background(), restart("catalog")); err != nil {
			t.Fatal(err)
		}
	}
	l.Close()
	files, _ := Files(dir)
	keys, _ := PublicKeys(dir)
	var out []byte
	for _, f := range files {
		b, _ := os.ReadFile(f)
		for _, line := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
			o, err := audit.ToOCSF(line)
			if err != nil {
				t.Fatal(err)
			}
			out = append(append(out, o...), '\n')
		}
	}
	copyFile := filepath.Join(t.TempDir(), "00000000000000000001-00000000000000000010.ocsf.jsonl")
	os.WriteFile(copyFile, out, 0o600)
	if r, err := Verify([]string{copyFile}, keys); err != nil || !r.OK() || r.Chains["core/kigumi-0"].Checkpoints == 0 {
		t.Fatalf("OCSF copy: %v %+v", err, r)
	}
	// The kept event writes its resource type first; the OCSF attributes
	// sort theirs.
	changed := bytes.Replace(out, []byte(`"type":"plugin","name":"catalog"`), []byte(`"type":"plugin","name":"auth-basic"`), 1)
	if bytes.Equal(changed, out) {
		t.Fatal("nothing to change")
	}
	os.WriteFile(copyFile, changed, 0o600)
	if r, _ := Verify([]string{copyFile}, keys); r.OK() {
		t.Error("an event changed in the OCSF copy was not found")
	}
}

func rehash(t *testing.T, raw []byte, prev string) []byte {
	t.Helper()
	raw = replaceField(raw, "prevHash", prev)
	h, err := audit.Hash(raw)
	if err != nil {
		t.Fatal(err)
	}
	return replaceField(raw, "hash", h)
}

func hashOf(t *testing.T, raw []byte) string {
	t.Helper()
	i := bytes.LastIndex(raw, []byte(`"hash":"`))
	return string(raw[i+8 : i+8+71])
}

func replaceField(raw []byte, field, value string) []byte {
	key := []byte(`"` + field + `":"`)
	i := bytes.LastIndex(raw, key) + len(key)
	j := i + bytes.IndexByte(raw[i:], '"')
	return append(append(append([]byte{}, raw[:i]...), value...), raw[j:]...)
}

// A crash in the middle of a write leaves a part of a line, which was never
// acknowledged: the next start drops it and the chain is whole.
func TestTornWriteIsDropped(t *testing.T) {
	dir := t.TempDir()
	l := open(t, dir)
	l.Write(context.Background(), restart("catalog"))
	l.Close()
	files, _ := Files(dir)
	f, _ := os.OpenFile(files[len(files)-1], os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"schemaVersion":1,"id":"01J`)
	f.Close()

	l = open(t, dir)
	l.Write(context.Background(), restart("catalog"))
	l.Close()
	if r := verify(t, dir); !r.OK() {
		t.Errorf("problems: %v", r.Problems)
	}
}

// A failed write is taken back whole: its events are refused, the log says
// it cannot write until a write succeeds, and the chain has no hole.
func TestFailedWriteIsTakenBack(t *testing.T) {
	dir := t.TempDir()
	l := open(t, dir)
	var fail atomic.Bool
	l.failWrite = func() error {
		if fail.Load() {
			return errors.New("no space left on device")
		}
		return nil
	}
	ctx := context.Background()
	l.Write(ctx, restart("catalog"))
	fail.Store(true)
	if err := l.Write(ctx, restart("catalog")); err == nil || !strings.Contains(err.Error(), "no space") {
		t.Fatalf("write on a full disk: %v", err)
	}
	if err := l.Ready(); err == nil {
		t.Error("ready after a failed write")
	}
	if err := l.Write(ctx, restart("catalog")); err == nil {
		t.Error("a write while failing was taken")
	}
	// The disk has room again; the log takes events once it could write.
	fail.Store(false)
	deadline := time.Now().Add(5 * time.Second)
	for l.Ready() != nil && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if err := l.Write(ctx, restart("catalog")); err != nil {
		t.Fatal(err)
	}
	l.Close()
	if r := verify(t, dir); !r.OK() {
		t.Errorf("problems: %v", r.Problems)
	}
}

func TestMaxSize(t *testing.T) {
	l := open(t, t.TempDir(), func(o *Options) { o.MaxSize = 4096 })
	defer l.Close()
	var err error
	for i := 0; i < 100 && err == nil; i++ {
		err = l.Write(context.Background(), restart("catalog"))
	}
	if err == nil || !strings.Contains(err.Error(), "full") || l.Ready() == nil {
		t.Errorf("write past maxSize: %v, ready %v", err, l.Ready())
	}
}

func TestEventsAreChecked(t *testing.T) {
	l := open(t, t.TempDir())
	defer l.Close()
	ctx := context.Background()
	for name, r := range map[string]Record{
		"undeclared type": {Type: "core.nope.nothing", Outcome: "success", Actor: audit.Actor{Type: "system"}},
		"bad outcome":     {Type: "core.plugin.restart", Outcome: "maybe", Actor: audit.Actor{Type: "system"}},
		"lower severity":  {Type: "core.plugin.restart", Outcome: "success", Severity: "info", Actor: audit.Actor{Type: "system"}},
		"data not allowed": {Type: "core.plugin.restart", Outcome: "success", Actor: audit.Actor{Type: "system"},
			Data: map[string]any{"password": "x"}},
		"data of another field": {Type: "core.session.end", Outcome: "success", Actor: audit.Actor{Type: "system"},
			Data: map[string]any{"ended": 1, "token": "x"}},
		"data of a wrong type": {Type: "core.session.end", Outcome: "success", Actor: audit.Actor{Type: "system"},
			Data: map[string]any{"ended": "1"}},
	} {
		if err := l.Write(ctx, r); err == nil {
			t.Errorf("%s: written", name)
		}
	}
	ok := Record{Type: "core.session.end", Outcome: "success", Severity: "high", Actor: audit.Actor{Type: "system"}, Data: map[string]any{"ended": 3}}
	if err := l.Write(ctx, ok); err != nil {
		t.Errorf("a raised severity and data the type allows: %v", err)
	}
}

func TestConcurrentWrites(t *testing.T) {
	dir := t.TempDir()
	l := open(t, dir, func(o *Options) { o.SegmentSize = 8192; o.CheckpointEvery = 50 })
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			for range 25 {
				if err := l.Write(context.Background(), restart("catalog")); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	l.Close()
	r := verify(t, dir)
	if !r.OK() {
		t.Fatalf("problems: %v", r.Problems)
	}
	if c := r.Chains["core/kigumi-0"]; c.Events < 500 {
		t.Errorf("%d events, want 500 and the checkpoints", c.Events)
	}
}

func TestInterval(t *testing.T) {
	dir := t.TempDir()
	var now atomic.Int64
	now.Store(time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC).UnixNano())
	l := open(t, dir, func(o *Options) {
		o.CheckpointInterval = time.Second
		o.Now = func() time.Time { return time.Unix(0, now.Load()) }
	})
	l.Write(context.Background(), restart("catalog"))
	now.Add(int64(2 * time.Second))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if verify(t, dir).Chains["core/kigumi-0"].Unsigned == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if c := verify(t, dir).Chains["core/kigumi-0"]; c.Unsigned != 0 {
		t.Errorf("%d events unsigned after the interval", c.Unsigned)
	}
	l.Close()
}

func TestULID(t *testing.T) {
	at := time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC)
	a, b := newULID(at), newULID(at.Add(time.Millisecond))
	if len(a) != 26 || a[:10] >= b[:10] {
		t.Errorf("ULIDs %s, %s: want 26 characters, the later one's time sorting after", a, b)
	}
	if strings.ContainsAny(a+b, "ILOU") || a[0] > '7' {
		t.Errorf("%s, %s: not Crockford base 32 of 128 bits", a, b)
	}
}

// A plugin's batch is written all or none, of the types its manifest
// declares, each saying which plugin reported it.
func TestWriteAllFromPlugin(t *testing.T) {
	dir := t.TempDir()
	l := open(t, dir)
	ctx := context.Background()
	own := &spec.AuditType{Owner: "app", Type: "app.thing.make", Description: "A thing was made.", Class: "entity_management", Severity: "low",
		Schema: map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
			"count": map[string]any{"type": "integer", "description": "How many."}}}}
	made := func(n any) Record {
		return Record{Type: own.Type, Outcome: "success", Actor: audit.Actor{Type: "plugin", Sub: "plugin:default/app"},
			Declared: own, Reporter: "app", Data: map[string]any{"count": n}}
	}
	if err := l.WriteAll(ctx, made(1), made("two")); err == nil || !strings.Contains(err.Error(), "event 1") {
		t.Fatalf("a batch with a bad event: %v", err)
	}
	if err := l.WriteAll(ctx, Record{Type: own.Type, Outcome: "success", Actor: audit.Actor{Type: "system"}}); err == nil {
		t.Error("a plugin's type without its declaration was written")
	}
	if err := l.WriteAll(ctx, made(1), made(2)); err != nil {
		t.Fatal(err)
	}
	l.Close()
	if r := verify(t, dir); len(r.Problems) > 0 {
		t.Fatal(r.Problems)
	}
	files, _ := Files(dir)
	var got []string
	for _, f := range files {
		b, _ := os.ReadFile(f)
		for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
			var e audit.Event
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				t.Fatal(err)
			}
			if e.Type == own.Type {
				got = append(got, fmt.Sprint(e.Data["count"], " ", e.Emitter.Reporter, " ", e.Emitter.Name))
			}
		}
	}
	if !slices.Equal(got, []string{"1 app core", "2 app core"}) {
		t.Errorf("written %v; the bad batch must leave nothing", got)
	}
}
