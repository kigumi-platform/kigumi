// Package core runs kigumi: it serves HTTP, and starts, configures and
// watches each plugin on its own, so one that is broken stops no other.
package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi/internal/audit"
	"kigumi.sadman.xyz/kigumi/internal/browser"
	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/contractcheck"
	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/logging"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/naming"
	"kigumi.sadman.xyz/kigumi/internal/otlpexport"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/server"
	"kigumi.sadman.xyz/kigumi/internal/session"
	"kigumi.sadman.xyz/kigumi/internal/store"
	"kigumi.sadman.xyz/kigumi/internal/tracing"
)

const (
	defaultStartupTimeout  = 10 * time.Second
	defaultPollInterval    = 100 * time.Millisecond
	defaultMonitorInterval = 2 * time.Second
	defaultReadyTimeout    = time.Minute
	failedStartStopTimeout = 30 * time.Second // bounds stopping plugins after a failed Start
)

var errShuttingDown = errors.New("core is shutting down")

// Core owns the plugin processes, the registry and the HTTP handler.
type Core struct {
	// cfg is kigumi.yml as used now (see conf), settings the server's view
	// of it. load reads the file again; reloadMu lets one Reload run.
	cfg      atomic.Pointer[config.Config]
	settings atomic.Pointer[server.PluginSettings]
	load     func() (*config.Config, error)
	reloadMu sync.Mutex
	reloads  [2]atomic.Int64 // by result
	logger   *slog.Logger
	signer   *identity.Signer

	startupTimeout  time.Duration
	pollInterval    time.Duration
	monitorInterval time.Duration
	readyTimeout    time.Duration // of a restarted plugin, before the next replica's turn
	database        databaseSetup
	extraEnv        map[string]map[string]string // per-plugin env added to managed processes; set by tests
	internalURL     string                       // KIGUMI_CORE for managed plugins; derived from server.listen when empty

	handler atomic.Pointer[http.Handler]
	// metrics answers the scrape on telemetry.metrics.listen.
	metrics atomic.Pointer[http.Handler]
	ready   atomic.Bool // boot finished; /_kigumi/health answers 503 until then

	// sessions keeps the sign-ins of auth plugins with auth.sessions: core,
	// flushed until stopSessions is closed.
	sessions  session.Store
	logins    session.Logins
	store     *store.DB // core's place in the database, nil without one
	replicas  *store.Replicas
	leaving   atomic.Bool // see Leave
	limitSync *server.LimitSync
	// commands has the other replicas do what this one was asked, and the
	// other way round; commandResults counts how they did.
	commands       *store.Commands
	commandOptions store.CommandOptions // set by tests
	lookup         plugin.LookupFunc    // finds plugins' replicas; set by tests
	commandResults *prometheus.CounterVec
	stopStore      func()
	unlock         func()                 // lets go of the data directory
	dev            func() server.DevState // see SetDev
	stopSessions   chan struct{}
	sessionsDone   chan struct{}

	// auditCommands runs until stopCommands is closed.
	stopCommands chan struct{}
	commandsDone chan struct{}

	// contracts checks plugins' answers (server.contractCheck); nil when off.
	contracts   *contractcheck.Checker
	contractReg atomic.Pointer[registry.Registry] // what contracts looks plugins up in

	// version is core's, for its spans and kigumi_build_info; tracing is
	// made by Start.
	version string
	// created is when New made core, for kigumi_start_time_seconds.
	created time.Time
	// logs are core's log outputs, from SetLogs: the access logger and the
	// files' write errors.
	logs    *logging.Outputs
	tracing *tracing.Tracing
	// logExport sends the log lines when telemetry.log.otlp is on, nil
	// when off; metricsExport sends the metrics, when
	// telemetry.metrics.otlp is on.
	logExport     *otlpexport.Logs
	metricsExport *otlpexport.Metrics
	// browser takes the pages' telemetry when telemetry.browser is on.
	browser *browser.Sink
	// audit is the audit log, opened by Start when audit is on and closed
	// last, after the plugins, so their last calls are recorded.
	audit *audit.Log
	// holds are the legal holds on the audit trail.
	holds *audit.Holds

	// units are kigumi.yml's plugins, in its order, set by boot; wireMu
	// guards their places in the graph and the swap of the graph.
	units  []*unit
	wireMu sync.Mutex

	mu          sync.Mutex
	hub         *server.EventHub
	started     bool
	stopped     bool
	runtimeDir  string
	cancelBoot  context.CancelFunc
	procs       map[string]*plugin.Process
	startOrder  []string // managed plugins in the order they were started
	reg         *registry.Registry
	stopMonitor context.CancelFunc
	mon         context.Context // ends with stopMonitor
	loops       sync.WaitGroup  // the plugins'; added to under mu, while not stopped
	// rejected says the last reload was refused; needsRestart, what waits
	// for a restart.
	rejected     bool
	needsRestart []string
	monitorDone  chan struct{}
}

