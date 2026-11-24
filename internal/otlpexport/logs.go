// Package otlpexport sends core's log lines and metrics to an OpenTelemetry
// collector over OTLP/HTTP, as well as to stderr, the files and the
// scrape: telemetry.log.otlp and telemetry.metrics.otlp. Neither ever holds
// core up: lines wait in a bounded queue, the oldest dropped when it is
// full, and metrics are read on their interval, apart from requests.
package otlpexport

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	otellog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.opentelemetry.io/otel/trace"

	"kigumi.sadman.xyz/kigumi/internal/logging"
	"kigumi.sadman.xyz/kigumi/internal/tracing"
)

const scopeName = "kigumi.sadman.xyz/kigumi"

// The queue's defaults: how many lines wait, how many go at once, and how
// often they go when fewer wait.
const (
	DefaultQueueSize = 2048
	DefaultBatchSize = 512
	DefaultInterval  = time.Second
	exportTimeout    = 10 * time.Second
)

// Reasons a line is dropped, as kigumi_log_records_dropped_total says.
const (
	dropQueueFull    = "queue_full"
	dropExportFailed = "export_failed"
)

// LogsOptions say where the lines go.
type LogsOptions struct {
	// URL is the collector's /v1/logs; "" leaves it to the
	// OTEL_EXPORTER_OTLP_* variables.
	URL string
	// Version is core's, for service.version.
	Version string
	// Getenv reads OTEL_RESOURCE_ATTRIBUTES and OTEL_SERVICE_NAME; nil is
	// os.Getenv.
	Getenv func(string) string
	// Exporter replaces OTLP, for tests.
	Exporter sdklog.Exporter
	// QueueSize, BatchSize and Interval replace the defaults, for tests.
	QueueSize, BatchSize int
	Interval             time.Duration
}

// Logs sends log lines: its Handler is a sink of core's logger. A line a
// managed plugin wrote (logging.PluginLine) goes as that plugin's service,
// as its spans do; core's own lines, its lines about plugins included, go
// as kigumi's. A nil *Logs is off, with its counters still served.
type Logs struct {
	q      *queue
	getenv func(string) string
	core   otellog.Logger

	mu       sync.Mutex
	plugins  map[string]pluginLogger
	versions func(string) string
}

// pluginLogger is a plugin's logger, made for its version then.
type pluginLogger struct {
	otellog.Logger
	version string
}

// newLogCounters are the counters of the export, served whether it is on
// or not.
func newLogCounters() (prometheus.Counter, *prometheus.CounterVec) {
	return prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kigumi_log_records_exported_total",
			Help: "Log lines core sent to the collector (telemetry.log.otlp).",
		}), prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_log_records_dropped_total",
			Help: "Log lines core did not send to the collector, by reason: queue_full (the oldest, when lines came faster than they went) or export_failed (the collector did not take them).",
		}, []string{"reason"})
}

// NewLogs starts sending lines as opts says.
func NewLogs(ctx context.Context, opts LogsOptions) (*Logs, error) {
	if opts.Getenv == nil {
		opts.Getenv = os.Getenv
	}
	exp := opts.Exporter
	if exp == nil {
		var xo []otlploghttp.Option
		if opts.URL != "" {
			xo = append(xo, otlploghttp.WithEndpointURL(opts.URL))
		}
		var err error
		if exp, err = otlploghttp.New(ctx, xo...); err != nil {
			return nil, fmt.Errorf("log export: %w", err)
		}
	}
	res, err := coreResource(ctx, opts.Version)
	if err != nil {
		return nil, fmt.Errorf("log export: %w", err)
	}
	exported, dropped := newLogCounters()
	q := newQueue(exp, opts.QueueSize, opts.BatchSize, opts.Interval, exported, dropped)
	l := &Logs{q: q, getenv: opts.Getenv, plugins: map[string]pluginLogger{}}
	l.core = sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(shared{q})).Logger(scopeName)
	return l, nil
}

// Collectors are the export's counters, for /_kigumi/metrics.
func (l *Logs) Collectors() []prometheus.Collector {
	if l == nil {
		exported, dropped := newLogCounters()
		return []prometheus.Collector{exported, dropped}
	}
	return []prometheus.Collector{l.q.exported, l.q.dropped}
}

