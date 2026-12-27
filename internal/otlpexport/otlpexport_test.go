package otlpexport

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"kigumi.sadman.xyz/kigumi/internal/logging"
)

// logSink keeps what is exported; while hold is set, exports wait for it.
type logSink struct {
	mu   sync.Mutex
	recs []sdklog.Record
	err  error
	hold chan struct{}
}

func (s *logSink) Export(ctx context.Context, recs []sdklog.Record) error {
	s.mu.Lock()
	hold := s.hold
	s.mu.Unlock()
	if hold != nil {
		<-hold
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	for _, r := range recs {
		s.recs = append(s.recs, r.Clone())
	}
	return nil
}
func (s *logSink) Shutdown(context.Context) error   { return nil }
func (s *logSink) ForceFlush(context.Context) error { return nil }

func (s *logSink) got() []sdklog.Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sdklog.Record(nil), s.recs...)
}

func attrs(r sdklog.Record) map[string]string {
	out := map[string]string{}
	r.WalkAttributes(func(kv attribute.KeyValue) bool { out[string(kv.Key)] = kv.Value.Emit(); return true })
	return out
}

func resourceAttr(r sdklog.Record, key string) string {
	v, _ := r.Resource().Set().Value(attribute.Key(key))
	return v.Emit()
}

func newLogs(t *testing.T, sink *logSink, opts LogsOptions) (*Logs, *slog.Logger) {
	t.Helper()
	opts.Exporter = sink
	opts.Version = "1.2.3"
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "deployment.environment.name=prod,service.version=9")
	t.Setenv("OTEL_SERVICE_NAME", "")
	l, err := NewLogs(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Shutdown(context.Background()) })
	out, err := logging.Open(logging.Options{Stderr: &bytes.Buffer{}, Level: slog.LevelDebug, Floor: slog.LevelDebug, Sinks: []slog.Handler{l.Handler()}})
	if err != nil {
		t.Fatal(err)
	}
	l.SetLogger(out.Logger)
	return l, out.Logger
}

// TestLogs: a line goes with its message, level, fields and trace context;
// a plugin's own line as the plugin's service, core's lines about it as
// kigumi's.
func TestLogs(t *testing.T) {
	sink := &logSink{}
	l, log := newLogs(t, sink, LogsOptions{})
	l.SetVersions(func(name string) string { return map[string]string{"catalog": "4.5.6"}[name] })
	log.With("req", 7, "trace_id", "0af7651916cd43dd8448eb211c80319c", "span_id", "b7ad6b7169203331").WithGroup("http").Info("served", "status", 200, "took", time.Second)
	pl := log.With("plugin", "catalog")
	pl.Warn("plugin exited, restarting")
	pl.LogAttrs(logging.PluginLine(context.Background(), "catalog"), slog.LevelError, "cannot read", slog.String("err", "boom"))
	if err := l.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	recs := sink.got()
	if len(recs) != 3 {
		t.Fatalf("%d records", len(recs))
	}
	r := recs[0]
	a := attrs(r)
	if r.Body().Emit() != "served" || r.Severity() != 9 || r.SeverityText() != "INFO" || a["req"] != "7" || !strings.Contains(a["http"], "status") {
		t.Errorf("served: %q %v %q %v", r.Body().Emit(), r.Severity(), r.SeverityText(), a)
	}
	if r.TraceID().String() != "0af7651916cd43dd8448eb211c80319c" || r.SpanID().String() != "b7ad6b7169203331" {
		t.Errorf("trace context %s %s", r.TraceID(), r.SpanID())
	}
	if _, ok := a["trace_id"]; ok {
		t.Error("trace_id kept as a field too")
	}
	if resourceAttr(r, "service.name") != "kigumi" || resourceAttr(r, "deployment.environment.name") != "prod" {
		t.Errorf("core's resource: %v", r.Resource())
	}
	if r := recs[1]; resourceAttr(r, "service.name") != "kigumi" || attrs(r)["plugin"] != "catalog" || r.Severity() != 13 {
		t.Errorf("core's line about a plugin: %v %v", r.Resource(), attrs(r))
	}
	r = recs[2]
	if resourceAttr(r, "service.name") != "catalog" || resourceAttr(r, "kigumi.plugin") != "catalog" || resourceAttr(r, "service.namespace") != "kigumi" ||
		resourceAttr(r, "deployment.environment.name") != "prod" || resourceAttr(r, "service.version") != "4.5.6" {
		t.Errorf("the plugin's resource: %v", r.Resource())
	}
	if a := attrs(r); a["plugin"] != "" || a["err"] != "boom" || r.Severity() != 17 {
		t.Errorf("the plugin's line: %v", a)
	}
	if n := testutil.ToFloat64(l.q.exported); n != 3 {
		t.Errorf("exported %v", n)
	}
}

