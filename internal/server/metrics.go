package server

import (
	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi/internal/registry"
)

type metrics struct {
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
	// rateLimited counts requests refused over a rate limit.
	rateLimited *prometheus.CounterVec
}

func newMetrics(pr *prometheus.Registry, reg *registry.Registry) *metrics {
	m := &metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_requests_total",
			Help: "Requests forwarded to plugins by plugin and status code.",
		}, []string{"plugin", "code"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kigumi_request_duration_seconds",
			Help:    "Forwarded request duration by plugin.",
			Buckets: prometheus.DefBuckets,
		}, []string{"plugin"}),
		rateLimited: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_rate_limited_total",
			Help: "Requests refused over a rate limit, by kind of caller (user or anonymous).",
		}, []string{"kind"}),
	}
	pr.MustRegister(m.requests, m.duration, m.rateLimited, &upCollector{reg})
	return m
}

// upCollector reports plugin readiness at scrape time.
type upCollector struct{ reg *registry.Registry }

var upDesc = prometheus.NewDesc("kigumi_plugin_up", "1 when the plugin is ready.", []string{"plugin"}, nil)

func (c *upCollector) Describe(ch chan<- *prometheus.Desc) { ch <- upDesc }

func (c *upCollector) Collect(ch chan<- prometheus.Metric) {
	for _, st := range c.reg.States() {
		v := 0.0
		if st.Status == registry.StatusReady {
			v = 1
		}
		ch <- prometheus.MustNewConstMetric(upDesc, prometheus.GaugeValue, v, st.Name)
	}
}
