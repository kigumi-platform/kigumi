// Package server is core's HTTP surface: its own /_kigumi endpoints and the
// reverse proxy to plugins.
package server

import (
	"cmp"
	"context"
	"errors"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel/trace"

	"kigumi.sadman.xyz/kigumi/internal/audit"
	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/session"
	"kigumi.sadman.xyz/kigumi/internal/store"
	"kigumi.sadman.xyz/kigumi/internal/tracing"
)

// Options configures the server.
type Options struct {
	// AccessLog takes the access lines; nil is Logger. AccessMode is
	// telemetry.log.access.mode: all (default), errors or off.
	AccessLog  *slog.Logger
	AccessMode string

	// MetricsToken, when set, is the bearer token /_kigumi/metrics wants.
	MetricsToken string
	// MetricsElsewhere serves the metrics only through Metrics, on an
	// address of their own: core's own listener answers 404 for them.
	MetricsElsewhere bool

	Registry *registry.Registry
	// Settings is what kigumi.yml says of the plugins now; nil is nothing.
	// The same as Auth's.
	Settings func() *PluginSettings
	Signer   *identity.Signer
	Auth     Authenticator // nil means AnonymousAuth
	Logger   *slog.Logger  // nil discards logs

	// Permissions, when set, checks plugin.access before proxying to a plugin
	// and when building the nav.
	Permissions *PermissionChecker

	// Collectors are more metrics for /_kigumi/metrics, such as the
	// contract check's.
	Collectors []prometheus.Collector
	// Tracing makes a span of each request; nil traces nothing.
	Tracing *tracing.Tracing

	// Sessions keeps the sign-ins of auth providers with auth.sessions: core;
	// the same store as Auth's. Nil turns core's sign-in endpoints off.
	Sessions session.Store
	// Leaving, when set, is true once core is about to stop and its load
	// balancer should send requests elsewhere.
	Leaving func() bool
	// Joined, when set, is false until the other replicas of core can check
	// what this one signs: it takes no traffic before.
	Joined func() bool
	// Logins keeps the sign-ins in progress. Nil keeps them in memory.
	Logins session.Logins

	// Pickers are the named pickers GET /_kigumi/pickers serves, defaults
	// included.
	Pickers func() map[string]config.Picker

	// PermissionsOn says whether Permissions applies now: plugins come and
	// go. Nil is always.
	PermissionsOn func() bool
	// Database answers where a plugin that runs elsewhere keeps its
	// records; nil is nowhere but its own file.
	Database DatabaseFunc
	// Conditions are core's own conditions beside its audit log's.
	Conditions func() []plugin.Condition
	// Replicas are those of core that share its database, nil without one.
	Replicas *store.Replicas

	// RateLimits bound how often users and browsers may call core; zero
	// rates are no limit.
	RateLimits RateLimits
	// LimitSync has this replica of core count its limits, those of plugins
	// too, together with the others. nil = it counts alone.
	LimitSync *LimitSync
	// First says whether this replica of core is the one that does what one
	// has to for all, such as serve the metrics of plugins that run
	// elsewhere, which every replica could read. nil = it is the only one.
	First func() bool

	// OwnerMaxIdle is Auth's, for GET /_kigumi/users/activity: how long
	// after their owner was last active delegated credentials stop.
	OwnerMaxIdle time.Duration
	// GroupMap is Auth's, for the sign-ins plugins hand over.
	GroupMap *GroupMap
	// Observers is Auth's, told of each sign-in to a session core keeps.
	Observers *SigninObservers
	// TrustedProxies are the proxies whose X-Forwarded-For core believes,
	// to tell where a request came from.
	TrustedProxies []netip.Prefix
	// RecentSignIn is auth.sessions.recentSignIn: how long a sign-in
	// counts as recent.
	RecentSignIn time.Duration
	// Events is the event hub; nil makes one with the defaults.
	Events *EventHub
	// Restart restarts a managed plugin's process (POST
	// /_kigumi/plugins/{name}/restart): ErrNotManaged for one core does
	// not run, a *BusyError while every replica does something else. by is who
	// asked. With onlyNotReady it leaves the replicas whose plugin is ready:
	// ErrAllReady when all are, ErrOthersUnknown when that can't be told. Nil
	// answers that core restarts none.
	Restart func(ctx context.Context, name, by string, onlyNotReady bool) (EveryReplica, error)
	// CallTimeout is how long a plugin has to start its answer, what it
	// calls meanwhile included; plugin.HeaderTimeout when zero.
	CallTimeout time.Duration
	// Reload reads kigumi.yml again and applies it (POST
	// /_kigumi/config/reload): a *RejectedConfig for one it cannot take, a
	// *BusyError as Restart. Nil answers that core reloads nothing.
	Reload func(ctx context.Context, by string) (*Reload, error)
	// Managed reports whether core runs the plugin's process, which
	// Restart can restart; nil is none.
	Managed func(name string) bool
	// Version is core's. Users who are not guests get it in /_kigumi/me
	// unless HideVersion; plugins and users with core.status.read get it
	// in /_kigumi/status. "" tells it nobody.
	Version     string
	HideVersion bool
	// Dev is what kigumi dev is doing, nil without it. Core then listens on
	// this computer only, and tells its pages (GET /_kigumi/dev).
	Dev *Dev
	// Timezone is kigumi.yml's timezone, for /_kigumi/me.
	Timezone string
	// Browser takes the UI's pages' telemetry (telemetry.browser); nil
	// answers 404 at /_kigumi/telemetry/browser and tells pages nothing.
	Browser *BrowserTelemetry
	// Audit records who did what in the audit trail; nil records nothing.
	Audit *Audit
}

