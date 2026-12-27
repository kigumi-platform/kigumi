package server

import (
	"cmp"
	"crypto/subtle"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi/internal/plugin"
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
	// undeclared counts plugins' checks of permissions no one declares.
	undeclared *prometheus.CounterVec
	// withheld counts checks denied as withheld from the plugin that
	// called for the user.
	withheld *prometheus.CounterVec
	// auditRefused counts actions refused because the audit log could not
	// take their event.
	auditRefused prometheus.Counter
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
			Help: "Requests refused over a rate limit, by kind: user, anonymous, metrics (scrapes beyond those at once) or metrics_token (wrong scrape tokens).",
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
		undeclared: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_permission_undeclared_total",
			Help: "Permission checks plugins asked of a permission no one declares, which core denied, by plugin.",
		}, []string{"plugin"}),
		withheld: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_permission_withheld_total",
			Help: "Permission checks core denied because the plugin that called for the user does not take the permission (manifest delegation), by the plugin that asked.",
		}, []string{"plugin"}),
		auditRefused: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kigumi_audit_actions_refused_total",
			Help: "Actions core refused, 503 audit_unavailable, because the audit log could not take their event (audit.onFailure: refuse).",
		}),
	}
	for _, kind := range limitKinds {
		m.rateLimited.WithLabelValues(kind)
	}
	pr.MustRegister(m.requests, m.duration, m.rateLimited, m.capRequests, m.httpRequests, m.httpDuration, m.undeclared, m.withheld, m.auditRefused, &upCollector{reg})
	return m
}

// upCollector reports the plugins' state at scrape time: whether each is
// ready, its status, and the conditions it reports of itself.
type upCollector struct{ reg *registry.Registry }

var (
	upDesc     = prometheus.NewDesc("kigumi_plugin_up", "1 when the plugin is ready.", []string{"plugin"}, nil)
	statusDesc = prometheus.NewDesc("kigumi_plugin_status",
		"1 for the plugin's status, 0 for the others: starting, ready, degraded, unhealthy or stopped.", []string{"plugin", "status"}, nil)
	replicasDesc = prometheus.NewDesc("kigumi_plugin_replicas",
		"Replicas of a plugin that runs elsewhere, by state: ready (it takes traffic), notReady, unreachable or waiting (it answers and takes none yet).", []string{"plugin", "state"}, nil)
	conditionDesc = prometheus.NewDesc("kigumi_plugin_condition",
		"1 for the status of each condition the plugin reports of itself (its health answer), 0 for the others: True, False or Unknown; severity is how bad False is: Error, Warning or Info.", []string{"plugin", "type", "status", "severity"}, nil)
)

// pluginStatuses are the registry's, for kigumi_plugin_status.
var pluginStatuses = []registry.Status{registry.StatusStarting, registry.StatusReady, registry.StatusDegraded, registry.StatusUnhealthy, registry.StatusStopped}

// conditionStatuses are a condition's, for kigumi_plugin_condition.
var conditionStatuses = []string{"True", "False", "Unknown"}

func (c *upCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- upDesc
	ch <- statusDesc
	ch <- conditionDesc
	ch <- replicasDesc
}

func (c *upCollector) Collect(ch chan<- prometheus.Metric) {
	oneHot := func(desc *prometheus.Desc, on bool, labels ...string) {
		v := 0.0
		if on {
			v = 1
		}
		ch <- prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, v, labels...)
	}
	for _, d := range c.reg.Details() {
		oneHot(upDesc, d.Status == registry.StatusReady, d.Name)
		for _, s := range pluginStatuses {
			oneHot(statusDesc, d.Status == s, d.Name, string(s))
		}
		if d.Replicas != nil {
			n := map[string]int{}
			for _, r := range d.Replicas {
				n[r.State]++
			}
			for _, s := range plugin.ReplicaStates {
				ch <- prometheus.MustNewConstMetric(replicasDesc, prometheus.GaugeValue, float64(n[s]), d.Name, s)
			}
		}
		for _, cond := range d.Conditions {
			for _, s := range conditionStatuses {
				oneHot(conditionDesc, cond.Status == s, d.Name, cond.Type, s, cmp.Or(cond.Severity, plugin.SeverityError))
			}
		}
	}
}

// statusCollector reports, at scrape time, the replicas of core and core's
// own conditions as the status shows them: over all replicas, so each
// replica serves the same.
type statusCollector struct{ s *server }

var (
	coreReplicasDesc = prometheus.NewDesc("kigumi_replicas",
		"Replicas of core that share the database, by state: ready, notReady (it runs and takes no traffic) or missing (it stopped answering without shutting down). None without a database.", []string{"state"}, nil)
	coreConditionDesc = prometheus.NewDesc("kigumi_core_condition",
		"1 for the status of each of core's own conditions, as its status shows them, 0 for the others: True, False or Unknown; severity is how bad False is: Error, Warning or Info. The audit log's are in kigumi_audit_condition.", []string{"type", "status", "severity"}, nil)
)

func (c statusCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- coreReplicasDesc
	ch <- coreConditionDesc
}

