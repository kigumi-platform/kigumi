package audit

import "github.com/prometheus/client_golang/prometheus"

type metrics struct {
	events       *prometheus.CounterVec
	writeErrors  prometheus.Counter
	refused      prometheus.Counter
	invalid      prometheus.Counter
	bytes        prometheus.Gauge
	writeSeconds prometheus.Histogram
	sinks        *sinkMetrics
}

func newMetrics() *metrics {
	return &metrics{
		events: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_audit_events_total",
			Help: "Audit events written to the log, by type and outcome.",
		}, []string{"type", "outcome"}),
		writeErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kigumi_audit_write_errors_total",
			Help: "Writes of audit events to the log that failed, each of one or more events.",
		}),
		refused: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kigumi_audit_refused_total",
			Help: "Audit events not written because the log could not take them: failing, full or too busy.",
		}),
		invalid: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kigumi_audit_invalid_total",
			Help: "Audit events not written because they were not what their type allows: a bug in their writer.",
		}),
		bytes: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "kigumi_audit_log_bytes",
			Help: "The size of this instance's audit log on disk.",
		}),
		writeSeconds: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "kigumi_audit_write_seconds",
			Help:    "How long a write of audit events to the log took, fsync included.",
			Buckets: []float64{.0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1},
		}),
	}
}

// Collector serves the log's metrics.
func (l *Log) Collector() prometheus.Collector { return l.m }

func (m *metrics) Describe(ch chan<- *prometheus.Desc) {
	m.events.Describe(ch)
	m.sinks.Describe(ch)
	for _, c := range []prometheus.Collector{m.writeErrors, m.refused, m.invalid, m.bytes, m.writeSeconds} {
		c.Describe(ch)
	}
}

func (m *metrics) Collect(ch chan<- prometheus.Metric) {
	m.events.Collect(ch)
	m.sinks.Collect(ch)
	for _, c := range []prometheus.Collector{m.writeErrors, m.refused, m.invalid, m.bytes, m.writeSeconds} {
		c.Collect(ch)
	}
}
