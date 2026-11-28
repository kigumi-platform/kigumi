package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	specmetrics "kigumi.sadman.xyz/kigumi/spec/metrics"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

const (
	// pluginScrapeTimeout bounds reading one plugin's metrics, so a slow
	// plugin only goes missing from core's answer.
	pluginScrapeTimeout = 2 * time.Second
)

// The reasons a plugin's series are dropped.
const (
	dropReserved = specmetrics.NotReserved // a reserved family's name, such as kigumi_ (core's) or go_
	dropForeign  = specmetrics.NotOwn      // neither the plugin's prefix nor a shared family's
	dropConflict = "conflict"              // a name another plugin uses as another type
	dropInvalid  = "invalid"               // a series given twice, or a bad label
	dropLimit    = "limit"                 // past plugins[].telemetry.metrics.maxSeries
)

// pluginMetrics adds the metrics of ready or degraded plugins whose
// manifest has telemetry.metrics, unless plugins[].telemetry.metrics.enabled is false, to core's, as they are when core's are read,
// each with a plugin label. A plugin's own plugin label becomes exported_plugin. What
// would make core's answer fail, such as a series given twice or a name two
// plugins use as different types, is dropped and counted instead.
type pluginMetrics struct {
	reg      *registry.Registry
	log      *slog.Logger
	cfg      map[string]*config.PluginMetrics // plugins[].telemetry.metrics; a histogram or summary counts once to maxSeries
	errors   *prometheus.CounterVec
	duration *prometheus.HistogramVec
	dropped  *prometheus.CounterVec

	mu      sync.Mutex
	failing map[string]bool // plugins whose last scrape failed, so a failure is logged once
	foreign map[string]bool // plugins that served names not theirs, so that is logged once
	started map[string]bool // plugins whose scrape series start at 0
	reading *pluginRead     // the read in flight, which scrapes that come meanwhile share
}

// pluginRead is one read of every plugin's metrics; done is closed once
// names and fams are set.
type pluginRead struct {
	done   chan struct{}
	joined int // scrapes that shared it besides the first
	names  []string
	own    []string // each plugin's metrics prefix, before _
	fams   []map[string]*dto.MetricFamily
}

func newPluginMetrics(reg *registry.Registry, log *slog.Logger, cfg map[string]*config.PluginMetrics) *pluginMetrics {
	return &pluginMetrics{
		reg: reg,
		log: log,
		cfg: cfg,
		errors: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_plugin_scrape_errors_total",
			Help: "Reads of a plugin's metrics that failed or timed out, by plugin.",
		}, []string{"plugin"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kigumi_plugin_scrape_duration_seconds",
			Help:    "How long reading a plugin's metrics takes, by plugin.",
			Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2},
		}, []string{"plugin"}),
		dropped: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_plugin_scrape_dropped_total",
			Help: "Series of a plugin's metrics core left out, by plugin and reason (reserved, foreign, conflict, invalid, limit).",
		}, []string{"plugin", "reason"}),
		failing: map[string]bool{},
		foreign: map[string]bool{},
		started: map[string]bool{},
	}
}

// Describe describes nothing: the plugins' metrics are known only once read.
func (p *pluginMetrics) Describe(chan<- *prometheus.Desc) {}

// Collect reads every plugin's metrics at once and sends them in the order
// of the plugins' names, so the first to use a name decides its type, then
// the scrape's own metrics, this scrape included. Scrapes at the same time
// share one read, so more scrapers do not mean more calls to plugins.
func (p *pluginMetrics) Collect(ch chan<- prometheus.Metric) {
	rd := p.read()
	seen := map[string]dto.MetricType{} // the names sent, and their types
	help := map[string]string{}
	for i, name := range rd.names {
		p.send(ch, name, rd.own[i], rd.fams[i], seen, help)
	}
	p.errors.Collect(ch)
	p.duration.Collect(ch)
	p.dropped.Collect(ch)
}

