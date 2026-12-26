package server

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/store"
	"kigumi.sadman.xyz/kigumi/internal/store/storetest"
)

// fakeLimits is a LimitStore that can be away.
type fakeLimits struct {
	LimitStore
	down bool
	asks int
}

func (f *fakeLimits) SpendLimits(kind string, r, b float64, spent map[string]float64) (map[string]float64, error) {
	f.asks++
	if f.down {
		return nil, store.ErrUnavailable
	}
	return f.LimitStore.SpendLimits(kind, r, b, spent)
}

func TestLimitSync(t *testing.T) {
	raw := storetest.URL(t)
	var logs strings.Builder
	replicaOf := func() (*limiter, *LimitSync, *fakeLimits) {
		d := storetest.New(t, raw)
		storetest.Run(t, d)
		f := &fakeLimits{LimitStore: d}
		y := NewLimitSync(f, slog.New(slog.NewTextHandler(&logs, nil)))
		l := newLimiter(Rate{PerMinute: 1, Burst: 10}, time.Now) // as good as no refill meanwhile
		y.share("user", l)
		return l, y, f
	}
	a, ya, fa := replicaOf()
	b, yb, _ := replicaOf()
	take := func(l *limiter, key string, n int, ok bool) {
		t.Helper()
		if retry, _ := l.takeN(key, n); (retry == 0) != ok {
			t.Errorf("%s takes %d: wait %v", key, n, retry)
		}
	}
	take(a, "alice", 6, true)
	take(b, "alice", 3, true)
	ya.sync(false)
	yb.sync(false) // b learns that 1 is left
	take(b, "alice", 2, false)
	take(b, "alice", 1, true)
	take(b, "bob", 10, true)
	yb.sync(false)
	take(a, "alice", 1, true) // a does not know yet, and pays for it
	take(a, "alice", 1, true)
	ya.sync(false)
	take(a, "alice", 1, false)
	if retry := a.peek("alice"); retry < 2*time.Minute {
		t.Errorf("what was let through too much is not paid back: %v", retry)
	}
	// One that is only refused learns what the others spent.
	take(b, "alice", 1, false)
	yb.sync(false)
	if retry := b.peek("alice"); retry < 2*time.Minute {
		t.Errorf("refused, but not told how long: %v", retry)
	}

	// Nothing to tell: nothing is asked.
	ya.sync(false)
	n := fa.asks
	ya.sync(false)
	if fa.asks != n {
		t.Error("asks though nobody called")
	}

	// Away: each counts alone, and what was spent is told later.
	fa.down = true
	take(a, "carol", 7, true)
	ya.sync(true)
	ya.sync(true)
	take(a, "carol", 4, false)
	if c := strings.Count(logs.String(), "counts alone"); c != 1 {
		t.Errorf("said %d times", c)
	}
	fa.down = false
	ya.sync(false)
	take(b, "carol", 1, true)
	yb.sync(false)
	take(b, "carol", 3, false)
	take(b, "carol", 2, true)
	if !strings.Contains(logs.String(), "again") {
		t.Error("does not say that they are shared again")
	}

	storetest.Exec(t, raw, `UPDATE rate_limits SET at = now() - interval '1 hour'`)
	ya.sync(true)
	storetest.Exec(t, raw, `DO $$ BEGIN IF EXISTS (SELECT FROM rate_limits) THEN RAISE 'full buckets stay'; END IF; END $$`)
	if err := errors.Join(fa.ForgetLimits("user", 1, 10)); err != nil {
		t.Error(err)
	}
}

// TestLimitSyncMany has two replicas tell of the same many callers at once.
func TestLimitSyncMany(t *testing.T) {
	raw := storetest.URL(t)
	d1, d2 := storetest.New(t, raw), storetest.New(t, raw)
	storetest.Run(t, d1)
	storetest.Run(t, d2)
	spent := map[string]float64{}
	for i := range 2500 {
		spent[strings.Repeat("x", i%7)+time.Duration(i).String()] = 1
	}
	errs := make(chan error, 8)
	for i := range 8 {
		go func() {
			left, err := []*store.DB{d1, d2}[i%2].SpendLimits("user", 1, 100, spent)
			if err == nil && len(left) != len(spent) {
				err = errors.New("not everyone was answered")
			}
			errs <- err
		}()
	}
	for range 8 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	left, err := d1.SpendLimits("user", 1e-9, 100, spent)
	for k, n := range left {
		if n < 91 || n > 97 { // 9 spent, and a little refilled
			t.Fatalf("%s has %v left", k, n)
		}
	}
	if err != nil {
		t.Error(err)
	}
}
