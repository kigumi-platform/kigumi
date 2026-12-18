package audit

import "github.com/prometheus/client_golang/prometheus"

type metrics struct {
	events       *prometheus.CounterVec
	writeErrors  prometheus.Counter
	refused      prometheus.Counter
	invalid      prometheus.Counter
	bytes        prometheus.Gauge
	writeSeconds prometheus.Histogram
	prunedFiles  prometheus.Counter
	prunedBytes  prometheus.Counter
	blocked      *prometheus.GaugeVec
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
		prunedFiles: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kigumi_audit_pruned_files_total",
			Help: "Files of the audit log deleted for being past audit.retentionDays.",
		}),
		prunedBytes: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kigumi_audit_pruned_bytes_total",
			Help: "Bytes of the audit log deleted for being past audit.retentionDays.",
		}),
		blocked: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "kigumi_audit_prune_blocked",
			Help: "1 when files of the audit log are past audit.retentionDays but kept, by why: hold (a legal hold covers one of their events), sink_behind (a sink has not taken them) or unsigned (no checkpoint signs them yet).",
		}, []string{"reason"}),
	}
}

// setBlocked says why files past retention are kept, "" when none are.
func (m *metrics) setBlocked(reason string) {
	for _, r := range blockedReasons {
		v := 0.0
		if r == reason {
			v = 1
		}
		m.blocked.WithLabelValues(r).Set(v)
	}
}

// Collector serves the log's metrics.
func (l *Log) Collector() prometheus.Collector { return l.m }

func (m *metrics) Describe(ch chan<- *prometheus.Desc) {
	m.events.Describe(ch)
	m.sinks.Describe(ch)
	for _, c := range []prometheus.Collector{m.writeErrors, m.refused, m.invalid, m.bytes, m.writeSeconds, m.prunedFiles, m.prunedBytes, m.blocked} {
		c.Describe(ch)
	}
}

func (m *metrics) Collect(ch chan<- prometheus.Metric) {
	m.events.Collect(ch)
	m.sinks.Collect(ch)
	for _, c := range []prometheus.Collector{m.writeErrors, m.refused, m.invalid, m.bytes, m.writeSeconds, m.prunedFiles, m.prunedBytes, m.blocked} {
		c.Collect(ch)
	}
}