// settings is what kigumi.yml says of the plugins now.
func (s *server) settings() *PluginSettings { return settingsOf(s.live) }

// perms is the permission checker, or nil while permissions are off.
func (s *server) perms() *PermissionChecker {
	if s.checker == nil || s.permissionsOn != nil && !s.permissionsOn() {
		return nil
	}
	return s.checker
}

type server struct {
	dev        *Dev // see Options.Dev
	accessLog  *slog.Logger
	accessMode string

	// routeLabels are the plugin routes the metrics count apart.
	routeLabels      routeLabels
	metricsToken     string
	metricsElsewhere bool
	gatherer         prometheus.Gatherer
	// scrapes holds a place for each scrape answering; scrapeFails counts
	// wrong metrics tokens by address.
	scrapes     chan struct{}
	scrapeFails *limiter

	reg    *registry.Registry
	signer *identity.Signer
	// chains are the call chains of the capability calls in flight.
	chains      *callChains
	callTimeout time.Duration
	auth        Authenticator
	limits      *rateLimiter
	// browser and browserLimit take pages' telemetry; see Options.Browser.
	browser      *BrowserTelemetry
	browserLimit *limiter
	// trustedProxies are Options.TrustedProxies; unknownProxy warns, once,
	// of requests through a proxy core does not trust.
	trustedProxies []netip.Prefix
	unknownProxy   sync.Once
	recentSignIn   time.Duration
	log            *slog.Logger
	conditions     func() []plugin.Condition
	replicas       *store.Replicas
	live           func() *PluginSettings
	reload         func(ctx context.Context, by string) (*Reload, error)
	checker        *PermissionChecker // see perms
	permissionsOn  func() bool
	// sessions and pending are core's sessions and the sign-ins in progress.
	sessions session.Store
	pending  session.Logins
	joined   func() bool
	leaving  func() bool
	metrics  *metrics
	promH    http.Handler
	jwksH    http.Handler
	mux      *http.ServeMux

	database     DatabaseFunc
	restart      func(ctx context.Context, name, by string, onlyNotReady bool) (EveryReplica, error)
	managed      func(name string) bool
	version      string // core's, see Options.Version
	hideVersion  bool
	timezone     string // kigumi.yml's, see Options.Timezone
	pickers      func() map[string]config.Picker
	pickerChecks *pickerChecks
	ownerMaxIdle time.Duration
	groupMap     *GroupMap
	observers    *SigninObservers
	hub          *hub
	breakers     *breakers
	tracing      *tracing.Tracing
	// audit is Options.Audit; decisions are the permission decisions
	// recorded lately, and refusals the plugins refused, so neither is
	// recorded again and again.
	audit     *Audit
	holds     *audit.Holds
	decisions *repeats
	refusals  *repeats
	// auditReports limits the events each plugin reports.
	auditReports *limiter
}

