package server

import (
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Each plugin's traffic passes a circuit breaker and a bulkhead, so one
// that hangs or fails neither holds core's connections nor slows the
// others. The breaker counts transport failures and gateway answers
// (502, 504) in a row; at breakerTrips it opens, and core answers 503
// plugin_unavailable at once, with Retry-After, without calling the
// plugin. After the cool-down one request goes through (half-open): if it
// succeeds the breaker closes, else it opens again for twice as long, up
// to breakerMaxCool. A plugin's own 503 is its readiness, which the
// health monitor sees, not a fault of the link. The bulkhead caps a
// plugin's requests in flight, streams apart, past which core answers
// 503 plugin_busy.
const (
	breakerTrips    = 5
	breakerMinCool  = 5 * time.Second
	breakerMaxCool  = time.Minute
	maxInFlight     = 256
	maxStreamsEach  = 2000
	breakerClosed   = "closed"
	breakerOpen     = "open"
	breakerHalfOpen = "half-open"
)

type breaker struct {
	state    string
	failures int // in a row
	cool     time.Duration
	until    time.Time // open until
	probing  bool      // a half-open request is in flight
	inFlight int
	streams  int
	trips    int
}

// BreakerView is a plugin's breaker and bulkhead, for the status page.
type BreakerView struct {
	State    string    `json:"state"`
	Failures int       `json:"failures"`
	Until    time.Time `json:"until,omitzero"`
	InFlight int       `json:"inFlight"`
	Streams  int       `json:"streams"`
	Trips    int       `json:"trips"`
}

type breakers struct {
	mu  sync.Mutex
	now func() time.Time
	m   map[string]*breaker

	trips, refused *prometheus.CounterVec
}

func newBreakers(now func() time.Time) *breakers {
	if now == nil {
		now = time.Now
	}
	return &breakers{now: now, m: map[string]*breaker{},
		trips: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_plugin_breaker_trips_total",
			Help: "Times a plugin's circuit breaker opened after failures in a row.",
		}, []string{"plugin"}),
		refused: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_plugin_requests_refused_total",
			Help: "Requests core answered 503 without calling the plugin: its breaker was open (reason open) or too many were in flight (reason busy).",
		}, []string{"plugin", "reason"}),
	}
}

func (b *breakers) get(name string) *breaker {
	br := b.m[name]
	if br == nil {
		br = &breaker{state: breakerClosed, cool: breakerMinCool}
		b.m[name] = br
	}
	return br
}

// admission is a request let through: record says how it went, as soon
// as the plugin answers, and release ends it, once its body is through.
type admission struct {
	b              *breakers
	name           string
	stream         bool
	probe          bool
	recorded, left sync.Once
}

// admit lets a request to name through, or writes the 503 and answers
// nil. A stream (an event stream) counts against its own, larger cap.
func (b *breakers) admit(w http.ResponseWriter, name string, stream bool) *admission {
	b.mu.Lock()
	br := b.get(name)
	now := b.now()
	probe := false
	switch br.state {
	case breakerOpen:
		if now.Before(br.until) {
			wait := br.until.Sub(now)
			b.mu.Unlock()
			b.refused.WithLabelValues(name, "open").Inc()
			retryAfter(w, wait)
			writeError(w, http.StatusServiceUnavailable, "plugin_unavailable", "plugin "+name+" is failing; core stopped calling it for a while")
			return nil
		}
		br.state = breakerHalfOpen
		fallthrough
	case breakerHalfOpen:
		if br.probing {
			b.mu.Unlock()
			b.refused.WithLabelValues(name, "open").Inc()
			retryAfter(w, time.Second)
			writeError(w, http.StatusServiceUnavailable, "plugin_unavailable", "plugin "+name+" is failing; core is trying it again")
			return nil
		}
		br.probing, probe = true, true
	}
	if stream && br.streams >= maxStreamsEach || !stream && br.inFlight >= maxInFlight {
		if probe {
			br.probing = false
		}
		b.mu.Unlock()
		b.refused.WithLabelValues(name, "busy").Inc()
		retryAfter(w, time.Second)
		writeError(w, http.StatusServiceUnavailable, "plugin_busy", "plugin "+name+" has too many requests in flight")
		return nil
	}
	if stream {
		br.streams++
	} else {
		br.inFlight++
	}
	b.mu.Unlock()
	return &admission{b: b, name: name, stream: stream, probe: probe}
}

// release ends the request's hold on the bulkhead; later calls do
// nothing. A request never recorded counts as canceled.
func (a *admission) release() {
	a.record(false, false)
	a.left.Do(func() {
		a.b.mu.Lock()
		defer a.b.mu.Unlock()
		br := a.b.get(a.name)
		if a.stream {
			br.streams--
		} else {
			br.inFlight--
		}
	})
}

// record says how the request went: failed is a transport failure or a
// gateway answer, which counts towards opening the breaker; one not
// counted, as one the client canceled, is neither a failure nor a
// success. Only the first call counts.
func (a *admission) record(failed, counted bool) {
	a.recorded.Do(func() {
		b := a.b
		b.mu.Lock()
		defer b.mu.Unlock()
		br := b.get(a.name)
		if a.probe {
			br.probing = false
		}
		if !counted {
			if a.probe && br.state == breakerHalfOpen {
				br.state = breakerOpen // try again after the same cool-down
				br.until = b.now().Add(br.cool)
			}
			return
		}
		if !failed {
			br.failures = 0
			if br.state != breakerClosed {
				br.state, br.cool = breakerClosed, breakerMinCool
			}
			return
		}
		br.failures++
		switch {
		case br.state == breakerHalfOpen:
			br.cool = min(br.cool*2, breakerMaxCool)
		case br.state == breakerClosed && br.failures >= breakerTrips:
		default:
			return
		}
		br.state, br.until = breakerOpen, b.now().Add(br.cool)
		br.trips++
		b.trips.WithLabelValues(a.name).Inc()
	})
}

// reset closes name's breaker, as when its process started again.
func (b *breakers) reset(name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	br := b.get(name)
	br.state, br.failures, br.cool, br.probing = breakerClosed, 0, breakerMinCool, false
}

func (b *breakers) view(name string) BreakerView {
	b.mu.Lock()
	defer b.mu.Unlock()
	br := b.get(name)
	v := BreakerView{State: br.state, Failures: br.failures, InFlight: br.inFlight, Streams: br.streams, Trips: br.trips}
	if br.state == breakerOpen {
		v.Until = br.until
	}
	return v
}

func retryAfter(w http.ResponseWriter, d time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(d.Seconds())))))
}

// gatewayFailure reports whether a plugin's answer of code is a fault of
// the link, as a proxy in front of it answers, not the plugin's own.
func gatewayFailure(code int) bool {
	return code == http.StatusBadGateway || code == http.StatusGatewayTimeout
}
