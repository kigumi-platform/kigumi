package otlpexport

import (
	"context"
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
		sdkmetric.WithProducer(promBridge.NewMetricProducer(promBridge.WithGatherer(g))))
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