// New returns the core HTTP handler.
func New(opts Options) http.Handler {
	if opts.Logins == nil {
		opts.Logins = session.NewLogins()
	}
	s := &server{
		dev:      opts.Dev,
		database: opts.Database,
		restart:  opts.Restart,
		managed:  opts.Managed,
		version:  opts.Version,
		// hideVersion keeps it from users, not from admins.
		hideVersion: opts.HideVersion,
		timezone:    opts.Timezone,
		reg:         opts.Registry,
		signer:      opts.Signer,
		chains:      newCallChains(),
		callTimeout: cmp.Or(opts.CallTimeout, plugin.HeaderTimeout),
		breakers:    newBreakers(nil),
		auth:        opts.Auth,
		limits:      newRateLimiter(opts.RateLimits, nil),
		browser:     opts.Browser,

		trustedProxies: opts.TrustedProxies,
		recentSignIn:   opts.RecentSignIn,
		log:            opts.Logger,
		checker:        opts.Permissions,
		permissionsOn:  opts.PermissionsOn,
		conditions:     opts.Conditions,
		replicas:       opts.Replicas,
		reload:         opts.Reload,

		sessions: opts.Sessions,
		pending:  opts.Logins,
		joined:   opts.Joined,
		leaving:  opts.Leaving,

		pickers:      opts.Pickers,
		pickerChecks: newPickerChecks(),
		ownerMaxIdle: opts.OwnerMaxIdle,

		live:         opts.Settings,
		groupMap:     opts.GroupMap,
		observers:    opts.Observers,
		tracing:      opts.Tracing,
		audit:        opts.Audit,
		holds:        auditHolds(opts.Audit),
		decisions:    newRepeats(),
		refusals:     newRepeats(),
		auditReports: newLimiter(auditReportRate, time.Now),
	}
	s.breakers.refuse = s.gatewayError
	if s.checker != nil && s.audit != nil {
		s.checker.record = func(ctx context.Context, id identity.Identity, checks []check, allow []bool, reasons []string, provider string) {
			s.recordDecisions(ctx, &id, "", checks, allow, reasons, provider)
		}
	}
	if s.auth == nil {
		s.auth = AnonymousAuth{}
	}
	if s.log == nil {
		s.log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if opts.Events == nil {
		opts.Events = NewEventHub(EventsOptions{})
	}
	s.hub = opts.Events.h
	promReg := prometheus.NewRegistry()
	s.metrics = newMetrics(promReg, s.reg)
	promReg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		&restartCollector{s.reg}, &sessionsCollector{s.sessions})
	promReg.MustRegister(s.hub.collectors()...)
	promReg.MustRegister(breakerCollector{s.breakers, s.reg}, signinCollector{s}, statusCollector{s})
	promReg.MustRegister(newPluginMetrics(s.reg, s.log, opts.Settings, opts.First))
	promReg.MustRegister(opts.Collectors...)
	if b := opts.Browser; b != nil {
		promReg.MustRegister(b.Sink.Collectors()...)
		s.browserLimit = newLimiter(b.Rate, time.Now)
		opts.LimitSync.share("browser", s.browserLimit)
	}
	s.promH = promhttp.HandlerFor(promReg, promhttp.HandlerOpts{EnableOpenMetrics: true}) // exemplars need OpenMetrics
	s.gatherer = promReg
	s.metricsToken, s.metricsElsewhere = opts.MetricsToken, opts.MetricsElsewhere
	s.scrapes, s.scrapeFails = make(chan struct{}, maxScrapes), newLimiter(scrapeTokenFailures, time.Now)
	opts.LimitSync.share("user", s.limits.user)
	opts.LimitSync.share("anonymous", s.limits.anonymous)
	opts.LimitSync.share("webhook", s.limits.webhook)
	opts.LimitSync.share("metrics-token", s.scrapeFails)
	opts.LimitSync.share("audit-reports", s.auditReports)
	opts.LimitSync.share("publish", s.hub.limit)
	s.accessLog, s.accessMode = cmp.Or(opts.AccessLog, s.log), cmp.Or(opts.AccessMode, accessAll)
	s.jwksH = s.signer.JWKSHandler()
	s.mux = http.NewServeMux()
	for _, rt := range s.routes() {
		s.mux.HandleFunc(rt.pattern, rt.handler)
	}
	if root := s.trustRootPlugins(); len(root) > 0 && s.reg != nil {
		s.log.Info("plugins that call unscoped, as the trust root (auth.v1, permission.v1 and catalog.v1 providers); the others call as their service account or themselves", "plugins", root)
	}
	return &handler{s}
}

