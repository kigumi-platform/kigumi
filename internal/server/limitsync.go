package server

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

const (
	limitSyncEvery   = time.Second
	limitForgetEvery = time.Minute
)

// LimitStore is what replicas of core share of their rate limits (store.DB).
type LimitStore interface {
	SpendLimits(kind string, perSecond, burst float64, spent map[string]float64) (left map[string]float64, err error)
	ForgetLimits(kind string, perSecond, burst float64) error
}

// LimitSync has core's replicas count rate limits together. Each decides by
// itself, so no request waits for the database, and about once a second
// tells the others what its callers spent and learns what they have left.
// Callers can so go over by what the replicas let through in a second, and
// pay it back after. While the store is away each replica counts alone.
type LimitSync struct {
	store LimitStore
	log   *slog.Logger

	mu     sync.Mutex
	shared map[string]*limiter // by kind
	alone  bool
}

// NewLimitSync shares limits through store. Give it to Options, and Run it.
func NewLimitSync(store LimitStore, log *slog.Logger) *LimitSync {
	return &LimitSync{store: store, log: log, shared: map[string]*limiter{}}
}

// share has l, which may be nil, count over all replicas as kind.
func (y *LimitSync) share(kind string, l *limiter) {
	if y == nil || l == nil {
		return
	}
	l.mu.Lock()
	l.shared = true
	l.mu.Unlock()
	y.mu.Lock()
	defer y.mu.Unlock()
	y.shared[kind] = l
}

// Run syncs until ctx ends.
func (y *LimitSync) Run(ctx context.Context) {
	t := time.NewTicker(limitSyncEvery)
	defer t.Stop()
	var forgot time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			forget := now.Sub(forgot) >= limitForgetEvery
			if forget {
				forgot = now
			}
			y.sync(forget)
		}
	}
}

func (y *LimitSync) sync(forget bool) {
	y.mu.Lock()
	defer y.mu.Unlock()
	var failed error
	did := false
	for kind, l := range y.shared {
		spent := l.spent()
		if len(spent) > 0 && failed == nil {
			did = true
			left, err := y.store.SpendLimits(kind, l.perSecond, l.burst, spent)
			if err == nil {
				l.settle(left)
				spent = nil
			}
			failed = err
		}
		l.unspend(spent)
		if forget && failed == nil {
			failed = y.store.ForgetLimits(kind, l.perSecond, l.burst)
		}
	}
	switch {
	case failed != nil && !y.alone:
		y.alone = true
		y.log.Warn("rate limits can't be shared with other replicas right now; this one counts alone", "error", failed)
	case failed == nil && did && y.alone:
		y.alone = false
		y.log.Info("rate limits are shared with other replicas again")
	}
}

// spent is what the callers seen since it was last asked spent, zero for one
// that was only refused: another replica may have used up what it had.
func (l *limiter) spent() map[string]float64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.unsent
	l.unsent = nil
	return out
}

// unspend takes back spent, which could not be told.
func (l *limiter) unspend(spent map[string]float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, n := range spent {
		if _, ok := l.buckets[k]; ok {
			l.noteLocked(k, n)
		}
	}
}

// settle sets what each caller has left, less what it spent meanwhile.
func (l *limiter) settle(left map[string]float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for k, tokens := range left {
		if b, ok := l.buckets[k]; ok {
			b.tokens, b.last = min(l.burst, tokens)-l.unsent[k], now
		}
	}
}

func (l *limiter) noteLocked(key string, n float64) {
	if !l.shared {
		return
	}
	if l.unsent == nil {
		l.unsent = map[string]float64{}
	}
	l.unsent[key] += n
}
