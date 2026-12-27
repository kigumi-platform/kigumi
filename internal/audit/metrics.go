package audit

import (
	"cmp"

	"github.com/prometheus/client_golang/prometheus"
)

type metrics struct {
	events         *prometheus.CounterVec
	writeErrors    prometheus.Counter
	refused        prometheus.Counter
	invalid        prometheus.Counter
	bytes          prometheus.Gauge
	writeSeconds   prometheus.Histogram
	prunedFiles    prometheus.Counter
	prunedBytes    prometheus.Counter
	blocked        *prometheus.GaugeVec
	maxBytes       prometheus.Gauge
	checkpointTime prometheus.Gauge
	sinks          *sinkMetrics
	log            *Log // for its conditions, at scrape time
}

var conditionDesc = prometheus.NewDesc("kigumi_audit_condition",
	"1 for the status of each of the audit log's conditions, as core's status shows them, 0 for the others: True, False or Unknown; severity is how bad False is: Error, Warning or Info.",
	[]string{"type", "status", "severity"}, nil)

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
		maxBytes: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "kigumi_audit_log_max_bytes",
			Help: "How much this instance's audit log may hold, audit.maxSize; 0 when it has no limit.",
		}),
		checkpointTime: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "kigumi_audit_checkpoint_timestamp_seconds",
			Help: "When the last checkpoint of this instance's audit log was signed, in Unix seconds.",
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
			Help: "1 when files of the audit log are past audit.retentionDays but kept, by why: hold (a legal hold covers one of their events), holds_unknown (the legal holds cannot be read), sink_behind (a sink has not taken them) or unsigned (no checkpoint signs them yet).",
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
	ch <- conditionDesc
	for _, c := range []prometheus.Collector{m.writeErrors, m.refused, m.invalid, m.bytes, m.writeSeconds, m.prunedFiles, m.prunedBytes, m.blocked, m.maxBytes, m.checkpointTime} {
		c.Describe(ch)
	}
}

func (m *metrics) Collect(ch chan<- prometheus.Metric) {
	m.events.Collect(ch)
	m.sinks.Collect(ch)
	if m.log != nil {
		for _, c := range m.log.Conditions() {
			for _, s := range []string{"True", "False", "Unknown"} {
				v := 0.0
				if c.Status == s {
					v = 1
				}
				ch <- prometheus.MustNewConstMetric(conditionDesc, prometheus.GaugeValue, v, c.Type, s, cmp.Or(c.Severity, "Error"))
			}
		}
	}
	for _, c := range []prometheus.Collector{m.writeErrors, m.refused, m.invalid, m.bytes, m.writeSeconds, m.prunedFiles, m.prunedBytes, m.blocked, m.maxBytes, m.checkpointTime} {
		c.Collect(ch)
	}
}