// handler is core's HTTP surface, as New answers it.
type handler struct{ s *server }

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) { h.s.route(w, r) }

// Metrics answers the Prometheus metrics of h, a handler New made, at
// /metrics and /_kigumi/metrics, for an address of their own
// (Options.MetricsElsewhere); with its token when Options.MetricsToken is
// set. Anything else is 404.
func Metrics(h http.Handler) http.Handler {
	s := h.(*handler).s
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", s.serveMetrics)
	mux.HandleFunc("GET /_kigumi/metrics", s.serveMetrics)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, withClient(r, s.trustedProxies))
	})
}

// Gatherer is what h, a handler New made, serves as metrics, for sending
// them elsewhere as well.
func Gatherer(h http.Handler) prometheus.Gatherer { return h.(*handler).s.gatherer }

// route is a single entry of core's HTTP surface. Patterns use net/http's
// syntax, whose wildcards are OpenAPI's path templates, so a test checks the
// table against spec/core/openapi.yml in both directions.
type route struct {
	pattern string
	handler http.HandlerFunc
	// undocumented, when set, says why core's own document leaves the route
	// out: it forwards to plugins, whose documents cover it.
	undocumented string
}

const (
	capCalls     = "capability calls: each capability's contract in spec/capabilities"
	browserCalls = "browser capability calls: each capability's browser document"
	mountCalls   = "plugin APIs and pages: each plugin's own document"
	unknownCore  = "unknown /_kigumi paths: 404"
)

