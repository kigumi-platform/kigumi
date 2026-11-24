package server

import (
	"crypto/subtle"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/session"
	"kigumi.sadman.xyz/kigumi/internal/tracing"
)

type metrics struct {
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	// rateLimited counts requests refused over a rate limit.
	rateLimited *prometheus.CounterVec
	// capRequests counts capability calls by caller and provider: the
	// edges of the plugins' service graph.
	capRequests *prometheus.CounterVec
	// httpRequests and httpDuration count every request core takes, by
	// core's own route pattern.
	httpRequests *prometheus.CounterVec
	httpDuration *prometheus.HistogramVec
	// signins counts the sign-ins core saw through to a session, or not.
	signins *prometheus.CounterVec
}

func newMetrics(pr *prometheus.Registry, reg *registry.Registry) *metrics {
	m := &metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_requests_total",
			Help: "Requests forwarded to plugins by plugin, the plugin's route pattern and status code.",
		}, []string{"plugin", "route", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kigumi_request_duration_seconds",
			Help:    "Forwarded request duration by plugin and the plugin's route pattern, streams apart.",
			Buckets: prometheus.DefBuckets,
		}, []string{"plugin", "route"}),
		rateLimited: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_rate_limited_total",
			Help: "Requests refused over a rate limit, by kind of caller (user or anonymous).",
		}, []string{"kind"}),
		capRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_cap_requests_total",
			Help: "Capability calls by capability, caller (a plugin, or browser), provider and status code.",
		}, []string{"capability", "caller", "provider", "code"}),
		httpRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_http_requests_total",
			Help: "Requests core took by its route pattern and status code.",
		}, []string{"route", "code"}),
		httpDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kigumi_http_request_duration_seconds",
			Help:    "How long core took to answer by its route pattern, streams apart.",
			Buckets: prometheus.DefBuckets,
		}, []string{"route"}),
		signins: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_auth_signins_total",
			Help: "Sign-ins handed to core by auth plugins with auth.sessions: core, by plugin and result: success (a session started), refused (core would not take it) or error (core could not).",
		}, []string{"provider", "result"}),
	}
	pr.MustRegister(m.requests, m.duration, m.rateLimited, m.capRequests, m.httpRequests, m.httpDuration, m.signins, &upCollector{reg})
	return m
}

// upCollector reports plugin readiness at scrape time.
type upCollector struct{ reg *registry.Registry }

var upDesc = prometheus.NewDesc("kigumi_plugin_up", "1 when the plugin is ready.", []string{"plugin"}, nil)

func (c *upCollector) Describe(ch chan<- *prometheus.Desc) { ch <- upDesc }

func (c *upCollector) Collect(ch chan<- prometheus.Metric) {
	for _, st := range c.reg.States() {
		v := 0.0
		if st.Status == registry.StatusReady {
			v = 1
		}
		ch <- prometheus.MustNewConstMetric(upDesc, prometheus.GaugeValue, v, st.Name)
	}
}

// Sign-in results, for kigumi_auth_signins_total.
const (
	signinSuccess = "success"
	signinRefused = "refused"
	signinError   = "error"
)

// signin counts a sign-in through provider; "" is one core cannot tie to
// a plugin, such as an expired ticket.
func (s *server) signin(provider, result string) {
	if provider == "" {
		provider = "unknown"
	}
	s.metrics.signins.WithLabelValues(provider, result).Inc()
}

// restartCollector reports the plugins' process restarts at scrape time.
type restartCollector struct{ reg *registry.Registry }

var restartsDesc = prometheus.NewDesc("kigumi_plugin_restarts_total",
	"Restarts of a managed plugin's process by reason: Exited (it ended by itself) or LivenessFailed (core ended it for not answering its health checks).",
	[]string{"plugin", "reason"}, nil)

func (c *restartCollector) Describe(ch chan<- *prometheus.Desc) { ch <- restartsDesc }

