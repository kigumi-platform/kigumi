// Package tracing is core's OpenTelemetry tracing: a server span for each
// request core serves, a client span for each call it makes to a plugin
// within one, and W3C trace context passed on to plugins.
//
// Who may set the trace a request joins is core's to say: a plugin, known by
// its token, continues its trace; anyone else, such as a browser, starts a
// new one linked to theirs, unless telemetry.tracing.trustIncoming. With
// tracing off nothing is recorded, but plugins' trace context still passes
// through and nobody else's does.
package tracing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"kigumi.sadman.xyz/kigumi/internal/config"
)

const tracerName = "kigumi.sadman.xyz/kigumi"

// contextHeaders are the W3C trace context headers core sets on the way to a
// plugin, so a caller's never reach it unchecked.
var contextHeaders = []string{"Traceparent", "Tracestate", "Baggage"}

// propagator reads and writes traceparent and tracestate; baggage is not
// passed on, as anyone may set it.
var propagator = propagation.TraceContext{}

// Tracing makes core's spans. The zero value is not usable; a nil *Tracing
// is tracing off.
type Tracing struct {
	tracer        trace.Tracer
	sdk           *sdktrace.TracerProvider // nil when off
	trustIncoming bool

	exported, failed prometheus.Counter
}

// Options are what New needs besides the config.
type Options struct {
	// Getenv reads the environment for Enabled; nil is os.Getenv. The
	// OTEL_* variables configure the exporter and resource as
	// OpenTelemetry documents.
	Getenv func(string) string
	// Version is core's, for service.version.
	Version string
	Logger  *slog.Logger
	// Exporter replaces OTLP, for tests.
	Exporter sdktrace.SpanExporter
}

// Enabled reports whether cfg or the environment turns tracing on; cfg is
// config.Telemetry.TracingConfig, with the shared endpoint.
func Enabled(cfg config.Tracing, getenv func(string) string) bool {
	if strings.EqualFold(getenv("OTEL_SDK_DISABLED"), "true") || (cfg.Enabled != nil && !*cfg.Enabled) {
		return false
	}
	return cfg.Endpoint != "" || getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" || getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != ""
}

// New returns core's tracing: recording when Enabled (or opts.Exporter is
// set), else passing plugins' trace context through only.
func New(ctx context.Context, cfg config.Tracing, opts Options) (*Tracing, error) {
	if opts.Getenv == nil {
		opts.Getenv = os.Getenv
	}
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	t := &Tracing{
		tracer:        noop.NewTracerProvider().Tracer(tracerName),
		trustIncoming: cfg.TrustIncoming,
		exported: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kigumi_tracing_spans_exported_total",
			Help: "Spans core sent to the collector.",
		}),
		failed: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kigumi_tracing_spans_failed_total",
			Help: "Spans core could not send to the collector, and dropped.",
		}),
	}
	// The SDK's own complaints, such as a full span queue, or a failed
	// send of the logs or metrics, which their exporters count and tell of
	// themselves; set whether tracing is on or not, or they would go to
	// stderr as they are.
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { opts.Logger.Debug("opentelemetry", "error", err) }))
	exp := opts.Exporter
	if exp == nil {
		if !Enabled(cfg, opts.Getenv) {
			return t, nil
		}
		var xo []otlptracehttp.Option
		if cfg.Endpoint != "" {
			xo = append(xo, otlptracehttp.WithEndpointURL(strings.TrimRight(cfg.Endpoint, "/")+"/v1/traces"))
		}
		var err error
		if exp, err = otlptracehttp.New(ctx, xo...); err != nil {
			return nil, fmt.Errorf("tracing: %w", err)
		}
	}
	// Ours first, so OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES win.
	env, err := resource.New(ctx, resource.WithFromEnv())
	if err != nil {
		return nil, fmt.Errorf("tracing: resource: %w", err)
	}
	res, err := resource.Merge(resource.NewSchemaless(attribute.String("service.name", "kigumi"), attribute.String("service.version", opts.Version)), env)
	if err != nil {
		return nil, fmt.Errorf("tracing: resource: %w", err)
	}
	t.sdk = sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(&countingExporter{SpanExporter: exp, t: t, log: opts.Logger}),
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.TraceIDRatioBased(cfg.Ratio()))),
	)
	t.tracer = t.sdk.Tracer(tracerName)
	return t, nil
}

// Collectors are the tracing metrics, for /_kigumi/metrics.
func (t *Tracing) Collectors() []prometheus.Collector {
	if t == nil {
		return nil
	}
	return []prometheus.Collector{t.exported, t.failed}
}

// Shutdown sends the spans not sent yet and stops; tracing off is a no-op.
func (t *Tracing) Shutdown(ctx context.Context) error {
	if t == nil || t.sdk == nil {
		return nil
	}
	return t.sdk.Shutdown(ctx)
}

// TrustIncoming is telemetry.tracing.trustIncoming.
func (t *Tracing) TrustIncoming() bool { return t != nil && t.trustIncoming }