func (c statusCollector) Collect(ch chan<- prometheus.Metric) {
	_, conds, replicas := c.s.everyStatus()
	if replicas != nil {
		n := map[string]int{}
		for _, r := range replicas {
			n[r.State]++
		}
		for _, s := range []string{replicaReady, replicaNotReady, replicaMissing} {
			ch <- prometheus.MustNewConstMetric(coreReplicasDesc, prometheus.GaugeValue, float64(n[s]), s)
		}
	}
	for _, cond := range conds {
		if strings.HasPrefix(cond.Type, "Audit") {
			continue
		}
		for _, s := range conditionStatuses {
			v := 0.0
			if cond.Status == s {
				v = 1
			}
			ch <- prometheus.MustNewConstMetric(coreConditionDesc, prometheus.GaugeValue, v, cond.Type, s, cmp.Or(cond.Severity, plugin.SeverityError))
		}
	}
}

// The rate limits, for kigumi_rate_limited_total.
const (
	limitUser         = "user"
	limitAnonymous    = "anonymous"
	limitWebhook      = "webhook"
	limitMetrics      = "metrics"       // scrapes beyond those at once
	limitMetricsToken = "metrics_token" // an address over its wrong scrape tokens
)

var limitKinds = []string{limitUser, limitAnonymous, limitWebhook, limitMetrics, limitMetricsToken}

// Sign-in results, for kigumi_auth_signins_total.
const (
	signinSuccess = "success"
	signinRefused = "refused"
	signinError   = "error"
)

var signinResults = []string{signinSuccess, signinRefused, signinError}

// signinCollector serves kigumi_auth_signins_total, each auth plugin whose
// sessions core keeps from 0 for every result once core knows it, so an
// increase() alert sees the first sign-in failing.
type signinCollector struct{ s *server }

func (c signinCollector) Describe(ch chan<- *prometheus.Desc) { c.s.metrics.signins.Describe(ch) }

func (c signinCollector) Collect(ch chan<- prometheus.Metric) {
	for _, st := range c.s.reg.States() {
		if _, ok := c.s.coreSessionProvider(st.Name); ok {
			for _, result := range signinResults {
				c.s.metrics.signins.WithLabelValues(st.Name, result)
			}
		}
	}
	c.s.metrics.signins.Collect(ch)
}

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

// Collect serves every plugin core knows from 0 for each reason, so an
// increase() alert sees the first restart.
func (c *restartCollector) Collect(ch chan<- prometheus.Metric) {
	type key struct{ plugin, reason string }
	n := map[key]int{}
	c.reg.RestartsByReason(func(plugin, reason string, count int) {
		n[key{plugin, reason}] = count
	})
	for _, st := range c.reg.States() {
		for _, reason := range registry.RestartReasons {
			n[key{st.Name, reason}] += 0
		}
	}
	for k, count := range n {
		ch <- prometheus.MustNewConstMetric(restartsDesc, prometheus.CounterValue, float64(count), k.plugin, k.reason)
	}
}

// sessionsCollector reports the sessions in force at scrape time.
type sessionsCollector struct{ store session.Store }

var sessionsDesc = prometheus.NewDesc("kigumi_sessions_active", "Sign-in sessions core keeps that are in force.", nil, nil)

func (c *sessionsCollector) Describe(ch chan<- *prometheus.Desc) { ch <- sessionsDesc }

func (c *sessionsCollector) Collect(ch chan<- prometheus.Metric) {
	if c.store == nil { // no auth plugin keeps its sessions with core
		return
	}
	if n, err := c.store.Active(); err == nil { // absent while the database is away
		ch <- prometheus.MustNewConstMetric(sessionsDesc, prometheus.GaugeValue, float64(n))
	}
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

// The guard on the scrape, which reads every plugin's metrics: at most
// maxScrapes at once, and few wrong tokens from an address.
const maxScrapes = 8

var scrapeTokenFailures = Rate{PerMinute: 10, Burst: 10}

// serveMetrics answers the Prometheus scrape, with the bearer token when
// one is set. An address that sent too many wrong tokens is refused before
// its token is looked at, so it cannot go on guessing; a scrape beyond
// maxScrapes at once is refused rather than queued, as its scraper will
// come again.
func (s *server) serveMetrics(w http.ResponseWriter, r *http.Request) {
	if s.metricsToken != "" {
		c := clientFrom(r)
		key := "ip:" + c.ip
		if c.unknownProxy {
			key = "" // every caller behind the proxy has its address
		}
		if retry := s.scrapeFails.peek(key); retry > 0 {
			s.metrics.rateLimited.WithLabelValues(limitMetricsToken).Inc()
			writeRateLimited(w, &errRateLimited{retry})
			return
		}
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(s.metricsToken)) != 1 {
			if key != "" {
				if _, started := s.scrapeFails.take(key); started {
					s.log.Warn("too many wrong metrics tokens", "ip", s.keptIP(c.ip))
				}
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="kigumi metrics"`)
			writeError(w, http.StatusUnauthorized, "unauthenticated", "metrics need the scrape token")
			return
		}
	}
	select {
	case s.scrapes <- struct{}{}:
		defer func() { <-s.scrapes }()
	default:
		s.metrics.rateLimited.WithLabelValues(limitMetrics).Inc()
		writeRateLimited(w, &errRateLimited{time.Second})
		return
	}
	s.promH.ServeHTTP(w, r)
}
