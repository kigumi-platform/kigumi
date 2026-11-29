package otlpexport

import (
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	promBridge "go.opentelemetry.io/contrib/bridges/prometheus"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// MetricsOptions say where the metrics go, and how often.
type MetricsOptions struct {
	// URL is the collector's /v1/metrics; "" leaves it to the
	// OTEL_EXPORTER_OTLP_* variables.
	URL      string
	Interval time.Duration
	Version  string
	Logger   *slog.Logger
	// Exporter replaces OTLP, for tests.
	Exporter sdkmetric.Exporter
}

// Metrics sends what the scrape serves, plugins' metrics included, every
// interval: the scrape's registry read through OpenTelemetry's Prometheus
// bridge, so a send costs what a scrape does, and plugins' metrics are
// read once for scrapes and sends at the same time. Its counters are
// served whether it sends or not.
type Metrics struct {
	exports, failed prometheus.Counter

	mu      sync.Mutex
	mp      *sdkmetric.MeterProvider
	log     *slog.Logger
	failing bool
}

// NewMetrics is the counters, sending nothing until Start.
func NewMetrics() *Metrics {
	return &Metrics{
		exports: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kigumi_metrics_exports_total",
			Help: "Times core sent its metrics to the collector (telemetry.metrics.otlp).",
		}),
		failed: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kigumi_metrics_exports_failed_total",
			Help: "Times core could not send its metrics to the collector; the next send has them all again.",
		}),
	}
}

// Collectors are the counters, for /_kigumi/metrics.
func (m *Metrics) Collectors() []prometheus.Collector {
	return []prometheus.Collector{m.exports, m.failed}
}

// Start sends what g gathers every opts.Interval.
func (m *Metrics) Start(ctx context.Context, g prometheus.Gatherer, opts MetricsOptions) error {
	exp := opts.Exporter
	if exp == nil {
		var xo []otlpmetrichttp.Option
		if opts.URL != "" {
			xo = append(xo, otlpmetrichttp.WithEndpointURL(opts.URL))
		}
		var err error
		if exp, err = otlpmetrichttp.New(ctx, xo...); err != nil {
			return fmt.Errorf("metrics export: %w", err)
		}
	}
	res, err := coreResource(ctx, opts.Version)
	if err != nil {
		return fmt.Errorf("metrics export: %w", err)
	}
	reader := sdkmetric.NewPeriodicReader(&countingExporter{Exporter: exp, m: m},
		sdkmetric.WithInterval(opts.Interval),
		sdkmetric.WithProducer(exemplarIDs{promBridge.NewMetricProducer(promBridge.WithGatherer(g))}))
	m.mu.Lock()
	m.log = opts.Logger
	m.mp = sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader), sdkmetric.WithResource(res))
	m.mu.Unlock()
	return nil
}

// Shutdown sends the metrics a last time, within ctx.
func (m *Metrics) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	mp := m.mp
	m.mu.Unlock()
	if mp == nil {
		return nil
	}
	return mp.Shutdown(ctx)
}

// countingExporter counts the sends, and tells once of a collector that
// stops or starts taking them.
type countingExporter struct {
	sdkmetric.Exporter
	m *Metrics
}

func (e *countingExporter) Export(ctx context.Context, rm *metricdata.ResourceMetrics) error {
	err := e.Exporter.Export(ctx, rm)
	m := e.m
	m.mu.Lock()
	log, was := m.log, m.failing
	m.failing = err != nil
	m.mu.Unlock()
	if err != nil {
		m.failed.Inc()
		if !was && log != nil {
			log.Warn("cannot send metrics to the collector; the scrape still serves them", "error", err)
		}
		return err
	}
	m.exports.Inc()
	if was && log != nil {
		log.Info("metrics reach the collector again")
	}
	return nil
}

// exemplarIDs gives exemplars their trace and span ids as OTLP has them, 16
// and 8 bytes: the Prometheus bridge copies the trace_id and span_id labels'
// hex text as it is, 32 and 16 bytes, and a collector refuses the whole
// send for one such id. An id that is neither is dropped, and the exemplar
// kept without it.
type exemplarIDs struct{ sdkmetric.Producer }

func (p exemplarIDs) Produce(ctx context.Context) ([]metricdata.ScopeMetrics, error) {
	sms, err := p.Producer.Produce(ctx)
	for _, sm := range sms {
		for _, m := range sm.Metrics {
			switch d := m.Data.(type) {
			case metricdata.Sum[float64]:
				for _, dp := range d.DataPoints {
					fixIDs(dp.Exemplars)
				}
			case metricdata.Sum[int64]:
				for _, dp := range d.DataPoints {
					fixIDs(dp.Exemplars)
				}
			case metricdata.Gauge[float64]:
				for _, dp := range d.DataPoints {
					fixIDs(dp.Exemplars)
				}
			case metricdata.Histogram[float64]:
				for _, dp := range d.DataPoints {
					fixIDs(dp.Exemplars)
				}
			case metricdata.ExponentialHistogram[float64]:
				for _, dp := range d.DataPoints {
					fixIDs(dp.Exemplars)
				}
			}
		}
	}
	return sms, err
}

func fixIDs[N int64 | float64](exs []metricdata.Exemplar[N]) {
	for i := range exs {
		exs[i].TraceID = otlpID(exs[i].TraceID, 16)
		exs[i].SpanID = otlpID(exs[i].SpanID, 8)
	}
}

// otlpID is id as n bytes: as it is, decoded from hex, or nil.
func otlpID(id []byte, n int) []byte {
	switch len(id) {
	case n:
		return id
	case 2 * n:
		b := make([]byte, n)
		if _, err := hex.Decode(b, id); err == nil {
			return b
		}
	}
	return nil
}