// routes lists core's endpoints. net/http picks the most specific pattern, so
// order does not matter; the catch-alls send everything else to plugins.
func (s *server) routes() []route {
	notFoundH := func(w http.ResponseWriter, _ *http.Request) { notFound(w) }
	api := func(w http.ResponseWriter, r *http.Request) {
		s.serveMount(w, r, strings.TrimPrefix(r.URL.Path, "/api"))
	}
	mount := func(w http.ResponseWriter, r *http.Request) { s.serveMount(w, r, r.URL.Path) }
	return []route{
		{pattern: "GET /_kigumi/health", handler: s.handleHealth},
		{pattern: "GET /_kigumi/plugins", handler: func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, s.reg.States())
		}},
		{pattern: "GET /_kigumi/nav", handler: s.handleNav},
		{pattern: "GET /_kigumi/me", handler: s.handleMe},
		{pattern: "GET " + devPath, handler: s.handleDev},
		{pattern: "GET /_kigumi/apis", handler: s.handleAPIs},
		{pattern: "GET /_kigumi/openapi/{name}", handler: s.handleOpenAPI},
		{pattern: "GET /_kigumi/jwks", handler: func(w http.ResponseWriter, r *http.Request) { s.jwksH.ServeHTTP(w, r) }},
		{pattern: "GET /_kigumi/metrics", handler: func(w http.ResponseWriter, r *http.Request) {
			if s.metricsElsewhere {
				notFound(w)
				return
			}
			s.serveMetrics(w, r)
		}},
		{pattern: "GET /_kigumi/permissions", handler: s.handlePermissions},
		{pattern: "GET /_kigumi/notification-topics", handler: s.handleTopics},
		{pattern: "GET " + eventsPath, handler: s.handleEvents},
		{pattern: "POST " + eventsPath, handler: s.handlePublishEvents},
		{pattern: "POST " + auditReportPath, handler: s.handleAuditReport},
		{pattern: "GET " + eventWatchersPath, handler: s.handleEventWatchers},
		{pattern: "GET " + eventTypesPath, handler: s.handleEventTypes},
		{pattern: "GET " + statusPath, handler: s.handleStatus},
		{pattern: "POST /_kigumi/plugins/{name}/restart", handler: s.handleRestart},
		{pattern: "POST /_kigumi/config/reload", handler: s.handleReload},
		{pattern: "GET " + holdsPath, handler: s.handleHolds},
		{pattern: "POST " + holdsPath, handler: s.handlePlaceHold},
		{pattern: "POST " + holdsPath + "/{id}/release", handler: s.handleReleaseHold},
		{pattern: "GET " + userActivityPath, handler: s.handleUserActivity},
		{pattern: "GET " + userPreferencesPath, handler: s.handleUserPreferences},
		{pattern: "PUT " + myPreferencesPath, handler: s.handlePutMyPreferences},
		{pattern: "GET /_kigumi/providers/{capability}", handler: s.handleProviders},
		{pattern: "GET " + pickersPath, handler: s.handlePickers},
		{pattern: "GET /_kigumi/ui/{file}", handler: s.uiAsset},
		{pattern: "POST " + browserTelemetryPath + "/{signal}", handler: s.handleBrowserTelemetry},
		{pattern: "GET " + loginPath, handler: s.handleLogin},
		{pattern: "POST /_kigumi/login/tickets", handler: s.handleTicket},
		{pattern: "GET " + databasePath, handler: s.handleDatabase},
		{pattern: "POST " + serviceIdentitiesPath, handler: s.handleServiceIdentity},
		{pattern: "GET " + loginCompletePath, handler: s.handleLoginComplete},
		{pattern: "GET " + reauthPath, handler: s.handleReauth},
		{pattern: "POST " + logoutPath, handler: s.handleLogout},
		{pattern: "POST " + sessionsEndPath, handler: s.handleSessionsEnd},
		{pattern: "GET " + sessionsPath, handler: s.handleSessionsList},
		{pattern: "DELETE " + sessionsPath, handler: s.handleSessionsEndAll},
		{pattern: "DELETE " + sessionsPath + "/{id}", handler: s.handleSessionEnd},
		{pattern: pluginCapPrefix, handler: s.pluginCapability, undocumented: capCalls},
		{pattern: pluginCapPrefix + "/", handler: s.pluginCapability, undocumented: capCalls},
		{pattern: "/_kigumi", handler: notFoundH, undocumented: unknownCore},
		{pattern: "/_kigumi/", handler: notFoundH, undocumented: unknownCore},
		{pattern: browserCapPrefix, handler: s.browserCapability, undocumented: browserCalls},
		{pattern: browserCapPrefix + "/", handler: s.browserCapability, undocumented: browserCalls},
		{pattern: "/api", handler: api, undocumented: mountCalls},
		{pattern: "/api/", handler: api, undocumented: mountCalls},
		{pattern: "GET /{$}", handler: func(w http.ResponseWriter, r *http.Request) {
			if _, ok := s.reg.ByMount("/"); ok {
				mount(w, r)
				return
			}
			s.handleRoot(w, r)
		}, undocumented: "the home page, unless a plugin is mounted at /"},
		{pattern: "/", handler: mount, undocumented: mountCalls},
	}
}

// untraced are the routes polled all the time, by load balancers and
// scrapers, whose spans would bury the rest.
var untraced = map[string]bool{"GET " + devPath: true, "GET /_kigumi/health": true, "GET /_kigumi/metrics": true}