// SetLogger is where a collector that stops or starts taking the lines is
// told of: core's logger, made with Handler.
func (l *Logs) SetLogger(log *slog.Logger) {
	if l != nil {
		l.q.setLogger(log)
	}
}

// SetVersions is how a plugin's version is found, for service.version on
// its lines: its manifest's, "" while core has not read it.
func (l *Logs) SetVersions(f func(name string) string) {
	if l != nil {
		l.mu.Lock()
		l.versions = f
		l.mu.Unlock()
	}
}

// Shutdown sends what waits, within ctx.
func (l *Logs) Shutdown(ctx context.Context) error {
	if l == nil {
		return nil
	}
	return l.q.Shutdown(ctx)
}

// logger is the logger of the plugin named name's lines, or core's for "".
func (l *Logs) logger(name string) otellog.Logger {
	if name == "" {
		return l.core
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var version string
	if l.versions != nil {
		version = l.versions(name)
	}
	if lg, ok := l.plugins[name]; ok && lg.version == version {
		return lg
	}
	// service.version always, as the SDK merges core's environment
	// (OTEL_RESOURCE_ATTRIBUTES) under the resource, which would give
	// the plugin core's.
	attrs := []attribute.KeyValue{attribute.String("service.name", name), attribute.String("service.version", version)}
	for _, kv := range tracing.PluginAttributes(l.getenv, name) {
		if k, v, ok := strings.Cut(kv, "="); ok {
			attrs = append(attrs, attribute.String(k, v))
		}
	}
	p := sdklog.NewLoggerProvider(sdklog.WithResource(resource.NewSchemaless(attrs...)), sdklog.WithProcessor(shared{l.q}))
	lg := pluginLogger{p.Logger(scopeName), version}
	l.plugins[name] = lg
	return lg
}

// coreResource is kigumi's resource, OTEL_SERVICE_NAME and
// OTEL_RESOURCE_ATTRIBUTES winning, as for its spans.
func coreResource(ctx context.Context, version string) (*resource.Resource, error) {
	env, err := resource.New(ctx, resource.WithFromEnv())
	if err != nil {
		return nil, err
	}
	return resource.Merge(resource.NewSchemaless(attribute.String("service.name", "kigumi"), attribute.String("service.version", version)), env)
}

// Handler is the sink of core's logger that sends its lines; the level is
// the logger's to say.
func (l *Logs) Handler() slog.Handler { return &handler{l: l} }

type handler struct {
	l      *Logs
	attrs  []slog.Attr // WithAttrs', each under the groups open then
	groups []string
}

func (h *handler) Enabled(context.Context, slog.Level) bool { return true }

func (h *handler) WithAttrs(as []slog.Attr) slog.Handler {
	out := *h
	out.attrs = append(append([]slog.Attr(nil), h.attrs...), nest(h.groups, as)...)
	return &out
}

func (h *handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	out := *h
	out.groups = append(append([]string(nil), h.groups...), name)
	return &out
}

// Handle sends r: its message as the body, its fields as attributes, and
// trace_id and span_id, which core's logger and plugins add, as the
// record's trace context.
func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	plugin := logging.PluginOf(ctx)
	var rattrs []slog.Attr
	r.Attrs(func(a slog.Attr) bool { rattrs = append(rattrs, a); return true })
	all := append(append([]slog.Attr(nil), h.attrs...), nest(h.groups, rattrs)...)

	var rec otellog.Record
	rec.SetTimestamp(r.Time)
	rec.SetObservedTimestamp(time.Now())
	rec.SetSeverity(severity(r.Level))
	rec.SetSeverityText(r.Level.String())
	rec.SetBody(attribute.StringValue(r.Message))
	var traceID, spanID string
	for _, a := range all {
		a.Value = a.Value.Resolve()
		switch {
		case a.Key == "trace_id" && a.Value.Kind() == slog.KindString:
			traceID = a.Value.String()
		case a.Key == "span_id" && a.Value.Kind() == slog.KindString:
			spanID = a.Value.String()
		case a.Key == "plugin" && plugin != "":
			// The plugin is the line's service.
		default:
			addAttr(&rec, a)
		}
	}
	if !trace.SpanContextFromContext(ctx).IsValid() {
		if sc, ok := spanContext(traceID, spanID); ok {
			ctx = trace.ContextWithRemoteSpanContext(ctx, sc)
		}
	}
	h.l.logger(plugin).Emit(ctx, rec)
	return nil
}