// Serve runs next under a server span named for route, such as
// "GET /_kigumi/me". trusted says whether the caller's trace context is
// continued; when it is not, the span starts a new trace linked to it. The
// span ends when next returns.
func (t *Tracing) Serve(w http.ResponseWriter, r *http.Request, route string, trusted bool, next http.Handler) {
	if t == nil {
		next.ServeHTTP(w, r)
		return
	}
	remote := trace.SpanContextFromContext(propagator.Extract(context.Background(), propagation.HeaderCarrier(r.Header)))
	ctx := r.Context()
	so := []trace.SpanStartOption{
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(
			attribute.String("http.request.method", r.Method),
			attribute.String("url.path", r.URL.Path), // never the query: it may hold codes and tokens
			attribute.String("http.route", route),
		),
	}
	switch {
	case !remote.IsValid():
	case trusted || t.trustIncoming:
		ctx = trace.ContextWithRemoteSpanContext(ctx, remote)
	default:
		// The caller's trace is linked, not joined: it does not pick
		// core's trace id, nor whether core's spans are kept.
		so = append(so, trace.WithNewRoot(), trace.WithLinks(trace.Link{SpanContext: remote}))
	}
	ctx, span := t.tracer.Start(ctx, route, so...)
	defer span.End()
	sw := &statusWriter{ResponseWriter: w}
	next.ServeHTTP(sw, r.WithContext(ctx))
	code := sw.status
	if code == 0 {
		code = http.StatusOK
	}
	span.SetAttributes(attribute.Int("http.response.status_code", code))
	if code >= 500 {
		span.SetStatus(codes.Error, http.StatusText(code))
	}
}

// Annotate adds attributes to the request's span, such as the plugin
// core forwarded it to, once known.
func Annotate(ctx context.Context, kv ...attribute.KeyValue) {
	trace.SpanFromContext(ctx).SetAttributes(kv...)
}

// Exemplar is the trace of ctx's span as a Prometheus exemplar, so a
// latency bucket links to a trace that fell in it; nil when the span is
// not sampled, as its trace is never exported.
func Exemplar(ctx context.Context) prometheus.Labels {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsSampled() {
		return nil
	}
	return prometheus.Labels{"trace_id": sc.TraceID().String()}
}

// PluginRoute names the request's span for the plugin route that
// answered, as the plugin said in X-Kigumi-Route, such as
// "catalog GET /api/things/{id}", rather than core's catch-all.
func PluginRoute(ctx context.Context, plugin, route string) {
	span := trace.SpanFromContext(ctx)
	span.SetName(plugin + " " + route)
	span.SetAttributes(attribute.String("kigumi.route", route))
}

// Wrap returns what plugin.Client.WrapTransport takes for the named plugin:
// a call made within a span gets a client span and carries it to the
// plugin as traceparent; one made outside any, such as a health check, is
// not traced. Either way the caller's trace context headers are replaced.
func (t *Tracing) Wrap(plugin string) func(http.RoundTripper) http.RoundTripper {
	return func(base http.RoundTripper) http.RoundTripper {
		return &transport{base: base, t: t, plugin: plugin}
	}
}

type transport struct {
	base   http.RoundTripper
	t      *Tracing
	plugin string
}

func (tr *transport) RoundTrip(r *http.Request) (*http.Response, error) {
	// RoundTrip must not change the caller's request.
	r = r.Clone(r.Context())
	for _, h := range contextHeaders {
		r.Header.Del(h)
	}
	ctx := r.Context()
	parent := trace.SpanContextFromContext(ctx)
	if tr.t == nil || !parent.IsValid() {
		return tr.base.RoundTrip(r)
	}
	// With tracing off the tracer is a no-op, whose span is the trusted
	// parent: that passes on untouched.
	ctx, span := tr.t.tracer.Start(ctx, r.Method+" "+tr.plugin, trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("http.request.method", r.Method),
			attribute.String("url.path", r.URL.Path),
			attribute.String("kigumi.plugin", tr.plugin),
		))
	// The span ends when the answer starts: a stream lasts minutes.
	defer span.End()
	propagator.Inject(ctx, propagation.HeaderCarrier(r.Header))
	resp, err := tr.base.RoundTrip(r.WithContext(ctx))
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "plugin unreachable")
		return resp, err
	}
	span.SetAttributes(attribute.Int("http.response.status_code", resp.StatusCode))
	if resp.StatusCode >= 500 {
		span.SetStatus(codes.Error, http.StatusText(resp.StatusCode))
	}
	return resp, nil
}

// countingExporter counts what is sent and logs failures, at most once a
// minute, so a collector down is seen but does not flood the log.
type countingExporter struct {
	sdktrace.SpanExporter
	t      *Tracing
	log    *slog.Logger
	logged atomic.Int64 // unix seconds of the last failure logged
}

func (e *countingExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	err := e.SpanExporter.ExportSpans(ctx, spans)
	if err != nil && !errors.Is(err, context.Canceled) {
		e.t.failed.Add(float64(len(spans)))
		now := time.Now().Unix()
		if last := e.logged.Load(); now-last >= 60 && e.logged.CompareAndSwap(last, now) {
			e.log.Warn("cannot send spans to the collector", "spans", len(spans), "error", err)
		}
		return err
	}
	e.t.exported.Add(float64(len(spans)))
	return err
}

// statusWriter records the status and passes flushing through.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