// New returns a Core for cfg. Nothing is started until Start.
func New(cfg *config.Config, logger *slog.Logger) (*Core, error) {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	signer, err := identity.GenerateSigner()
	if err != nil {
		return nil, fmt.Errorf("generate signing key: %w", err)
	}
	c := &Core{
		created:         time.Now(),
		logger:          logger,
		signer:          signer,
		startupTimeout:  defaultStartupTimeout,
		pollInterval:    defaultPollInterval,
		monitorInterval: defaultMonitorInterval,
		readyTimeout:    defaultReadyTimeout,
		procs:           map[string]*plugin.Process{},
	}
	c.useConfig(cfg)
	if mode := cfg.Server.ContractCheck; mode != "" && mode != config.ContractOff {
		c.contracts = contractcheck.New(mode == config.ContractEnforce, c.contractPlugin, logger)
	}
	return c, nil
}

// contractPlugin tells the contract check about a registered plugin.
func (c *Core) contractPlugin(name string) (contractcheck.Plugin, bool) {
	reg := c.contractReg.Load()
	if reg == nil {
		return contractcheck.Plugin{}, false
	}
	e, ok := reg.Get(name)
	if !ok || e.Manifest == nil {
		return contractcheck.Plugin{}, false
	}
	p := contractcheck.Plugin{Mount: e.Mount, Provides: e.Manifest.Provides, Version: e.Manifest.Version}
	if e.Manifest.API != nil {
		p.OpenAPI = e.Manifest.API.OpenAPI
	}
	return p, true
}

