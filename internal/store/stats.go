package store

import (
	"errors"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

type stats struct {
	listening prometheus.Gauge
	duration  prometheus.Histogram
	failures  *prometheus.CounterVec
}

func newStats() stats {
	return stats{
		listening: prometheus.NewGauge(prometheus.GaugeOpts{Name: "kigumi_database_listening", Help: "1 while core hears of other replicas' changes at once, 0 while it finds them within seconds."}),
		duration: prometheus.NewHistogram(prometheus.HistogramOpts{Name: "kigumi_database_call_duration_seconds", Help: "How long core's calls to its database take.",
			Buckets: []float64{.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 3}}),
		failures: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kigumi_database_failures_total", Help: "Core's calls to its database that failed, by reason: unavailable or error."}, []string{"reason"}),
	}
}

func (s *stats) took(d time.Duration, err error) {
	s.duration.Observe(d.Seconds())
	switch {
	case errors.Is(err, ErrUnavailable):
		s.failures.WithLabelValues("unavailable").Inc()
	case err != nil:
		s.failures.WithLabelValues("error").Inc()
	}
}

// Collectors are the store's metrics.
func (d *DB) Collectors() []prometheus.Collector {
	for _, r := range []string{"unavailable", "error"} {
		d.stats.failures.WithLabelValues(r)
	}
	up := prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "kigumi_database_up", Help: "1 while core can use its database, else 0."}, func() float64 {
		if d.Err() != nil {
			return 0
		}
		return 1
	})
	return []prometheus.Collector{up, d.stats.listening, d.stats.duration, d.stats.failures}
}