// TestLogsQueue: lines that come faster than they go drop the oldest,
// counted; a collector that refuses them drops them, counted and told of
// once; nothing ever waits.
func TestLogsQueue(t *testing.T) {
	sink := &logSink{hold: make(chan struct{})}
	l, log := newLogs(t, sink, LogsOptions{QueueSize: 3, BatchSize: 1, Interval: time.Hour})
	log.Info("first") // taken by the loop, which then waits on the export
	for deadline := time.Now().Add(5 * time.Second); ; {
		l.q.mu.Lock()
		n := l.q.n
		l.q.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the loop did not take the line")
		}
		time.Sleep(5 * time.Millisecond)
	}
	start := time.Now()
	for _, m := range []string{"a", "b", "c", "d", "e"} {
		log.Info(m)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("logging waited on the collector for %s", took)
	}
	if n := testutil.ToFloat64(l.q.dropped.WithLabelValues(dropQueueFull)); n != 2 {
		t.Errorf("dropped as the queue was full: %v", n)
	}
	close(sink.hold)
	sink.mu.Lock()
	sink.hold = nil
	sink.mu.Unlock()
	if err := l.q.ForceFlush(context.Background()); err != nil {
		t.Fatal(err)
	}
	var bodies []string
	for _, r := range sink.got() {
		bodies = append(bodies, r.Body().Emit())
	}
	if strings.Join(bodies, " ") != "first c d e" {
		t.Errorf("sent %q, want the oldest dropped", bodies)
	}

	// What the queue tells of goes apart here, so counts are exact.
	var told bytes.Buffer
	var toldMu sync.Mutex
	l.SetLogger(slog.New(slog.NewTextHandler(&lockedWriter{&told, &toldMu}, nil)))
	sink.mu.Lock()
	sink.err = errors.New("collector down")
	sink.mu.Unlock()
	log.Info("lost")
	log.Info("lost too")
	l.q.ForceFlush(context.Background())
	l.q.ForceFlush(context.Background())
	if n := testutil.ToFloat64(l.q.dropped.WithLabelValues(dropExportFailed)); n != 2 {
		t.Errorf("dropped as the export failed: %v", n)
	}
	sink.mu.Lock()
	sink.err = nil
	sink.mu.Unlock()
	log.Info("back")
	l.q.ForceFlush(context.Background())
	if b := sink.got(); len(b) != 5 || b[4].Body().Emit() != "back" {
		t.Errorf("after the collector came back: %d sent", len(b))
	}
	toldMu.Lock()
	out := told.String()
	toldMu.Unlock()
	if strings.Count(out, "cannot send log lines") != 1 || strings.Count(out, "reach the collector again") != 1 {
		t.Errorf("told:\n%s", out)
	}
}

// metricSink keeps the names of what is exported.
type metricSink struct {
	mu    sync.Mutex
	names []string
	sends int
	err   error
	rm    *metricdata.ResourceMetrics // the latest send
}

func (s *metricSink) Temporality(k sdkmetric.InstrumentKind) metricdata.Temporality {
	return sdkmetric.DefaultTemporalitySelector(k)
}
func (s *metricSink) Aggregation(k sdkmetric.InstrumentKind) sdkmetric.Aggregation {
	return sdkmetric.DefaultAggregationSelector(k)
}
func (s *metricSink) Export(_ context.Context, rm *metricdata.ResourceMetrics) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.sends++
	// A copy: the reader empties rm for its next send once this returns.
	s.rm = &metricdata.ResourceMetrics{Resource: rm.Resource}
	for _, sm := range rm.ScopeMetrics {
		s.rm.ScopeMetrics = append(s.rm.ScopeMetrics, metricdata.ScopeMetrics{Scope: sm.Scope, Metrics: slices.Clone(sm.Metrics)})
	}
	s.names = nil
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			s.names = append(s.names, m.Name)
		}
	}
	return nil
}
func (s *metricSink) ForceFlush(context.Context) error { return nil }
func (s *metricSink) Shutdown(context.Context) error   { return nil }