// route rejects unclean paths and dispatches through the route table.
func (s *server) route(w http.ResponseWriter, r *http.Request) {
	if !cleanPath(r.URL.Path) {
		writeError(w, http.StatusBadRequest, "bad_path", "path must not contain empty or dot segments")
		return
	}
	_, pattern := s.mux.Handler(r)
	if pattern == "" {
		// net/http's own answer, a trailing-slash redirect: core has no such
		// route.
		notFound(w)
		return
	}
	// One request id for the access line, the plugins and the answer.
	rid := r.Header.Get("X-Request-Id")
	if !requestIDPattern.MatchString(rid) {
		rid = newRequestID()
		r.Header.Set("X-Request-Id", rid)
	}
	w.Header().Set("X-Request-Id", rid)
	info := &accessInfo{rid: rid, method: r.Method, route: pattern}
	if _, p, ok := strings.Cut(pattern, " "); ok {
		info.route = p
	}
	r = withClient(r.WithContext(context.WithValue(r.Context(), accessKey{}, info)), s.trustedProxies)
	if s.audit != nil {
		info.source = s.auditSource(r)
	}
	aw := &accessWriter{ResponseWriter: w, info: info}
	start := time.Now()
	defer s.logAccess(r, pattern, rid, aw, start)
	caller, fromPlugin := s.callerFromToken(r)
	if fromPlugin {
		info.subject = "plugin:" + caller.Name // until it forwards a user's identity
		info.caller = caller.Name
	}
	var inner http.ResponseWriter = aw
	if info.audit = s.auditCallFor(r, pattern); info.audit != nil {
		if !s.auditGate(aw, r, info.audit) {
			return
		}
		auw := &auditWriter{ResponseWriter: aw}
		inner = auw
		defer s.recordCall(r, info, auw)
	}
	cw := &codeWriter{ResponseWriter: inner}
	span := pattern
	if !strings.Contains(span, " ") {
		span = r.Method + " " + span
	}
	// Counted within the span, so the latency's exemplar is its trace.
	serve := func(w http.ResponseWriter, r *http.Request) {
		defer s.countHTTP(pattern, r, cw, start)
		info.trace = trace.SpanContextFromContext(r.Context())
		s.mux.ServeHTTP(w, r)
	}
	if untraced[pattern] {
		serve(cw, r)
		return
	}
	// A plugin's trace is continued, and a page's while browser telemetry
	// is on; anyone else's only linked.
	s.tracing.Serve(cw, r, span, fromPlugin || s.fromPage(r), http.HandlerFunc(serve))
}

var errNoIdentity = errors.New("no identity")

func isGetOrHead(r *http.Request) bool {
	return r.Method == http.MethodGet || r.Method == http.MethodHead
}

// serveMount proxies to the plugin mounted at path. During boot it answers
// 503 instead when a plugin that is not registered yet owns a longer mount
// matching path (so a registered parent mount does not take its requests), and
// 404 when no plugin serves path.
func (s *server) serveMount(w http.ResponseWriter, r *http.Request, path string) {
	e, ok := s.reg.ByMount(path)
	if pending := s.reg.Pending(path); pending != "" && (!ok || len(pending) > len(e.Mount)) {
		writeError(w, http.StatusServiceUnavailable, "starting", "core is starting")
		return
	}
	if !ok {
		notFound(w)
		return
	}
	s.proxy(w, r, e)
}

// cleanPath reports whether the decoded path is absolute and free of empty,
// "." and ".." segments. One trailing slash is allowed.
func cleanPath(p string) bool {
	if !strings.HasPrefix(p, "/") {
		return false
	}
	rest := strings.TrimSuffix(p[1:], "/")
	if rest == "" {
		return p == "/"
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func notFound(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, "not_found", "not found")
}

// handleHealth serves GET /_kigumi/health, whether core can take traffic:
// 200 while sign-in works and so do permissions and the catalog when they
// are installed, whatever other plugins do; one broken plugin must not take
// a load balancer's traffic from the rest.
func (s *server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	states := s.reg.States()
	plugins := make(map[string]registry.Status, len(states))
	status, code := "ok", http.StatusOK
	for _, st := range states {
		plugins[st.Name] = st.Status
		if st.Status != registry.StatusReady {
			status = "degraded"
		}
	}
	for _, c := range trustRootCapabilities {
		names := s.reg.Providers(c)
		if len(names) == 0 && c != authCapability && !s.reg.HasProvider(c) {
			continue // not installed
		}
		if !slices.ContainsFunc(names, func(n string) bool {
			return plugins[n] == registry.StatusReady || plugins[n] == registry.StatusDegraded
		}) {
			status, code = "unavailable", http.StatusServiceUnavailable
		}
	}
	if s.joined != nil && !s.joined() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "unavailable", "reason": "core has not connected to its database yet", "plugins": plugins})
		return
	}
	if s.leaving != nil && s.leaving() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "unavailable", "reason": "core is stopping", "plugins": plugins})
		return
	}
	if status == "ok" {
		writeJSON(w, code, map[string]string{"status": status})
		return
	}
	writeJSON(w, code, map[string]any{"status": status, "plugins": plugins})
}

type navItem struct {
	Label string `json:"label"`
	Icon  string `json:"icon"`
	Order int    `json:"order"`
	Path  string `json:"path"`
	// Plugin is the plugin the item is of, which the shell's operator
	// names to give it another badge.
	Plugin string `json:"plugin"`
	// Badge is the badge.v1 badge it shows by default, plugin/id.
	Badge string `json:"badge,omitempty"`
}

