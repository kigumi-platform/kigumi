package server

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	dto "github.com/prometheus/client_model/go"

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
workqueue_shared 1
# TYPE workqueue_jobs_total counter
workqueue_jobs_total 3
# TYPE workqueue_seconds histogram
workqueue_seconds_bucket{le="+Inf"} 1
workqueue_seconds_sum 1
workqueue_seconds_count 1
`)},
		{"beta", true, true, text(`# HELP workqueue_shared Other help.
# TYPE workqueue_jobs_total gauge
workqueue_jobs_total 1
# TYPE workqueue_seconds_count counter
workqueue_seconds_count 1
# TYPE workqueue_shared untyped
workqueue_shared 2
alpha_jobs_total 7
go_goroutines 5
unprefixed_total 1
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
		reg.Add(&registry.Entry{Name: p.name, Mount: "/" + p.name, Client: c, Manifest: testManifest(p.metrics)})
		reg.SetHealth(p.name, p.ready, nil)
	}
	signer, _ := identity.GenerateSigner()
	h := New(Options{Registry: reg, Signer: signer, Auth: withGuest(nil, true), Settings: FixedSettings(PluginSettings{Metrics: map[string]*config.PluginMetrics{
		"capped": {MaxSeries: 2}, "off": {Enabled: &off},
	}})})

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
		`workqueue_shared{plugin="alpha"} 1`,
		`workqueue_shared{plugin="beta"} 2`,
		`many_total{n="1999",plugin="many"} 1`,
		`kigumi_plugin_scrape_dropped_total{plugin="alpha",reason="reserved"} 1`,
		`kigumi_plugin_scrape_dropped_total{plugin="beta",reason="conflict"} 2`,
		`kigumi_plugin_scrape_dropped_total{plugin="beta",reason="foreign"} 2`,
		`kigumi_plugin_scrape_dropped_total{plugin="beta",reason="reserved"} 1`,
		`kigumi_plugin_scrape_dropped_total{plugin="beta",reason="invalid"} 1`,
		`kigumi_plugin_scrape_dropped_total{plugin="many",reason="limit"} 1`,
		`capped_x{n="2",plugin="capped"} 1`,
		`kigumi_plugin_scrape_dropped_total{plugin="capped",reason="limit"} 1`,
		`kigumi_plugin_scrape_dropped_total{plugin="alpha",reason="foreign"} 0`, // from 0, so increase() sees the first
		`kigumi_plugin_scrape_errors_total{plugin="alpha"} 0`,
		`kigumi_plugin_scrape_errors_total{plugin="broken"} 1`,
		`kigumi_plugin_scrape_errors_total{plugin="garbled"} 1`,
		`kigumi_plugin_scrape_errors_total{plugin="slow"} 1`,
		`kigumi_plugin_scrape_duration_seconds_count{plugin="alpha"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, bad := range []string{`kigumi_requests_total 9`, `alpha_jobs_total{plugin="beta"}`, `go_goroutines{plugin="beta"}`, `unprefixed_total`, `beta_up`, `plain_x`, `down_x`, `many_total{n="2000"`, `capped_x{n="3"`, `off_x`} {
		if strings.Contains(body, bad) {
			t.Errorf("served %s", bad)
		}
	}
	if !strings.Contains(body, "# HELP workqueue_shared \n") && !strings.Contains(body, "# HELP workqueue_shared\n") {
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

// TestPluginMetricsShared: scrapes at the same time share one read of the
// plugins.
func TestPluginMetricsShared(t *testing.T) {
	var hits atomic.Int32
	release := make(chan struct{})
	g, _ := graph.Resolve([]graph.Node{{Name: "slow", Mount: "/slow"}})
	reg := registry.New(g)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-release
		text("slow_x 1\n")(w, r)
	}))
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(srv.Close)
	t.Cleanup(free) // before srv.Close, which waits for the plugin's answers
	c, _ := plugin.NewURLClient("slow", srv.URL, "t")
	reg.Add(&registry.Entry{Name: "slow", Mount: "/slow", Client: c, Manifest: testManifest(true)})
	reg.SetHealth("slow", true, nil)
	p := newPluginMetrics(reg, slog.New(slog.DiscardHandler), nil, nil)

	const scrapes = 3
	got := make(chan int, scrapes)
	for range scrapes {
		go func() {
			ch := make(chan prometheus.Metric, 100)
			p.Collect(ch)
			close(ch)
			n := 0
			for m := range ch {
				if strings.Contains(m.Desc().String(), `"slow_x"`) {
					n++
				}
			}
			got <- n
		}()
	}
	for deadline := time.Now().Add(5 * time.Second); ; {
		p.mu.Lock()
		joined := p.reading != nil && p.reading.joined == scrapes-1
		p.mu.Unlock()
		if joined {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the scrapes did not share the read")
		}
		time.Sleep(5 * time.Millisecond)
	}
	free()
	for range scrapes {
		if n := <-got; n != 1 {
			t.Errorf("a scrape sent slow_x %d times", n)
		}
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("the plugin was read %d times", n)
	}
	// The next scrape reads again.
	ch := make(chan prometheus.Metric, 100)
	p.Collect(ch)
	if n := hits.Load(); n != 2 {
		t.Errorf("a later scrape did not read again: %d", n)
	}
}

// TestPluginMetricsPrefix: a plugin serves names starting with its
// manifest's telemetry.metrics.prefix, not its configured name, when it
// has one.
func TestPluginMetricsPrefix(t *testing.T) {
	g, err := graph.Resolve([]graph.Node{{Name: "invoices", Mount: "/invoices"}})
	if err != nil {
		t.Fatal(err)
	}
	reg := registry.New(g)
	mux := http.NewServeMux()
	mux.Handle("GET /_kigumi/metrics", text("billing_jobs_total 1\ninvoices_jobs_total 1\n"))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c, _ := plugin.NewURLClient("invoices", srv.URL, "t")
	reg.Add(&registry.Entry{Name: "invoices", Mount: "/invoices", Client: c, Manifest: &manifest.Manifest{Version: "1.0.0", Telemetry: &manifest.Telemetry{Metrics: &manifest.TelemetryMetrics{Prefix: "billing"}}}})
	reg.SetHealth("invoices", true, nil)
	signer, _ := identity.GenerateSigner()
	body := do(New(Options{Registry: reg, Signer: signer, Auth: withGuest(nil, true)}), "GET", "/_kigumi/metrics", nil).Body.String()
	for _, want := range []string{`billing_jobs_total{plugin="invoices"} 1`, `kigumi_plugin_scrape_dropped_total{plugin="invoices",reason="foreign"} 1`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(body, "invoices_jobs_total") {
		t.Error("served the configured name's invoices_jobs_total")
	}
}

// testManifest is a manifest that serves metrics or not.
func testManifest(metrics bool) *manifest.Manifest {
	m := &manifest.Manifest{Version: "1.0.0"}
	if metrics {
		m.Telemetry = &manifest.Telemetry{Metrics: &manifest.TelemetryMetrics{}}
	}
	return m
}

// TestPluginMetricsExemplars: core asks a plugin for protobuf, which keeps
// exemplars, and serves them on in OpenMetrics, so a slow bucket of a
// plugin's histogram opens its trace as core's own do.
func TestPluginMetricsExemplars(t *testing.T) {
	g, err := graph.Resolve([]graph.Node{{Name: "billing", Mount: "/billing"}})
	if err != nil {
		t.Fatal(err)
	}
	pr := prometheus.NewRegistry()
	h := prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "billing_run_seconds", Buckets: []float64{1}}, []string{"op"})
	pr.MustRegister(h)
	h.WithLabelValues("charge").(prometheus.ExemplarObserver).ObserveWithExemplar(0.5, prometheus.Labels{"trace_id": "4bf92f3577b34da6a3ce929d0e0e4736"})
	var accept string
	mux := http.NewServeMux()
	ph := promhttp.HandlerFor(pr, promhttp.HandlerOpts{})
	mux.HandleFunc("GET /_kigumi/metrics", func(w http.ResponseWriter, r *http.Request) {
		accept = r.Header.Get("Accept")
		ph.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c, _ := plugin.NewURLClient("billing", srv.URL, "t")
	reg := registry.New(g)
	reg.Add(&registry.Entry{Name: "billing", Mount: "/billing", Client: c, Manifest: testManifest(true)})
	reg.SetHealth("billing", true, nil)
	signer, _ := identity.GenerateSigner()
	core := New(Options{Registry: reg, Signer: signer, Auth: withGuest(nil, true)})
	req := httptest.NewRequest("GET", "/_kigumi/metrics", nil)
	req.Header.Set("Accept", "application/openmetrics-text; version=1.0.0")
	rec := httptest.NewRecorder()
	core.ServeHTTP(rec, req)
	if !strings.Contains(accept, "application/vnd.google.protobuf") {
		t.Errorf("core asked for %q, not protobuf", accept)
	}
	want := `billing_run_seconds_bucket{op="charge",plugin="billing",le="1.0"} 1 # {trace_id="4bf92f3577b34da6a3ce929d0e0e4736"} 0.5`
	if !strings.Contains(rec.Body.String(), want) {
		t.Errorf("no %s in:\n%s", want, rec.Body)
	}
}

// TestPluginMetricsReplicas: each replica's series carry its name, one that
// can't be read leaves the others, and only the first replica of core serves
// those of plugins that run elsewhere.
func TestPluginMetricsReplicas(t *testing.T) {
	g, _ := graph.Resolve([]graph.Node{{Name: "many", Mount: "/many"}})
	reg := registry.New(g)
	port := "0"
	var addrs []netip.Addr
	for i := range 3 {
		ip := fmt.Sprintf("127.0.0.%d", i+1)
		ln, err := net.Listen("tcp", net.JoinHostPort(ip, port))
		if err != nil {
			t.Skipf("no %s here: %v", ip, err)
		}
		_, port, _ = net.SplitHostPort(ln.Addr().String())
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/_kigumi/health":
				fmt.Fprintf(w, `{"status":"ok","replica":{"id":"id%d","name":"r%d"}}`, i, i)
			case i == 2:
				w.WriteHeader(http.StatusInternalServerError)
			default:
				text(fmt.Sprintf("many_x{replica=\"own\"} %d\n", i))(w, r)
			}
		}))
		srv.Listener.Close()
		srv.Listener = ln
		srv.Start()
		t.Cleanup(srv.Close)
		addrs = append(addrs, netip.MustParseAddr(ip))
	}
	c, _ := plugin.NewURLClient("many", "http://many.example:"+port, "t")
	c.SetLookup(func(context.Context, string) ([]netip.Addr, error) { return addrs, nil })
	if p := c.Probe(t.Context()); !p.Ready {
		t.Fatal(p.Err)
	}
	reg.Add(&registry.Entry{Name: "many", Mount: "/many", Client: c, Manifest: testManifest(true)})
	reg.SetHealth("many", true, nil)
	for _, first := range []bool{true, false} {
		ch := make(chan prometheus.Metric, 100)
		newPluginMetrics(reg, slog.New(slog.DiscardHandler), nil, func() bool { return first }).Collect(ch)
		close(ch)
		var got []string
		for m := range ch {
			var d dto.Metric
			if m.Write(&d); !strings.Contains(m.Desc().String(), `"many_x"`) {
				continue
			}
			var ls []string
			for _, l := range d.Label {
				ls = append(ls, l.GetName()+"="+l.GetValue())
			}
			slices.Sort(ls)
			got = append(got, strings.Join(ls, ","))
		}
		slices.Sort(got)
		want := []string{"exported_replica=own,plugin=many,replica=r0", "exported_replica=own,plugin=many,replica=r1"}
		if !first {
			want = nil
		}
		if !slices.Equal(got, want) {
			t.Errorf("first %v: %q", first, got)
		}
	}
}