// TestMetrics: what the registry gathers is sent every interval and a
// last time on shutdown, each send counted.
func TestMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	jobs := prometheus.NewCounter(prometheus.CounterOpts{Name: "kigumi_jobs_total", Help: "Jobs."})
	jobs.Inc()
	reg.MustRegister(jobs)
	sink := &metricSink{err: errors.New("collector down")}
	m := NewMetrics()
	var buf bytes.Buffer
	if err := m.Start(context.Background(), reg, MetricsOptions{Interval: 20 * time.Millisecond, Exporter: sink, Logger: slog.New(slog.NewTextHandler(&buf, nil))}); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); testutil.ToFloat64(m.failed) < 2; {
		if time.Now().After(deadline) {
			t.Fatal("no failed sends")
		}
		time.Sleep(10 * time.Millisecond)
	}
	sink.mu.Lock()
	sink.err = nil
	sink.mu.Unlock()
	if err := m.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	if sink.sends == 0 || !strings.Contains(strings.Join(sink.names, " "), "kigumi_jobs") {
		t.Errorf("sent %d times: %v", sink.sends, sink.names)
	}
	if testutil.ToFloat64(m.exports) != float64(sink.sends) {
		t.Errorf("counted %v sends, made %d", testutil.ToFloat64(m.exports), sink.sends)
	}
	if out := buf.String(); strings.Count(out, "cannot send metrics") != 1 || !strings.Contains(out, "metrics reach the collector again") {
		t.Errorf("told:\n%s", out)
	}
}

// TestMetricsExemplarIDs: an exemplar's trace_id and span_id labels, hex,
// leave as OTLP's 16 and 8 bytes, which a collector takes; the bridge alone
// sends the hex text, which it refuses.
func TestMetricsExemplarIDs(t *testing.T) {
	const traceID, spanID = "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7"
	reg := prometheus.NewRegistry()
	h := prometheus.NewHistogram(prometheus.HistogramOpts{Name: "kigumi_wait_seconds", Help: "Waits."})
	h.(prometheus.ExemplarObserver).ObserveWithExemplar(0.2, prometheus.Labels{"trace_id": traceID, "span_id": spanID})
	c := prometheus.NewCounter(prometheus.CounterOpts{Name: "kigumi_odd_total", Help: "Odd ids."})
	c.(prometheus.ExemplarAdder).AddWithExemplar(1, prometheus.Labels{"trace_id": "not-hex", "span_id": "zz"})
	reg.MustRegister(h, c)
	sink := &metricSink{}
	m := NewMetrics()
	if err := m.Start(context.Background(), reg, MetricsOptions{Interval: time.Hour, Exporter: sink}); err != nil {
		t.Fatal(err)
	}
	if err := m.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	var got int
	for _, sm := range sink.rm.ScopeMetrics {
		for _, mt := range sm.Metrics {
			switch d := mt.Data.(type) {
			case metricdata.Histogram[float64]:
				for _, ex := range d.DataPoints[0].Exemplars {
					got++
					if hex.EncodeToString(ex.TraceID) != traceID || hex.EncodeToString(ex.SpanID) != spanID {
						t.Errorf("%s: exemplar ids %x %x, want %s %s", mt.Name, ex.TraceID, ex.SpanID, traceID, spanID)
					}
				}
			case metricdata.Sum[float64]:
				for _, ex := range d.DataPoints[0].Exemplars {
					got++
					if ex.TraceID != nil || ex.SpanID != nil {
						t.Errorf("%s: ids not hex kept as %q %q", mt.Name, ex.TraceID, ex.SpanID)
					}
				}
			}
		}
	}
	if got != 2 {
		t.Errorf("sent %d exemplars, want 2", got)
	}
}

// TestCheckEndpoint: a signal on with nowhere to go is an error naming
// what to set.
func TestCheckEndpoint(t *testing.T) {
	none := func(string) string { return "" }
	if err := CheckEndpoint("telemetry.log.otlp", "", "LOGS", none); err == nil || !strings.Contains(err.Error(), "telemetry.log.otlp.endpoint") {
		t.Errorf("no endpoint: %v", err)
	}
	for _, env := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT"} {
		if err := CheckEndpoint("telemetry.log.otlp", "", "LOGS", func(k string) string { return map[string]string{env: "http://c:4318"}[k] }); err != nil {
			t.Errorf("%s: %v", env, err)
		}
	}
	if err := CheckEndpoint("telemetry.log.otlp", "http://c:4318/v1/logs", "LOGS", none); err != nil {
		t.Error(err)
	}
}

type lockedWriter struct {
	w  *bytes.Buffer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