// Handler returns the core HTTP handler. It answers 503 until Start has built
// the registry, and from then on serves capability calls to providers that are
// already registered; /_kigumi/health stays 503 until Start succeeds.
func (c *Core) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := c.handler.Load(); h != nil && (c.ready.Load() || r.URL.Path != "/_kigumi/health") {
			(*h).ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"error":{"code":"starting","message":"core is starting"}}`)
	})
}

// MetricsHandler answers the Prometheus scrape on telemetry.metrics.listen:
// 503 until Start has built the registry.
func (c *Core) MetricsHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h := c.metrics.Load(); h != nil {
			(*h).ServeHTTP(w, r)
			return
		}
		http.Error(w, "core is starting", http.StatusServiceUnavailable)
	})
}

// metricsToken reads telemetry.metrics.tokenFile; "" when none is set.
func (c *Core) metricsToken() (string, error) {
	f := c.conf().Telemetry.Metrics.TokenFile
	if f == "" {
		return "", nil
	}
	b, err := os.ReadFile(f)
	if err != nil {
		return "", fmt.Errorf("telemetry.metrics.tokenFile: %w", err)
	}
	tok := strings.TrimSpace(string(b))
	if len(tok) < 16 {
		return "", errors.New("telemetry.metrics.tokenFile: the token must be at least 16 characters")
	}
	return tok, nil
}

// SetListenAddr tells core the address its HTTP listener actually bound, which
// managed plugins reach core on. Call it before Start; without it the URL is
// derived from server.listen.
func (c *Core) SetListenAddr(a net.Addr) {
	if u := config.InternalURLFor(a); u != "" {
		c.internalURL = u
	}
}

// SetLogs tells core of its log outputs, whose Access logger takes the
// access lines and whose files' failed writes core counts. Call it before
// Start; without it the access lines go to core's logger.
func (c *Core) SetLogs(o *logging.Outputs) { c.logs = o }

// SetLogExport tells core the export sending its log lines, nil when
// telemetry.log.otlp is off, for its counters. Call it before Start.
func (c *Core) SetLogExport(l *otlpexport.Logs) { c.logExport = l }

// SetVersion tells core its version, for service.version on its spans.
// Call it before Start.
func (c *Core) SetVersion(v string) { c.version = v }

// Start serves and starts all plugins, and returns once each is healthy or
// had a first try that failed; those are tried again until Shutdown. An error
// is core's own, such as a data directory it cannot write: everything already
// started is stopped then. It may be called once.
func (c *Core) Start(ctx context.Context) error {
	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		return errors.New("core already started")
	}
	c.started = true
	if c.internalURL == "" {
		c.internalURL = c.conf().Server.InternalURL()
	}
	ctx, c.cancelBoot = context.WithCancel(ctx)
	defer c.cancelBoot()
	stopped := c.stopped
	c.mu.Unlock()

	t, err := tracing.New(ctx, c.conf().Telemetry.TracingConfig(), tracing.Options{Version: c.version, Logger: c.logger})
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.tracing = t
	c.mu.Unlock()
	err = errShuttingDown
	if !stopped {
		if err = c.openAudit(); err == nil {
			err = c.boot(ctx)
		}
		if err == nil {
			if aerr := c.auditConfigLoad(); aerr != nil {
				c.logger.Error("audit event not recorded", "type", "core.config.load", "error", aerr)
			}
		}
	}
	if err != nil {
		if c.isStopped() {
			err = errShuttingDown // a failure caused by Shutdown reports as such
		}
		sctx, cancel := context.WithTimeout(context.Background(), failedStartStopTimeout)
		defer cancel()
		c.teardown(sctx)
		return err
	}
	return nil
}

// leaveFor is how long core goes on after it said that it stops: longer than
// load balancers that check every second or two take to send no more.
// A variable for tests.
var leaveFor = 5 * time.Second

// Leave has the load balancer send requests to the other replicas of core
// before this one stops: its health check fails from now on while it still
// answers everything else. It returns once they had time to notice, at once
// without another replica, as then nobody could take over. Call it before
// the HTTP server's shutdown.
func (c *Core) Leave() {
	c.mu.Lock()
	replicas := c.replicas
	c.mu.Unlock()
	if replicas == nil {
		return
	}
	all, err := replicas.List()
	if err == nil && !slices.ContainsFunc(all, func(r store.Replica) bool { return r.Alive && r.ID != replicas.ID() }) {
		return
	}
	c.leaving.Store(true)
	replicas.Touch()
	c.logger.Info("stopping: the other replicas take over", "after", leaveFor)
	time.Sleep(leaveFor)
}

// CloseStreams ends the event streams, core's own and those it proxies to
// plugins, which would otherwise hold the HTTP server's shutdown open until
// its grace: register it with http.Server.RegisterOnShutdown. Watchers
// reconnect to the next core and relist. Shutdown calls it too.
func (c *Core) CloseStreams() {
	c.mu.Lock()
	hub := c.hub
	c.mu.Unlock()
	if hub != nil {
		hub.Close()
	}
}

// Shutdown stops the monitor and all managed plugins and removes the runtime
// directory. It is idempotent. A plugin still running when ctx ends is killed.
// It may run while Start is in progress: Start then stops promptly with a
// shutdown error and starts and pushes nothing more.
func (c *Core) Shutdown(ctx context.Context) error {
	c.CloseStreams()
	// Before the plugins stop, so the last send has their metrics.
	c.mu.Lock()
	me := c.metricsExport
	c.mu.Unlock()
	if me != nil {
		if merr := me.Shutdown(ctx); merr != nil {
			c.logger.Warn("cannot send the metrics a last time", "error", merr)
		}
	}
	c.mu.Lock()
	b := c.browser
	c.mu.Unlock()
	if b != nil {
		if berr := b.Shutdown(ctx); berr != nil {
			c.logger.Warn("cannot send the pages' last telemetry", "error", berr)
		}
	}
	err := c.teardown(ctx)
	// After the plugins, so the spans of their last calls are sent too.
	c.mu.Lock()
	t := c.tracing
	c.mu.Unlock()
	if terr := t.Shutdown(ctx); terr != nil {
		c.logger.Warn("cannot send the last spans", "error", terr)
	}
	return err
}

// browserTelemetry is telemetry.browser for the server, nil when off. The
// pages' spans and logs go to its endpoint, else telemetry.endpoint, else
// OTEL_EXPORTER_OTLP_ENDPOINT, with OTEL_EXPORTER_OTLP_HEADERS; with none,
// core only counts them.
func (c *Core) browserTelemetry() *server.BrowserTelemetry {
	b := c.conf().Telemetry.Browser
	if !b.On() {
		return nil
	}
	url := cmp.Or(b.Endpoint, c.conf().Telemetry.Endpoint, os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
	if url == "" {
		c.logger.Info("telemetry.browser has no collector to send to; core counts the pages' telemetry as metrics only")
	}
	sink := browser.New(browser.Options{URL: url, Headers: browser.Headers(os.Getenv("OTEL_EXPORTER_OTLP_HEADERS")), Logger: c.logger})
	c.mu.Lock()
	c.browser = sink
	c.mu.Unlock()
	n, burst := b.Rate.Rate()
	return &server.BrowserTelemetry{Sink: sink, SampleRatio: b.Ratio(), Guests: b.Guests, Rate: server.Rate{PerMinute: n, Burst: burst}}
}

// events is the event hub, made once, so the server keeps it.
func (c *Core) events() *server.EventHub {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hub == nil {
		ev := c.conf().Server.Events
		n, burst := ev.PublishRate.Rate()
		c.hub = server.NewEventHub(server.EventsOptions{Retention: ev.RetentionDuration(), MaxEvents: ev.MaxEvents, PublishRate: &server.Rate{PerMinute: n, Burst: burst}})
	}
	return c.hub
}

func (c *Core) boot(ctx context.Context) error {
	runtimeDir, err := os.MkdirTemp("", "kg-")
	if err != nil {
		return fmt.Errorf("create runtime dir: %w", err)
	}
	c.mu.Lock()
	if c.stopped {
		// teardown ran before it could see the directory.
		c.mu.Unlock()
		os.RemoveAll(runtimeDir)
		return errShuttingDown
	}
	c.runtimeDir = runtimeDir
	c.mu.Unlock()

	c.units = nil
	for _, ref := range c.conf().Plugins {
		c.units = append(c.units, newUnit(ref))
	}
	g, _ := graph.Build(nil)
	reg := registry.New(g)
	c.expect(reg)
	c.logExport.SetVersions(func(name string) string {
		if e, ok := reg.Get(name); ok && e.Manifest != nil {
			return e.Manifest.Version
		}
		return ""
	})
	c.mu.Lock()
	c.reg = reg
	c.contractReg.Store(reg)
	c.mu.Unlock()

	// Serve from here on, whatever plugins are up: a plugin may call its
	// providers while it is being configured, and one that is not there
	// yet answers 503.
	if err := c.openSessions(); err != nil {
		return err
	}
	maxIdle, refresh := c.conf().Auth.Credentials.Durations()
	auth := server.PluginAuth{Registry: reg, Sessions: c.sessions, OwnerMaxIdle: maxIdle, OwnerRefresh: refresh, Settings: c.settings.Load, RecentSignIn: c.conf().Auth.Sessions.Recent(), Log: c.logger}
	resolver := server.NewCatalogResolver(reg)
	if c.conf().Auth.Users == "catalog" {
		auth.Catalog = resolver
		auth.UnknownUsersFromClaims = c.conf().Auth.UnknownUsers == "claims"
	}
	auth.GroupMap = server.NewGroupMap(reg, c.logger)
	auth.Accounts = resolver // service accounts are ServiceAccount entities
	auth.Observers = server.NewSigninObservers(reg, c.logger)
	if err := c.shipAudit(reg); err != nil {
		return err
	}
	metricsToken, err := c.metricsToken()
	if err != nil {
		return err
	}
	opts := server.Options{Settings: c.settings.Load, MetricsToken: metricsToken, MetricsElsewhere: c.conf().Telemetry.Metrics.Listen != "", Registry: reg, Signer: c.signer, Auth: auth, Logger: c.logger, Sessions: c.sessions, Logins: c.logins, Pickers: func() map[string]config.Picker { return namedPickers(c.conf().Pickers, reg) },
		RateLimits: rateLimits(c.conf().Server.RateLimit), TrustedProxies: c.conf().Server.Proxies(), RecentSignIn: c.conf().Auth.Sessions.Recent(), OwnerMaxIdle: maxIdle, GroupMap: auth.GroupMap,
		Observers: auth.Observers, Events: c.events(), Tracing: c.tracing, Collectors: c.tracing.Collectors(), Restart: c.restartEveryReplica, Managed: c.managedPlugin,
		Leaving: c.leaving.Load, Version: c.version, HideVersion: c.conf().Server.HideVersion, Timezone: c.conf().Timezone}
	if c.store != nil {
		joined := c.replicas.Joined()
		opts.Joined = func() bool {
			select {
			case <-joined:
				return true
			default:
				return false
			}
		}
		opts.Collectors = append(opts.Collectors, c.store.Collectors()...)
		opts.LimitSync = c.limitSync
		opts.First, opts.Replicas = c.replicas.First, c.replicas
		opts.Collectors = append(opts.Collectors, c.commandResults)
		select { // the plugins ask core who calls: better with its database
		case <-joined:
		case <-ctx.Done():
		case <-time.After(storeWait):
			c.logger.Warn("starting without core's database; core takes no traffic until it is there")
		}
	}
	opts.Browser = c.browserTelemetry()
	metricsExport := otlpexport.NewMetrics()
	opts.Collectors = append(opts.Collectors, metricsExport.Collectors()...)
	opts.Collectors = append(opts.Collectors, c.logExport.Collectors()...)
	opts.Collectors = append(opts.Collectors, &coreCollector{version: c.version, started: c.created, pids: c.pluginPIDs, reloads: &c.reloads, proc: "/proc"})
	if c.contracts != nil {
		opts.Collectors = append(opts.Collectors, c.contracts.Collector())
	}
	if c.audit != nil {
		opts.Collectors = append(opts.Collectors, c.audit.Collector())
	}
	opts.AccessMode = c.conf().Telemetry.Log.Access.Mode
	if c.logs != nil {
		opts.AccessLog = c.logs.Access
		opts.Collectors = append(opts.Collectors, c.logs.Collector())
	}
	opts.Permissions = server.NewPermissionChecker(reg, c.signer)
	opts.PermissionsOn = func() bool { return c.conf().Permissions.PluginAccessOn(reg.HasProvider("permission.v1")) }
	opts.Conditions = func() []plugin.Condition {
		return append([]plugin.Condition{c.configCondition(reg), c.reloadCondition()}, append(c.storeCondition(), c.databaseCondition()...)...)
	}
	opts.Database = c.externalDatabase
	if c.dev != nil {
		opts.Dev = &server.Dev{State: c.dev, BaseURL: c.conf().Server.BaseURL}
	}
	if c.load != nil {
		opts.Reload = c.ReloadEveryReplica
	}
	if c.audit != nil {
		opts.Audit = &server.Audit{Log: c.audit, Refuse: c.conf().Audit.OnFailure == config.AuditRefuse, Source: c.conf().Audit.SourceIP, Sensitive: c.conf().Audit.SensitivePermissions, Holds: c.holds}
	}
	h := server.New(opts)
	c.handler.Store(&h)
	if c.replicas != nil {
		c.replicas.Share(server.Report(h))
	}
	mh := server.Metrics(h)
	c.metrics.Store(&mh)
	if c.conf().Telemetry.Metrics.Listen == "" && metricsToken == "" {
		c.logger.Warn("metrics are open to anyone who reaches core: set telemetry.metrics.listen or telemetry.metrics.tokenFile", "path", "/_kigumi/metrics")
	}

	// The monitor and each plugin's loop, until Shutdown.
	mon, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		stop()
		return errShuttingDown
	}
	c.stopMonitor, c.monitorDone, c.mon = stop, done, mon
	c.mu.Unlock()
	var tried sync.WaitGroup
	for _, u := range c.units {
		tried.Add(1)
		c.launch(mon, reg, u, tried.Done)
	}
	go func() {
		defer close(done)
		defer c.loops.Wait()
		reg.Monitor(mon, c.monitorInterval, registry.Hooks{
			Resync:   func(name string) { c.repush(mon, reg, name) },
			Replicas: func(name string) { c.tendReplicas(mon, reg, name) },
			Kill:     c.killUnresponsive,
			Changed:  c.statusChanged,
			CapabilityChanged: func(capability string, providers []string) {
				c.events().PublishCore(server.CapabilityChanged, "capability:"+capability, map[string]any{"capability": capability, "providers": providers})
			},
		})
	}()

	if mo := c.conf().Telemetry.Metrics.OTLP; mo.On() {
		url := config.OTLPURL(mo.Endpoint, c.conf().Telemetry.Endpoint, "/v1/metrics")
		// Not the boot's context: the sends go on until Shutdown.
		if err := metricsExport.Start(context.WithoutCancel(ctx), server.Gatherer(h), otlpexport.MetricsOptions{URL: url, Interval: mo.Every(), Version: c.version, Logger: c.logger}); err != nil {
			return err
		}
		c.mu.Lock()
		c.metricsExport = metricsExport
		c.mu.Unlock()
	}
	// Every plugin had its first try, good or bad: what is still missing
	// keeps being worked on, and core goes ahead.
	settled := make(chan struct{})
	go func() { tried.Wait(); close(settled) }()
	select {
	case <-settled:
	case <-ctx.Done():
	}
	if c.isStopped() {
		return errShuttingDown
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	reg.Settle()
	c.warnConfig(reg)
	c.ready.Store(true)
	c.takeCommands(mon)
	return nil
}

// managedEnv is the environment core sets for the managed plugin ref,
// besides what plugin.Process sets.
func (c *Core) managedEnv(ref config.PluginRef, dataDir, level string, getenv func(string) string) map[string]string {
	env := map[string]string{}
	// Its own spans go where core's do, as plugins[].telemetry.tracing says;
	// plugins[].env has the last word.
	if pt := ref.TelemetryTracing(); pt.On() {
		tr := c.conf().Telemetry.TracingConfig()
		if pt != nil && pt.SampleRatio != nil {
			tr.SampleRatio = pt.SampleRatio
		}
		maps.Copy(env, tracing.PluginEnv(tr, getenv, ref.Name))
	}
	maps.Copy(env, ref.Env)
	maps.Copy(env, map[string]string{"KIGUMI_CONFIG": "{}", "KIGUMI_DATA_DIR": dataDir, "KIGUMI_BASE_URL": c.conf().Server.BaseURL, "KIGUMI_TIMEZONE": c.conf().Timezone, "KIGUMI_LOG_LEVEL": level})
	maps.Copy(env, c.extraEnv[ref.Name])
	return env
}

func (c *Core) startManaged(ctx context.Context, u *unit, token string) (*plugin.Client, error) {
	ref := u.ref
	if c.isStopped() {
		return nil, errShuttingDown
	}
	dataDir := filepath.Join(c.conf().Server.DataDir, ref.Name)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("plugin %s: create data dir: %w", ref.Name, err)
	}
	if err := os.Chmod(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("plugin %s: set data dir mode: %w", ref.Name, err)
	}
	level := c.conf().PluginLogLevel(ref)
	env := c.managedEnv(ref, dataDir, level, os.Getenv)
	if keepsRecords(ref) {
		db, err := c.databaseFor(ctx, ref)
		if err != nil {
			return nil, fmt.Errorf("plugin %s: %w", ref.Name, err)
		}
		maps.Copy(env, DatabaseEnv(db))
	}
	c.mu.Lock()
	sock := filepath.Join(c.runtimeDir, ref.Name+".sock")
	c.mu.Unlock()
	starts := 0
	p := plugin.NewProcess(plugin.ProcessOptions{
		Name: ref.Name, Path: ref.Run, SocketPath: sock, CoreURL: c.internalURL,
		Token: token, Env: env, Logger: logging.WithLevel(c.logger, config.LogLevel(level)),
		// After a restart the monitor reads the manifest and pushes the config
		// again, even when the new process comes up healthy at once.
		OnExit: func() {
			c.mu.Lock()
			reg := c.reg
			c.mu.Unlock()
			if reg != nil {
				reg.MarkExited(ref.Name, c.statusChanged)
			}
		},
		OnStartFailed: func(error) { u.again() },
		OnStart: func() {
			u.again() // it may be another program now
			if starts++; starts > 1 {
				c.mu.Lock()
				reg := c.reg
				c.mu.Unlock()
				if reg != nil {
					reg.MarkRestarted(ref.Name)
				}
			}
		},
	})
	if err := p.Start(ctx); err != nil {
		return nil, fmt.Errorf("plugin %s: start: %w", ref.Name, err)
	}
	c.mu.Lock()
	if c.stopped {
		// Shutdown took its snapshot before this process existed.
		c.mu.Unlock()
		sctx, cancel := context.WithTimeout(context.Background(), failedStartStopTimeout)
		defer cancel()
		p.Stop(sctx)
		return nil, errShuttingDown
	}
	c.procs[ref.Name] = p
	c.startOrder = append(c.startOrder, ref.Name)
	c.mu.Unlock()
	return plugin.NewUnixClient(ref.Name, sock, token), nil
}

func (c *Core) isStopped() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stopped
}

// retry calls fn every pollInterval until it succeeds or ctx ends, in which
// case it returns the last error from fn that ctx ending did not cause, so
// the reason is not lost to a call the deadline cut short. A manifest the
// plugin cannot fix by being asked again (*plugin.BadManifestError) is not
// retried. It gives up with errShuttingDown once Shutdown has started.
func (c *Core) retry(ctx context.Context, fn func() error) error {
	var last error
	for {
		err := fn()
		if err == nil {
			return nil
		}
		if c.isStopped() {
			return errShuttingDown
		}
		if bad := (*plugin.BadManifestError)(nil); errors.As(err, &bad) {
			return err
		}
		if ctx.Err() == nil || last == nil {
			last = err
		}
		select {
		case <-ctx.Done():
			return last
		case <-time.After(c.pollInterval):
		}
	}
}

// repush sends the config again to a plugin that went unhealthy, or that was
// restarted, which is how a restarted plugin gets configured. The plugin may
// have been upgraded, so
// its manifest is read again and the config from kigumi.yml resolved against
// the new schema: defaults the old manifest had, or keys it allowed, must not
// be pushed to a binary that no longer accepts them.
// killUnresponsive ends a managed plugin that stopped answering its health
// checks, as a kubelet does a container that fails its liveness probe; its
// supervisor starts it again. An external plugin is another's to restart.
func (c *Core) killUnresponsive(name string) {
	c.mu.Lock()
	p := c.procs[name]
	c.mu.Unlock()
	if p == nil {
		c.logger.Error("plugin stopped answering its health checks; restart it", "plugin", name)
		return
	}
	c.logger.Error("plugin stopped answering its health checks; restarting it", "plugin", name)
	p.Kill()
}

// restartPlugin restarts a managed plugin's process at once, as an admin
// asked (POST /_kigumi/plugins/{name}/restart): its supervisor starts the
// executable again and the monitor pushes its config once it answers.
// managedPlugin is whether core runs name's process.
func (c *Core) managedPlugin(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.procs[name] != nil
}

func (c *Core) restartPlugin(name string) error {
	c.mu.Lock()
	p, reg := c.procs[name], c.reg
	c.mu.Unlock()
	if p == nil {
		return server.ErrNotManaged
	}
	if !p.Running() {
		return errors.New("it is starting again already")
	}
	if reg != nil {
		reg.MarkRequested(name)
	}
	if !p.Restart() {
		return errors.New("it is starting again already")
	}
	return nil
}

// statusChanged logs a plugin's move to another status and publishes it as
// kigumi.plugin.status.changed.v1, for plugins and admins watching.
func (c *Core) statusChanged(name string, from, to registry.Status) {
	if from == "" {
		return
	}
	log := c.logger.Info
	if to == registry.StatusUnhealthy {
		log = c.logger.Warn
	}
	log("plugin status changed", "plugin", name, "from", from, "to", to)
	c.mu.Lock()
	replicas := c.replicas
	c.mu.Unlock()
	if replicas != nil {
		replicas.Touch()
	}
	c.events().PublishCore(server.PluginStatusChanged, "plugin:"+name, map[string]string{"plugin": name, "from": string(from), "to": string(to)})
}

func (c *Core) repush(ctx context.Context, reg *registry.Registry, name string) {
	e, ok := reg.Get(name)
	if !ok {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, c.monitorInterval)
	defer cancel()
	cfg := e.Config
	if m, err := e.Client.Manifest(pctx); err == nil {
		if rewired(e.Manifest, m) {
			c.refresh(name)
			return
		}
		if cfg, err = c.reresolve(reg, e, m); err != nil {
			c.logger.Warn("re-push config failed", "plugin", name, "error", err)
			return
		}
	}
	// A plugin that cannot answer its manifest yet gets the last config; the
	// next unhealthy poll tries again.
	if err := e.Client.PushConfig(pctx, cfg); err != nil && ctx.Err() == nil {
		c.logger.Warn("re-push config failed", "plugin", name, "error", err)
	}
}

// reresolve resolves e's config against m, a restarted plugin's manifest, and
// records the result. What changes the plugin's place among the others (see
// rewired) is its loop's to take.
func (c *Core) reresolve(reg *registry.Registry, e *registry.Entry, m *manifest.Manifest) (map[string]any, error) {
	if m.Name != e.Name {
		return nil, fmt.Errorf("manifest name is %q, must equal the configured name", m.Name)
	}
	cfg, err := m.ResolveConfig(e.RawConfig)
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	next := adopt(e.Manifest, m)
	if reflect.DeepEqual(cfg, e.Config) && reflect.DeepEqual(next, e.Manifest) {
		return cfg, nil
	}
	updated := *e
	updated.Manifest, updated.Config = next, cfg
	reg.Add(&updated)
	c.mu.Lock()
	p := c.procs[e.Name]
	c.mu.Unlock()
	if p != nil {
		if raw, err := json.Marshal(cfg); err == nil {
			p.SetEnv("KIGUMI_CONFIG", string(raw))
		}
	}
	return cfg, nil
}

// rewired reports whether an upgraded plugin's manifest m changes its place
// among the others, or what core lets it do, such as its permissions and
// events, so it has to be admitted anew: anything reresolve does not take.
func rewired(old, m *manifest.Manifest) bool {
	return !reflect.DeepEqual(adopt(old, m), m)
}

// adopt is old with what of m does not change what the plugin may do.
func adopt(old, m *manifest.Manifest) *manifest.Manifest {
	next := *old
	next.Version, next.Description, next.UI, next.API, next.Public, next.ConfigSchema = m.Version, m.Description, m.UI, m.API, m.Public, m.ConfigSchema
	next.Auth = withDisplay(old.Auth, m.Auth)
	return &next
}

// refresh has name's loop read its manifest and admit it again.
func (c *Core) refresh(name string) {
	c.wireMu.Lock()
	defer c.wireMu.Unlock()
	for _, u := range c.units {
		if u.name == name {
			u.stale.Store(true)
			u.again()
		}
	}
}

func (c *Core) teardown(ctx context.Context) error {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return nil
	}
	c.stopped = true
	if c.cancelBoot != nil {
		c.cancelBoot()
	}
	stopMonitor, monitorDone, reg := c.stopMonitor, c.monitorDone, c.reg
	stopSessions, sessionsDone, stopStore := c.stopSessions, c.sessionsDone, c.stopStore
	unlock := c.unlock
	stopCommands, commandsDone := c.stopCommands, c.commandsDone
	runtimeDir := c.runtimeDir
	c.mu.Unlock()

	if stopMonitor != nil {
		stopMonitor()
		<-monitorDone
	}
	// The loops have ended: no process starts from here on. Requirers stop
	// before their providers, those outside the graph first.
	c.mu.Lock()
	procs := maps.Clone(c.procs)
	stopOrder := slices.Clone(c.startOrder)
	c.mu.Unlock()
	var order []string
	if reg != nil {
		order = reg.Order()
		out := slices.DeleteFunc(slices.Clone(stopOrder), func(n string) bool { return slices.Contains(order, n) })
		stopOrder = append(slices.DeleteFunc(slices.Clone(order), func(n string) bool { return procs[n] == nil }), out...)
		order = append(order, out...)
	}
	c.mu.Lock()
	al := c.audit
	c.mu.Unlock()
	// The audit sinks stop last: closing the audit log sends them what is
	// left, what stopping the other plugins recorded included.
	sinks := map[string]bool{}
	if al != nil {
		for _, s := range c.conf().Audit.Sinks {
			sinks[s.Plugin] = true
		}
	}
	var errs []error
	stop := func(sink bool) {
		if reg != nil {
			for _, n := range order {
				if sinks[n] == sink {
					reg.SetStopped(n)
				}
			}
		}
		for _, n := range slices.Backward(stopOrder) {
			if sinks[n] != sink {
				continue
			}
			if err := procs[n].Stop(ctx); err != nil {
				errs = append(errs, err)
			}
		}
	}
	stop(false)
	if stopSessions != nil {
		close(stopSessions)
		<-sessionsDone
	}
	if stopStore != nil {
		stopStore()
	}
	if unlock != nil {
		unlock()
	}
	if stopCommands != nil {
		close(stopCommands)
		<-commandsDone
	}
	if al != nil {
		if err := al.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close the audit log: %w", err))
		}
	}
	stop(true)
	if runtimeDir != "" {
		if err := os.RemoveAll(runtimeDir); err != nil {
			errs = append(errs, fmt.Errorf("remove runtime dir: %w", err))
		}
	}
	return errors.Join(errs...)
}

// openAudit opens the audit log when audit is on. A log that cannot be
// opened stops core from starting: it would run unrecorded.
func (c *Core) openAudit() error {
	a := c.conf().Audit
	if !a.On() {
		c.logger.Warn("audit is off (audit.enabled: false): nothing core does is recorded")
		return nil
	}
	instance, err := AuditInstance(a)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(a.Dir, 0o700); err != nil {
		return fmt.Errorf("audit: %w", err)
	}
	// Without a database the holds are kept beside the log.
	holds, err := audit.OpenHolds(a.Dir, nil)
	if err != nil {
		return fmt.Errorf("audit: legal holds: %w", err)
	}
	if c.conf().Database != nil {
		holds.Wait() // until openSessions
	}
	l, err := audit.Open(audit.Options{
		Dir: a.Dir, Instance: instance, SegmentSize: a.SegmentBytes(), MaxSize: a.MaxBytes(), KeyFile: a.SigningKeyFile,
		Retention: time.Duration(a.RetentionDays) * 24 * time.Hour, Holds: holds.Active,
		CheckpointEvery: a.Checkpoint.Every, CheckpointInterval: a.Checkpoint.IntervalDuration(), Logger: c.logger,
	})
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.audit, c.holds = l, holds
	c.stopCommands, c.commandsDone = make(chan struct{}), make(chan struct{})
	c.mu.Unlock()
	go c.auditCommands(l, a.Dir, instance)
	return nil
}

// openSessions opens the store of core's sessions and keeps it until
// teardown: core's database, or a file in core's own folder of the data
// directory (named after the plugin name core reserves).
func (c *Core) openSessions() error {
	idle, maxAge := c.conf().Auth.Sessions.Durations()
	path := filepath.Join(c.conf().Server.DataDir, naming.ReservedPluginName, "sessions.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("sessions: %w", err)
	}
	unlock, err := LockDataDir(c.conf().Server.DataDir, lockWait)
	if err != nil {
		return fmt.Errorf("server.dataDir: %w", err)
	}
	c.mu.Lock()
	c.unlock = unlock
	c.mu.Unlock()
	policy := session.Policy{IdleTimeout: idle, MaxAge: maxAge, MaxPerUser: c.conf().Auth.Sessions.MaxPerUser, Ended: c.auditSessionEnded}
	db, replicas, err := c.openStore()
	if err != nil {
		return err
	}
	var sessions session.Store
	var logins session.Logins
	if db != nil {
		sessions, logins = session.NewPostgres(db, policy, path), session.NewPostgresLogins(db)
	} else {
		if sessions, err = session.Open(path, policy); err != nil {
			return fmt.Errorf("sessions: %w", err)
		}
		logins = session.NewLogins()
	}
	hub := c.events()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sessions, c.logins, c.stopSessions, c.sessionsDone = sessions, logins, make(chan struct{}), make(chan struct{})
	if db != nil {
		c.limitSync = server.NewLimitSync(db, c.logger)
		hub.Share(db, c.logger)
		if c.holds != nil {
			c.holds.Share(db)
		}
		c.commands, c.commandResults = store.NewCommands(db, replicas, c.commandOptions), newCommandResults()
		replicas.OnSettled(c.configSettled)
		c.store, c.replicas, c.stopStore = db, replicas, runStore(db, replicas, c.limitSync, hub, c.retrySetUps)
	}
	go func() {
		defer close(c.sessionsDone)
		sessions.Run(c.stopSessions, func(err error) { c.logger.Error("save sessions", "error", err) })
	}()
	return nil
}

// withDisplay returns cur with the sign-in label and icon from m, when both
// declare an auth section. These are display values that plugins may take from
// their config; cookies and anonymous drive request routing and stay as they
// were at start.
func withDisplay(cur, m *manifest.Auth) *manifest.Auth {
	if cur == nil || m == nil || (cur.Label == m.Label && cur.Icon == m.Icon) {
		return cur
	}
	a := *cur
	a.Label, a.Icon = m.Label, m.Icon
	return &a
}

// adoptAuthDisplay records the sign-in label and icon of m, the manifest a
// configured auth provider answers, in its registry entry.
func adoptAuthDisplay(reg *registry.Registry, name string, m *manifest.Manifest) {
	e, ok := reg.Get(name)
	if !ok || m.Name != name {
		return
	}
	a := withDisplay(e.Manifest.Auth, m.Auth)
	if a == e.Manifest.Auth {
		return
	}
	next := *e.Manifest
	next.Auth = a
	updated := *e
	updated.Manifest = &next
	reg.Add(&updated)
}

// rateLimits is the server's form of server.rateLimit.
func rateLimits(rl config.RateLimit) server.RateLimits {
	rate := func(l config.Limit) server.Rate {
		n, burst := l.Rate()
		return server.Rate{PerMinute: n, Burst: burst}
	}
	return server.RateLimits{User: rate(rl.User), Anonymous: rate(rl.Anonymous), Webhook: rate(rl.Webhook)}
}