// read is the read in flight, or a new one; send only reads what it read,
// so scrapes can share it.
func (p *pluginMetrics) read() *pluginRead {
	p.mu.Lock()
	if rd := p.reading; rd != nil {
		rd.joined++
		p.mu.Unlock()
		<-rd.done
		return rd
	}
	rd := &pluginRead{done: make(chan struct{})}
	p.reading = rd
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.reading = nil
		p.mu.Unlock()
		close(rd.done)
	}()
	own := map[string]string{}
	for _, st := range p.reg.States() {
		// Degraded plugins answer, and their metrics may say why.
		up := st.Status == registry.StatusReady || st.Status == registry.StatusDegraded
		if e, ok := p.reg.Get(st.Name); ok && up && e.Manifest != nil && e.Manifest.ServesMetrics() && p.cfg[st.Name].On() {
			own[st.Name] = e.Manifest.OwnMetrics(st.Name)
		}
	}
	names := slices.Sorted(maps.Keys(own))
	p.mu.Lock()
	for _, n := range names {
		if !p.started[n] { // from 0, so an increase() alert sees the first error or drop
			p.started[n] = true
			p.errors.WithLabelValues(n)
			for _, reason := range []string{dropReserved, dropForeign, dropConflict, dropInvalid, dropLimit} {
				p.dropped.WithLabelValues(n, reason)
			}
		}
	}
	p.mu.Unlock()
	rd.names, rd.fams = names, make([]map[string]*dto.MetricFamily, len(names))
	for _, n := range names {
		rd.own = append(rd.own, own[n])
	}
	var wg sync.WaitGroup
	for i, name := range names {
		wg.Go(func() { rd.fams[i] = p.scrape(name) })
	}
	wg.Wait()
	return rd
}

// scrape reads one plugin's metrics; nil when they cannot be read.
func (p *pluginMetrics) scrape(name string) map[string]*dto.MetricFamily {
	e, ok := p.reg.Get(name)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), pluginScrapeTimeout)
	defer cancel()
	start := time.Now()
	b, contentType, err := e.Client.Metrics(ctx)
	var fams map[string]*dto.MetricFamily
	if err == nil {
		fams, err = decodeMetrics(b, contentType)
	}
	p.duration.WithLabelValues(name).Observe(time.Since(start).Seconds())
	p.mu.Lock()
	was := p.failing[name]
	p.failing[name] = err != nil
	p.mu.Unlock()
	if err != nil {
		p.errors.WithLabelValues(name).Inc()
		if !was {
			p.log.Warn("cannot read plugin metrics", "plugin", name, "error", err)
		}
		return nil
	}
	return fams
}

// protoFormat is Prometheus's delimited protobuf with names escaped to the
// legacy characters, so decoding it checks names as the text parser does.
var protoFormat = expfmt.Format(string(expfmt.NewFormat(expfmt.TypeProtoDelim)) + "; escaping=underscores")

// decodeMetrics reads a plugin's metrics in the format they came in:
// delimited protobuf, which keeps their exemplars, or the text format.
func decodeMetrics(b []byte, contentType string) (map[string]*dto.MetricFamily, error) {
	if expfmt.ResponseFormat(http.Header{"Content-Type": {contentType}}).FormatType() != expfmt.TypeProtoDelim {
		parser := expfmt.NewTextParser(model.LegacyValidation)
		return parser.TextToMetricFamilies(bytes.NewReader(b))
	}
	fams := map[string]*dto.MetricFamily{}
	dec := expfmt.NewDecoder(bytes.NewReader(b), protoFormat)
	for {
		f := &dto.MetricFamily{}
		if err := dec.Decode(f); errors.Is(err, io.EOF) {
			return fams, nil
		} else if err != nil {
			return nil, err
		}
		if _, ok := fams[f.GetName()]; ok {
			return nil, fmt.Errorf("metric family %s given twice", f.GetName())
		}
		fams[f.GetName()] = f
	}
}

// send sends one plugin's metrics that core's answer can take.
func (p *pluginMetrics) send(ch chan<- prometheus.Metric, plugin, own string, fams map[string]*dto.MetricFamily, seen map[string]dto.MetricType, help map[string]string) {
	drop := func(reason string, n int) {
		if n > 0 {
			p.dropped.WithLabelValues(plugin, reason).Add(float64(n))
		}
	}
	names := make([]string, 0, len(fams))
	for n := range fams {
		names = append(names, n)
	}
	slices.Sort(names)
	series, limit := 0, p.cfg[plugin].Limit()
	for _, n := range names {
		f := fams[n]
		allowed, why := specmetrics.Allowed(own, n)
		switch t, ok := seen[n]; {
		case !allowed:
			drop(why, len(f.Metric))
			p.warnForeign(plugin, own, n, why)
			continue
		case ok && t != f.GetType(), !ok && collides(n, f.GetType(), seen):
			drop(dropConflict, len(f.Metric))
			continue
		}
		if _, ok := help[n]; !ok {
			help[n] = f.GetHelp() // the first plugin's, as one name has one help
		}
		desc := prometheus.NewDesc(n, help[n], nil, nil)
		keys := map[string]bool{}
		sent := false
		for _, m := range f.Metric {
			labels, key, ok := pluginLabels(plugin, m.Label, f.GetType())
			switch {
			case !ok || keys[key]:
				drop(dropInvalid, 1)
				continue
			case series == limit:
				drop(dropLimit, 1)
				continue
			}
			keys[key] = true
			series++
			sent = true
			ch <- &pluginMetric{desc: desc, m: m, labels: labels}
		}
		if sent {
			seen[n] = f.GetType()
		}
	}
}