func (c *restartCollector) Collect(ch chan<- prometheus.Metric) {
	var ms []prometheus.Metric
	c.reg.RestartsByReason(func(plugin, reason string, n int) {
		ms = append(ms, prometheus.MustNewConstMetric(restartsDesc, prometheus.CounterValue, float64(n), plugin, reason))
	})
	for _, m := range ms {
		ch <- m
	}
}

// sessionsCollector reports the sessions in force at scrape time.
type sessionsCollector struct{ store *session.Store }

var sessionsDesc = prometheus.NewDesc("kigumi_sessions_active", "Sign-in sessions core keeps that are in force.", nil, nil)

func (c *sessionsCollector) Describe(ch chan<- *prometheus.Desc) { ch <- sessionsDesc }

func (c *sessionsCollector) Collect(ch chan<- prometheus.Metric) {
	if c.store == nil { // no auth plugin keeps its sessions with core
		return
	}
	ch <- prometheus.MustNewConstMetric(sessionsDesc, prometheus.GaugeValue, float64(c.store.Active()))
}

// routeHeader is the response header a plugin names the route pattern that
// answered with, such as "GET /api/things/{id}", so core's metrics count
// by route without raw paths. Core removes it before the client sees it.
const routeHeader = "X-Kigumi-Route"

// browserCaller is the caller of a capability call a browser made.
const browserCaller = "browser"

const (
	// maxRoutes is how many routes of a plugin core counts apart; the
	// rest are otherRoute, so a plugin cannot grow core's metrics.
	maxRoutes   = 64
	maxRouteLen = 200
	otherRoute  = "other"
)

// routePattern is a net/http ServeMux pattern: an optional method, then
// a path with {wildcards}.
var routePattern = regexp.MustCompile(`^(?:[A-Z]{3,7} )?/[A-Za-z0-9._~/{}$*:@!+,;=-]*$`)

// routeLabels hands out the route label of each plugin's requests.
type routeLabels struct {
	mu   sync.Mutex
	seen map[string]map[string]bool
}

// label is the route label of a plugin's answer naming route: "" when it
// named none, otherRoute when it is not a pattern or past maxRoutes.
func (l *routeLabels) label(plugin, route string) string {
	if route == "" {
		return ""
	}
	if len(route) > maxRouteLen || !routePattern.MatchString(route) {
		return otherRoute
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen == nil {
		l.seen = map[string]map[string]bool{}
	}
	routes := l.seen[plugin]
	if routes[route] {
		return route
	}
	if len(routes) >= maxRoutes {
		return otherRoute
	}
	if routes == nil {
		routes = map[string]bool{}
		l.seen[plugin] = routes
	}
	routes[route] = true
	return route
}

// countHTTP counts a request core took under its route pattern.
func (s *server) countHTTP(pattern string, r *http.Request, sw *codeWriter, start time.Time) {
	code := sw.code
	if code == 0 {
		code = http.StatusOK
	}
	s.metrics.httpRequests.WithLabelValues(pattern, strconv.Itoa(code)).Inc()
	if !isStream(r) {
		observe(s.metrics.httpDuration.WithLabelValues(pattern), r, time.Since(start))
	}
}

// observe records d, with r's trace as its exemplar when it has one.
func observe(o prometheus.Observer, r *http.Request, d time.Duration) {
	if ex := tracing.Exemplar(r.Context()); ex != nil {
		o.(prometheus.ExemplarObserver).ObserveWithExemplar(d.Seconds(), ex)
		return
	}
	o.Observe(d.Seconds())
}

// codeWriter remembers the status an answer started with.
type codeWriter struct {
	http.ResponseWriter
	code int
}

func (w *codeWriter) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *codeWriter) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Flush lets streams through, as the events watch.
func (w *codeWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection.
func (w *codeWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// serveMetrics answers the Prometheus scrape, with the bearer token when
// one is set.
func (s *server) serveMetrics(w http.ResponseWriter, r *http.Request) {
	if s.metricsToken != "" {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(s.metricsToken)) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="kigumi metrics"`)
			writeError(w, http.StatusUnauthorized, "unauthenticated", "metrics need the scrape token")
			return
		}
	}
	s.promH.ServeHTTP(w, r)
}