// navEntry is a nav item and the plugin it belongs to.
type navEntry struct {
	plugin string
	item   navItem
}

func (s *server) navEntries() []navEntry {
	var entries []navEntry
	for _, st := range s.reg.States() {
		e, ok := s.reg.Get(st.Name)
		if !ok {
			continue
		}
		n := e.NavEntry()
		if n == nil {
			continue
		}
		item := navItem{
			Label:  n.Label,
			Icon:   n.Icon,
			Order:  n.Order,
			Path:   strings.TrimRight(e.Mount, "/") + "/" + strings.TrimLeft(e.Manifest.UI.Entry, "/"),
			Plugin: st.Name,
		}
		item.Badge = n.Badge
		entries = append(entries, navEntry{st.Name, item})
	}
	return entries
}

// navItems lists the nav items id may see: all of them without a permission
// checker, else those of plugins plugin.access allows (the auth
// providers stay listed, as they stay reachable). A nil id is anonymous. It
// fails closed.
func (s *server) navItems(ctx context.Context, id *identity.Identity) ([]navItem, error) {
	entries := s.navEntries()
	if s.perms() != nil {
		var names []string
		for _, e := range entries {
			if !s.isAuthProvider(e.plugin) {
				names = append(names, e.plugin)
			}
		}
		allowed := map[string]bool{}
		if len(names) > 0 {
			if id == nil {
				return nil, errNoIdentity
			}
			var err error
			if allowed, err = s.perms().Allowed(ctx, *id, names); err != nil {
				return nil, err
			}
		}
		entries = slices.DeleteFunc(entries, func(e navEntry) bool {
			return !allowed[e.plugin] && !s.isAuthProvider(e.plugin)
		})
	}
	items := make([]navItem, 0, len(entries))
	for _, e := range entries {
		items = append(items, e.item)
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Order != items[j].Order {
			return items[i].Order < items[j].Order
		}
		if items[i].Label != items[j].Label {
			return items[i].Label < items[j].Label
		}
		return items[i].Path < items[j].Path
	})
	return items, nil
}

// navIdentity authenticates the requester for a nav listing. With no
// permission checker nothing depends on who asks and it returns (nil, true).
// It returns false after writing a response when the request must not proceed.
func (s *server) navIdentity(w http.ResponseWriter, r *http.Request) (*identity.Identity, bool) {
	if s.perms() == nil {
		return nil, true
	}
	id, err := s.authenticate(r)
	if err != nil {
		s.authFailedFor(w, r, err)
		return nil, false
	}
	return s.requireIdentity(w, r, id, false)
}

func (s *server) handleNav(w http.ResponseWriter, r *http.Request) {
	id, ok := s.navIdentity(w, r)
	if !ok {
		return
	}
	items, err := s.navItems(r.Context(), id)
	if err != nil {
		s.permissionFailed(w, err)
		return
	}
	writeJSON(w, http.StatusOK, items)
}

var rootTmpl = template.Must(template.New("root").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>kigumi</title></head>
<body><h1>kigumi</h1><ul>
{{range .}}<li><a href="{{.Path}}">{{.Label}}</a></li>
{{end}}</ul></body></html>
`))

const permissionUnavailablePage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>kigumi</title></head>
<body><h1>Permissions unavailable</h1><p>Access could not be checked. Try again shortly.</p></body></html>
`

func (s *server) handleRoot(w http.ResponseWriter, r *http.Request) {
	if p, ok := s.reg.Provider(uiCapability); ok && p.Manifest != nil && p.Manifest.UI != nil {
		switch s.reg.Status(p.Name) {
		case registry.StatusReady, registry.StatusDegraded:
			http.Redirect(w, r, strings.TrimRight(p.Mount, "/")+"/", http.StatusFound)
			return
		}
	}
	id, ok := s.navIdentity(w, r)
	if !ok {
		return
	}
	items, err := s.navItems(r.Context(), id)
	if err != nil {
		s.log.Warn("permission check unavailable", "error", err)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, permissionUnavailablePage)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := rootTmpl.Execute(w, items); err != nil {
		s.log.Warn("render root page", "error", err)
	}
}
