package server

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/identity"
)

// Rate is a token bucket: PerMinute requests a minute on average, up to
// Burst at once. A zero PerMinute is no limit.
type Rate struct {
	PerMinute int
	Burst     int
}

// RateLimits bound how often callers may call core.
type RateLimits struct {
	// User limits each signed-in user, and each credential its auth
	// provider names apart (such as each API token), on its own.
	User Rate
	// Anonymous limits callers nobody signed in, guests included, by
	// address.
	Anonymous Rate
	// Webhook limits, by address, the anonymous operations a contract
	// marks x-kigumi-webhook, such as a git host's webhooks: a host sends
	// many from few addresses, each signed, so they are limited apart from
	// other anonymous callers.
	Webhook Rate
}

// maxBuckets bounds the callers a limiter remembers; beyond it, it forgets
// some at random, which only ever lets more through.
const maxBuckets = 100_000

// errRateLimited is a caller over its limit, to try again after retry.
type errRateLimited struct{ retry time.Duration }

func (e *errRateLimited) Error() string {
	return fmt.Sprintf("rate limited: retry after %s", e.retry)
}

// limiter keeps a token bucket per caller.
type limiter struct {
	perSecond float64
	burst     float64
	now       func() time.Time

	mu        sync.Mutex
	buckets   map[string]*bucket
	lastSweep time.Time
	shared    bool               // with core's other replicas (LimitSync)
	unsent    map[string]float64 // what callers spent that the others do not know yet
}

type bucket struct {
	tokens  float64
	last    time.Time
	limited bool // over its limit since the last request let through
}

func newLimiter(r Rate, now func() time.Time) *limiter {
	if r.PerMinute <= 0 {
		return nil
	}
	return &limiter{perSecond: float64(r.PerMinute) / 60, burst: float64(max(r.Burst, 1)), now: now, buckets: map[string]*bucket{}}
}

// take spends one request of key's. When there is none, it answers how long
// until there is, and whether key has just gone over its limit.
func (l *limiter) take(key string) (retry time.Duration, started bool) { return l.takeN(key, 1) }

// takeN spends n requests of key's, all or none, as take does one. A nil
// limiter is no limit.
func (l *limiter) takeN(key string, n int) (retry time.Duration, started bool) {
	if l == nil {
		return 0, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.sweep(now)
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= maxBuckets {
			for k := range l.buckets {
				delete(l.buckets, k)
				break
			}
		}
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.perSecond)
	b.last = now
	if need := float64(n); b.tokens >= need {
		b.tokens -= need
		b.limited = false
		l.noteLocked(key, need)
		return 0, false
	}
	started = !b.limited
	b.limited = true
	l.noteLocked(key, 0)
	return time.Duration((float64(n) - b.tokens) / l.perSecond * float64(time.Second)), started
}

// peek answers how long until key has a request to spend, 0 when it has
// one now, spending nothing. A nil limiter is no limit.
func (l *limiter) peek(key string) time.Duration {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[key]
	if !ok {
		return 0
	}
	tokens := min(l.burst, b.tokens+l.now().Sub(b.last).Seconds()*l.perSecond)
	if tokens >= 1 {
		return 0
	}
	return time.Duration((1 - tokens) / l.perSecond * float64(time.Second))
}

// sweep forgets, once a minute, the callers whose buckets have refilled:
// they are as if never seen.
func (l *limiter) sweep(now time.Time) {
	if now.Sub(l.lastSweep) < time.Minute {
		return
	}
	l.lastSweep = now
	full := time.Duration(l.burst / l.perSecond * float64(time.Second))
	for k, b := range l.buckets {
		if now.Sub(b.last) >= full {
			delete(l.buckets, k)
		}
	}
}

// rateLimiter applies RateLimits to authenticated callers.
type rateLimiter struct {
	user, anonymous, webhook *limiter
}

func newRateLimiter(r RateLimits, now func() time.Time) *rateLimiter {
	if now == nil {
		now = time.Now
	}
	return &rateLimiter{user: newLimiter(r.User, now), anonymous: newLimiter(r.Anonymous, now), webhook: newLimiter(r.Webhook, now)}
}

// authenticate is Authenticate, then the caller's rate limit: over it, the
// error is an *errRateLimited. Every request core answers for a user or
// browser goes through here; plugins calling core with their tokens do
// not.
func (s *server) authenticate(r *http.Request) (*identity.Identity, error) {
	id, err := s.auth.Authenticate(r)
	if err != nil {
		return nil, err
	}
	if err := s.limit(r, id); err != nil {
		return nil, err
	}
	if id != nil {
		noteIdentity(r, id)
	}
	return id, nil
}

// limit spends one request of the caller's rate limit: id's, or the
// address's when id is nil or the guest. Over it, the error is an
// *errRateLimited.
func (s *server) limit(r *http.Request, id *identity.Identity) error {
	return s.limitAs(r, id, false)
}

// limitWebhook spends one request of the address's webhook rate limit, for
// an x-kigumi-webhook operation.
func (s *server) limitWebhook(r *http.Request) error {
	return s.limitAs(r, nil, true)
}

func (s *server) limitAs(r *http.Request, id *identity.Identity, webhook bool) error {
	if s.limits == nil {
		return nil
	}
	c := clientFrom(r)
	l, kind, key := s.limits.anonymous, limitAnonymous, "ip:"+c.ip
	if webhook {
		l, kind = s.limits.webhook, limitWebhook
	}
	if c.unknownProxy {
		// Every caller behind the proxy has its address: limiting it would
		// limit them all as one.
		l = nil
		s.unknownProxy.Do(func() {
			s.log.Warn("requests come through a proxy core does not trust (X-Forwarded-For), so they are not limited by address; set server.trustedProxies to the proxy's addresses")
		})
	}
	if id != nil && !id.Guest {
		l, kind, key = s.limits.user, limitUser, "user:"+id.Subject
		if id.Credential != "" {
			key = "credential:" + id.IdP + "/" + id.Credential
		}
	}
	if l == nil {
		return nil
	}
	retry, started := l.take(key)
	if retry == 0 {
		return nil
	}
	s.metrics.rateLimited.WithLabelValues(kind).Inc()
	if started {
		args := []any{"kind", kind}
		if id != nil && !id.Guest {
			args = append(args, "user", id.Subject, "idp", id.IdP)
			if id.Credential != "" {
				args = append(args, "credential", id.Credential)
			}
		} else {
			args = append(args, "ip", clientIP(r))
		}
		s.log.Warn("rate limit reached", args...)
	}
	return &errRateLimited{retry}
}

// writeRateLimited answers 429 when err is a rate limit, and reports
// whether it was.
func writeRateLimited(w http.ResponseWriter, err error) bool {
	var rl *errRateLimited
	if !errors.As(err, &rl) {
		return false
	}
	secs := max(1, int(math.Ceil(rl.retry.Seconds())))
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	writeError(w, http.StatusTooManyRequests, "rate_limited", "too many requests; try again in "+strconv.Itoa(secs)+"s")
	return true
}