// nest puts as under groups, innermost last.
func nest(groups []string, as []slog.Attr) []slog.Attr {
	for i := len(groups) - 1; i >= 0 && len(as) > 0; i-- {
		as = []slog.Attr{slog.Attr{Key: groups[i], Value: slog.GroupValue(as...)}}
	}
	return as
}

// severity is OpenTelemetry's for l: DEBUG 5, INFO 9, WARN 13, ERROR 17,
// and the levels between.
func severity(l slog.Level) otellog.Severity {
	return otellog.Severity(min(24, max(1, int(l)+9)))
}

// spanContext is the trace context of a line's trace_id and span_id.
func spanContext(traceID, spanID string) (trace.SpanContext, bool) {
	var tid trace.TraceID
	var sid trace.SpanID
	if b, err := hex.DecodeString(traceID); err != nil || len(b) != len(tid) {
		return trace.SpanContext{}, false
	} else {
		copy(tid[:], b)
	}
	if b, err := hex.DecodeString(spanID); err == nil && len(b) == len(sid) {
		copy(sid[:], b)
	}
	sc := trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled, Remote: true})
	return sc, sc.TraceID().IsValid()
}

func addAttr(rec *otellog.Record, a slog.Attr) {
	if a.Equal(slog.Attr{}) {
		return
	}
	if a.Value.Kind() == slog.KindGroup && a.Key == "" {
		for _, g := range a.Value.Group() {
			addAttr(rec, g)
		}
		return
	}
	rec.AddAttributes(attribute.KeyValue{Key: attribute.Key(a.Key), Value: value(a.Value)})
}

// value is v as an attribute value; what has no kind of its own is text.
func value(v slog.Value) attribute.Value {
	v = v.Resolve()
	switch v.Kind() {
	case slog.KindString:
		return attribute.StringValue(v.String())
	case slog.KindInt64:
		return attribute.Int64Value(v.Int64())
	case slog.KindUint64:
		return attribute.Int64Value(int64(min(v.Uint64(), 1<<63-1)))
	case slog.KindFloat64:
		return attribute.Float64Value(v.Float64())
	case slog.KindBool:
		return attribute.BoolValue(v.Bool())
	case slog.KindDuration:
		return attribute.Int64Value(int64(v.Duration()))
	case slog.KindTime:
		return attribute.StringValue(v.Time().Format(time.RFC3339Nano))
	case slog.KindGroup:
		var kvs []attribute.KeyValue
		for _, a := range v.Group() {
			if !a.Equal(slog.Attr{}) {
				kvs = append(kvs, attribute.KeyValue{Key: attribute.Key(a.Key), Value: value(a.Value)})
			}
		}
		return attribute.MapValue(kvs...)
	}
	switch x := v.Any().(type) {
	case error:
		return attribute.StringValue(x.Error())
	case []byte:
		return attribute.StringValue(string(x))
	case fmt.Stringer:
		return attribute.StringValue(x.String())
	}
	return attribute.StringValue(fmt.Sprint(v.Any()))
}

// queue is the processor of every provider: lines wait in a ring of
// size, the oldest dropped when it is full, and go batch at a time, every
// interval or as soon as a batch waits.
type queue struct {
	exp         sdklog.Exporter
	size, batch int
	every       time.Duration
	exported    prometheus.Counter
	dropped     *prometheus.CounterVec
	kick, stop  chan struct{}
	done        chan struct{}
	stopOnce    sync.Once
	exportMu    sync.Mutex // one export at a time, the loop's or a flush's
	mu          sync.Mutex
	ring        []sdklog.Record
	head, n     int
	closed      bool
	log         *slog.Logger
	failing     bool
}

func newQueue(exp sdklog.Exporter, size, batch int, every time.Duration, exported prometheus.Counter, dropped *prometheus.CounterVec) *queue {
	q := &queue{
		exp: exp, size: cmp.Or(size, DefaultQueueSize), batch: cmp.Or(batch, DefaultBatchSize), every: cmp.Or(every, DefaultInterval),
		exported: exported, dropped: dropped,
		kick: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}),
	}
	q.ring = make([]sdklog.Record, q.size)
	q.dropped.WithLabelValues(dropQueueFull)
	q.dropped.WithLabelValues(dropExportFailed)
	go q.loop()
	return q
}

func (q *queue) setLogger(l *slog.Logger) {
	q.mu.Lock()
	q.log = l
	q.mu.Unlock()
}