// pluginLabels are m's labels with plugin added and sorted, and a key that
// is the same for series with the same labels; not ok when a label cannot
// be served.
func pluginLabels(plugin string, in []*dto.LabelPair, t dto.MetricType) (labels []*dto.LabelPair, key string, ok bool) {
	labels = make([]*dto.LabelPair, 0, len(in)+1)
	for _, l := range in {
		name, value := l.GetName(), l.GetValue()
		if name == "plugin" {
			name = "exported_plugin"
		}
		if !model.LegacyValidation.IsValidLabelName(name) || strings.HasPrefix(name, "__") || !utf8.ValidString(value) ||
			(t == dto.MetricType_SUMMARY && name == "quantile") {
			return nil, "", false
		}
		labels = append(labels, &dto.LabelPair{Name: &name, Value: &value})
	}
	labels = append(labels, &dto.LabelPair{Name: new("plugin"), Value: &plugin})
	slices.SortFunc(labels, func(a, b *dto.LabelPair) int { return strings.Compare(a.GetName(), b.GetName()) })
	var k strings.Builder
	for i, l := range labels {
		if i > 0 && labels[i-1].GetName() == l.GetName() {
			return nil, "", false
		}
		k.WriteString(l.GetName())
		k.WriteByte(0xff)
		k.WriteString(l.GetValue())
		k.WriteByte(0xff)
	}
	return labels, k.String(), true
}

// collides reports whether name, of type t, would clash with a name sent
// already in the text format, as a histogram foo does with a counter
// foo_count: what client_golang refuses to serve.
func collides(name string, t dto.MetricType, seen map[string]dto.MetricType) bool {
	for _, suffix := range []string{"_count", "_sum", "_bucket"} {
		if base, ok := strings.CutSuffix(name, suffix); ok {
			switch seen[base] {
			case dto.MetricType_HISTOGRAM:
				return true
			case dto.MetricType_SUMMARY:
				if suffix != "_bucket" {
					return true
				}
			}
		}
	}
	has := func(suffix string) bool { _, ok := seen[name+suffix]; return ok }
	switch t {
	case dto.MetricType_HISTOGRAM:
		return has("_count") || has("_sum") || has("_bucket")
	case dto.MetricType_SUMMARY:
		return has("_count") || has("_sum")
	}
	return false
}

// pluginMetric is one series read from a plugin.
type pluginMetric struct {
	desc   *prometheus.Desc
	m      *dto.Metric
	labels []*dto.LabelPair
}

func (m *pluginMetric) Desc() *prometheus.Desc { return m.desc }

// Write writes the series as read, with its labels and without the
// plugin's timestamp: it is as of core's scrape.
func (m *pluginMetric) Write(out *dto.Metric) error {
	out.Label = m.labels
	out.Counter, out.Gauge, out.Untyped = m.m.Counter, m.m.Gauge, m.m.Untyped
	out.Histogram, out.Summary = m.m.Histogram, m.m.Summary
	return nil
}

// warnForeign logs, once a plugin, that it served name, which is not its
// to serve: why is reserved or foreign.
func (p *pluginMetrics) warnForeign(plugin, own, name, why string) {
	p.mu.Lock()
	was := p.foreign[plugin]
	p.foreign[plugin] = true
	p.mu.Unlock()
	if !was {
		p.log.Warn("dropping plugin metrics that are not the plugin's to serve; it serves names starting "+own+"_ and the shared families (see the plugin protocol's GET /_kigumi/metrics)",
			"plugin", plugin, "metric", name, "reason", why)
	}
}
