package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/graph"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

// TestPluginMetrics: core serves the metrics of ready plugins that declare
// them, labelled with the plugin; what would break its answer is dropped
// and counted; a slow or failing plugin is counted and left out;
// plugins[].telemetry.metrics turns one off or changes its limit.
func TestPluginMetrics(t *testing.T) {
	many := strings.Builder{}
	for i := range config.DefaultPluginSeries + 1 {
		fmt.Fprintf(&many, "many_total{n=\"%d\"} 1\n", i)
	}
	var plainHits, offHits atomic.Int32
	plugins := []struct {
		name    string
		metrics bool
		ready   bool
		h       http.HandlerFunc
	}{
		{"alpha", true, true, text(`# HELP alpha_jobs_total Jobs.
# TYPE alpha_jobs_total counter
alpha_jobs_total{plugin="x",kind="a"} 3
# TYPE alpha_seconds histogram
alpha_seconds_bucket{le="1"} 1
alpha_seconds_bucket{le="+Inf"} 2
alpha_seconds_sum 1.5
alpha_seconds_count 2
kigumi_requests_total 9
shared 1
`)},
		{"beta", true, true, text(`# HELP shared Other help.
# TYPE alpha_jobs_total gauge
alpha_jobs_total 1
# TYPE alpha_seconds_count counter
alpha_seconds_count 1
# TYPE shared untyped
shared 2
beta_up{__bad="x"} 1
`)},
		{"many", true, true, text(many.String())},
		{"broken", true, true, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", 500) }},
		{"garbled", true, true, text("this is { not metrics\n")},
		{"slow", true, true, func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
		}},
		{"plain", false, true, func(w http.ResponseWriter, _ *http.Request) { plainHits.Add(1); text("plain_x 1\n")(w, nil) }},
		{"down", true, false, text("down_x 1\n")},
		{"capped", true, true, text("capped_x{n=\"1\"} 1\ncapped_x{n=\"2\"} 1\ncapped_x{n=\"3\"} 1\n")},
		{"off", true, true, func(w http.ResponseWriter, _ *http.Request) { offHits.Add(1); text("off_x 1\n")(w, nil) }},
	}
	off := false
	var nodes []graph.Node
	for _, p := range plugins {
		nodes = append(nodes, graph.Node{Name: p.name, Mount: "/" + p.name})
	}
	g, err := graph.Resolve(nodes)
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	for _, p := range plugins {
		mux := http.NewServeMux()
		mux.Handle("GET /_kigumi/metrics", p.h)
		srv := httptest.NewServer(mux)
		t.Cleanup(srv.Close)
		c, _ := plugin.NewURLClient(p.name, srv.URL, "t")
		reg.Add(&registry.Entry{Name: p.name, Mount: "/" + p.name, Client: c, Manifest: &manifest.Manifest{Version: "1.0.0", Metrics: p.metrics}})
		reg.SetHealth(p.name, p.ready, nil)
	}
	signer, _ := identity.GenerateSigner()
	h := New(Options{Registry: reg, Signer: signer, Auth: withGuest(nil, true), PluginMetrics: map[string]*config.PluginMetrics{
		"capped": {MaxSeries: 2}, "off": {Enabled: &off},
	}})

	start := time.Now()
	rec := do(h, "GET", "/_kigumi/metrics", nil)
	if took := time.Since(start); took > pluginScrapeTimeout+time.Second {
		t.Errorf("a slow plugin held core's metrics for %s", took)
	}
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`# HELP alpha_jobs_total Jobs.`,
		`alpha_jobs_total{exported_plugin="x",kind="a",plugin="alpha"} 3`,
		`alpha_seconds_count{plugin="alpha"} 2`,
		`alpha_seconds_bucket{plugin="alpha",le="+Inf"} 2`,
		`shared{plugin="alpha"} 1`,
		`shared{plugin="beta"} 2`,
		`many_total{n="1999",plugin="many"} 1`,
		`kigumi_plugin_scrape_dropped_total{plugin="alpha",reason="reserved"} 1`,
		`kigumi_plugin_scrape_dropped_total{plugin="beta",reason="conflict"} 2`,
		`kigumi_plugin_scrape_dropped_total{plugin="beta",reason="invalid"} 1`,
		`kigumi_plugin_scrape_dropped_total{plugin="many",reason="limit"} 1`,
		`capped_x{n="2",plugin="capped"} 1`,
		`kigumi_plugin_scrape_dropped_total{plugin="capped",reason="limit"} 1`,
		`kigumi_plugin_scrape_errors_total{plugin="broken"} 1`,
		`kigumi_plugin_scrape_errors_total{plugin="garbled"} 1`,
		`kigumi_plugin_scrape_errors_total{plugin="slow"} 1`,
		`kigumi_plugin_scrape_duration_seconds_count{plugin="alpha"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, bad := range []string{`kigumi_requests_total 9`, `alpha_jobs_total{plugin="beta"}`, `beta_up`, `plain_x`, `down_x`, `many_total{n="2000"`, `capped_x{n="3"`, `off_x`} {
		if strings.Contains(body, bad) {
			t.Errorf("served %s", bad)
		}
	}
	if !strings.Contains(body, "# HELP shared \n") && !strings.Contains(body, "# HELP shared\n") {
		t.Error("shared does not keep the first plugin's help")
	}
	if plainHits.Load() != 0 || offHits.Load() != 0 {
		t.Error("read the metrics of a plugin that does not declare them, or whose plugins[].telemetry.metrics.enabled is false")
	}
	if t.Failed() {
		t.Log(body)
	}
}

func text(s string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write([]byte(s))
	}
}