func (q *queue) Enabled(context.Context, sdklog.EnabledParameters) bool { return true }

// OnEmit queues a copy of r, never waiting.
func (q *queue) OnEmit(_ context.Context, r *sdklog.Record) error {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return nil
	}
	if q.n == q.size {
		q.ring[q.head] = sdklog.Record{}
		q.head = (q.head + 1) % q.size
		q.n--
		q.dropped.WithLabelValues(dropQueueFull).Inc()
	}
	q.ring[(q.head+q.n)%q.size] = r.Clone()
	q.n++
	full := q.n >= q.batch
	q.mu.Unlock()
	if full {
		select {
		case q.kick <- struct{}{}:
		default:
		}
	}
	return nil
}

// take removes up to a batch of the oldest lines.
func (q *queue) take() []sdklog.Record {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := min(q.n, q.batch)
	out := make([]sdklog.Record, n)
	for i := range n {
		out[i] = q.ring[q.head]
		q.ring[q.head] = sdklog.Record{}
		q.head = (q.head + 1) % q.size
	}
	q.n -= n
	return out
}

func (q *queue) loop() {
	defer close(q.done)
	t := time.NewTicker(q.every)
	defer t.Stop()
	for {
		select {
		case <-q.stop:
			return
		case <-t.C:
		case <-q.kick:
		}
		ctx, cancel := context.WithTimeout(context.Background(), exportTimeout)
		q.drain(ctx)
		cancel()
	}
}

// drain sends every line waiting, batch at a time, until none waits or
// ctx ends.
func (q *queue) drain(ctx context.Context) error {
	q.exportMu.Lock()
	defer q.exportMu.Unlock()
	for ctx.Err() == nil {
		recs := q.take()
		if len(recs) == 0 {
			return nil
		}
		err := q.exp.Export(ctx, recs)
		q.mu.Lock()
		log, was := q.log, q.failing
		q.failing = err != nil
		q.mu.Unlock()
		if err != nil {
			q.dropped.WithLabelValues(dropExportFailed).Add(float64(len(recs)))
			if !was && log != nil {
				log.Warn("cannot send log lines to the collector; they are dropped until it takes them, and still reach stderr and the files", "error", err)
			}
			return err
		}
		q.exported.Add(float64(len(recs)))
		if was && log != nil {
			log.Info("log lines reach the collector again")
		}
	}
	return ctx.Err()
}

func (q *queue) ForceFlush(ctx context.Context) error {
	if err := q.drain(ctx); err != nil {
		return err
	}
	return q.exp.ForceFlush(ctx)
}

// Shutdown stops the loop, sends what waits within ctx and shuts the
// exporter down; lines that come after are dropped.
func (q *queue) Shutdown(ctx context.Context) error {
	var err error
	q.stopOnce.Do(func() {
		close(q.stop)
		<-q.done
		err = q.drain(ctx)
		q.mu.Lock()
		q.closed = true
		q.mu.Unlock()
		err = errors.Join(err, q.exp.Shutdown(ctx))
	})
	return err
}

// shared is the queue as each provider's processor: the providers are
// never shut down, the queue is, once, by Logs.Shutdown.
type shared struct{ q *queue }

func (s shared) Enabled(ctx context.Context, p sdklog.EnabledParameters) bool {
	return s.q.Enabled(ctx, p)
}
func (s shared) OnEmit(ctx context.Context, r *sdklog.Record) error { return s.q.OnEmit(ctx, r) }
func (s shared) ForceFlush(ctx context.Context) error               { return s.q.ForceFlush(ctx) }
func (s shared) Shutdown(context.Context) error                     { return nil }

// CheckEndpoint says what is missing when a signal is on with no endpoint:
// url, from the config, else the OTEL_EXPORTER_OTLP_<SIGNAL>_ENDPOINT or
// OTEL_EXPORTER_OTLP_ENDPOINT variables. Without one the exporter would
// send to localhost, which is never what was meant.
func CheckEndpoint(key, url, signal string, getenv func(string) string) error {
	if url != "" || getenv("OTEL_EXPORTER_OTLP_"+signal+"_ENDPOINT") != "" || getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" {
		return nil
	}
	return fmt.Errorf("%s: no collector to send to: set telemetry.endpoint, %s.endpoint or OTEL_EXPORTER_OTLP_ENDPOINT", key, key)
}
