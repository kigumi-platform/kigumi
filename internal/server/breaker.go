package server

import (
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi/internal/registry"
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
// 503 plugin_busy; each replica of a plugin adds as many. A replica that
// fails while others work is left out by the plugin's client, before the
// breaker, which is about all of them.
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

// The reasons core refuses a request without calling the plugin, for
// kigumi_plugin_requests_refused_total.
const (
	refusedOpen = "open" // its breaker is open
	refusedBusy = "busy" // too many in flight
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
	// refuse writes a refusal; nil writes the error body. The server sets
	// it so a browser opening a page gets a page.
	refuse func(w http.ResponseWriter, r *http.Request, name string, status int, code, message string)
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

// refusal writes a refusal through refuse, else as the error body.
func (b *breakers) refusal(w http.ResponseWriter, r *http.Request, name string, status int, code, message string) {
	if b.refuse == nil {
		writeError(w, status, code, message)
		return
	}
	b.refuse(w, r, name, status, code, message)
}

// admit lets r, a request to name, through, or writes the 503 and answers
// nil. A stream (an event stream) counts against its own, larger cap.
// The caps are for each of the plugin's replicas that take traffic.
func (b *breakers) admit(w http.ResponseWriter, r *http.Request, name string, stream bool, replicas int) *admission {
	replicas = max(replicas, 1)
	b.mu.Lock()
	br := b.get(name)
	now := b.now()
	probe := false
	switch br.state {
	case breakerOpen:
		if now.Before(br.until) {
			wait := br.until.Sub(now)
			b.mu.Unlock()
			b.refused.WithLabelValues(name, refusedOpen).Inc()
			retryAfter(w, wait)
			b.refusal(w, r, name, http.StatusServiceUnavailable, "plugin_unavailable", "plugin "+name+" is failing; core stopped calling it for a while")
			return nil
		}
		br.state = breakerHalfOpen
		fallthrough
	case breakerHalfOpen:
		if br.probing {
			b.mu.Unlock()
			b.refused.WithLabelValues(name, refusedOpen).Inc()
			retryAfter(w, time.Second)
			b.refusal(w, r, name, http.StatusServiceUnavailable, "plugin_unavailable", "plugin "+name+" is failing; core is trying it again")
			return nil
		}
		br.probing, probe = true, true
	}
	if stream && br.streams >= maxStreamsEach*replicas || !stream && br.inFlight >= maxInFlight*replicas {
		if probe {
			br.probing = false
		}
		b.mu.Unlock()
		b.refused.WithLabelValues(name, refusedBusy).Inc()
		retryAfter(w, time.Second)
		b.refusal(w, r, name, http.StatusServiceUnavailable, "plugin_busy", "plugin "+name+" has too many requests in flight")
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

var breakerStateDesc = prometheus.NewDesc("kigumi_plugin_breaker_state",
	"1 for the state of the plugin's circuit breaker, 0 for the others: closed (calls go through), open (core answers 503 without calling) or half_open (one call tries whether it works again).",
	[]string{"plugin", "state"}, nil)

// breakerStates are a breaker's, as kigumi_plugin_breaker_state names them.
var breakerStates = []struct{ state, label string }{{breakerClosed, "closed"}, {breakerOpen, "open"}, {breakerHalfOpen, "half_open"}}

// breakerCollector serves the breakers' metrics. Each plugin's trips and
// refusals start at 0 once core knows the plugin, so an increase() alert
// sees the first, not only the ones after it.
type breakerCollector struct {
	b   *breakers
	reg *registry.Registry
}

func (c breakerCollector) Describe(ch chan<- *prometheus.Desc) {
	c.b.trips.Describe(ch)
	c.b.refused.Describe(ch)
	stateCollector{c.b}.Describe(ch)
}

func (c breakerCollector) Collect(ch chan<- prometheus.Metric) {
	for _, st := range c.reg.States() {
		c.b.trips.WithLabelValues(st.Name)
		for _, reason := range []string{refusedOpen, refusedBusy} {
			c.b.refused.WithLabelValues(st.Name, reason)
		}
	}
	c.b.trips.Collect(ch)
	c.b.refused.Collect(ch)
	stateCollector{c.b}.Collect(ch)
}

// stateCollector reports each breaker's state at scrape time: a plugin's
// once core has called it.
type stateCollector struct{ b *breakers }

func (c stateCollector) Describe(ch chan<- *prometheus.Desc) { ch <- breakerStateDesc }

func (c stateCollector) Collect(ch chan<- prometheus.Metric) {
	c.b.mu.Lock()
	states := make(map[string]string, len(c.b.m))
	for name, br := range c.b.m {
		states[name] = br.state
	}
	c.b.mu.Unlock()
	for name, st := range states {
		for _, s := range breakerStates {
			v := 0.0
			if st == s.state {
				v = 1
			}
			ch <- prometheus.MustNewConstMetric(breakerStateDesc, prometheus.GaugeValue, v, name, s.label)
		}
	}
}
