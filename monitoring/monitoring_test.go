package monitoring

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/prometheus/promql/promqltest"
)

// operations is a page of docs/operations: metrics.md, whose tables core's
// own test ties to core's code, or alerts.md, whose headings are the
// runbooks.
func operations(t *testing.T, page string) string {
	t.Helper()
	b, err := os.ReadFile("../docs/operations/" + page)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestQueriesParse: every rule's expression and every dashboard query is
// PromQL.
func TestQueriesParse(t *testing.T) {
	qs, err := Queries()
	if err != nil {
		t.Fatal(err)
	}
	if len(qs) < 50 {
		t.Fatalf("only %d queries", len(qs))
	}
	if _, err := Reads(); err != nil {
		t.Fatal(err)
	}
	// Prometheus 3 stores a classic histogram's le as a float, "1.0",
	// where Prometheus 2 kept what the target served, "1": le="1" reads
	// nothing on one of them.
	for _, q := range qs {
		if strings.Contains(q.Expr, `le="`) {
			t.Errorf("%s: an le matcher, not le=~\"N(\\\\.0)?\", reads nothing on Prometheus 3 or 2: %s", q.Where, q.Expr)
		}
	}
}

// TestRecordedValues evaluates every recording rule with Prometheus's own
// engine, on three days of traffic as each Prometheus stores it: on
// "prom3" no errors and le="1.0", on "prom2" one answer in ten an error
// or slow and le="1". Each ratio is there, 0 with no errors rather than
// missing, so a dashboard reads 0 and a budget is whole.
func TestRecordedValues(t *testing.T) {
	rules, err := Rules()
	if err != nil {
		t.Fatal(err)
	}
	var script strings.Builder
	script.WriteString("load 1m\n")
	for _, s := range []struct{ job, le, errors string }{{"prom3", "1.0", ""}, {"prom2", "1", `  kigumi_http_requests_total{job="prom2",code="500"} 0+1x5000
  kigumi_requests_total{job="prom2",plugin="catalog",code="502"} 0+1x5000
`}} {
		fast := "0+10x5000"
		if s.errors != "" {
			fast = "0+9x5000"
		}
		fmt.Fprintf(&script, `  kigumi_http_requests_total{job=%[1]q,code="200"} 0+9x5000
  kigumi_http_request_duration_seconds_bucket{job=%[1]q,le=%[2]q} %[3]s
  kigumi_http_request_duration_seconds_count{job=%[1]q} 0+10x5000
  kigumi_requests_total{job=%[1]q,plugin="catalog",code="200"} 0+9x5000
  kigumi_request_duration_seconds_bucket{job=%[1]q,plugin="catalog",le=%[2]q} %[3]s
  kigumi_request_duration_seconds_count{job=%[1]q,plugin="catalog"} 0+10x5000
  kigumi_browser_web_vital_seconds_bucket{job=%[1]q,plugin="catalog",vital="LCP",le="2.5"} %[3]s
  kigumi_browser_web_vital_seconds_count{job=%[1]q,plugin="catalog",vital="LCP"} 0+10x5000
%[4]s`, s.job, s.le, fast, s.errors)
		if s.errors == "" {
			// No errors: the 2xx alone make the 10 a step the others have.
			fmt.Fprintf(&script, "  kigumi_http_requests_total{job=%[1]q,code=\"204\"} 0+1x5000\n  kigumi_requests_total{job=%[1]q,plugin=\"catalog\",code=\"204\"} 0+1x5000\n", s.job)
		}
	}
	n := 0
	for _, r := range rules {
		if r.Record == "" {
			continue
		}
		n++
		plugin := ""
		if strings.HasPrefix(r.Record, "plugin:") {
			plugin = `,plugin="catalog"`
		}
		fmt.Fprintf(&script, "\n# %s\neval instant at 3d %s\n  {job=\"prom2\"%s} 0.1\n  {job=\"prom3\"%s} 0\n",
			r.Record, strings.Join(strings.Fields(r.Expr), " "), plugin, plugin)
	}
	if n == 0 {
		t.Fatal("no recording rules")
	}
	promqltest.RunTest(t, script.String(), promqltest.NewTestEngine(t, false, 0, promqltest.DefaultMaxSamplesPerQuery))
}

// TestCoreMetrics: what the rules and dashboard read of core's is a
// metric core has; the plugins' are checked in the plugins' repository,
// and every metric there by a running kigumi.
func TestCoreMetrics(t *testing.T) {
	core := map[string]bool{}
	for _, m := range regexp.MustCompile("(?m)^\\| `(kigumi_[a-z_]+)` \\|").FindAllStringSubmatch(operations(t, "metrics.md"), -1) {
		core[m[1]] = true
	}
	reads, err := Reads()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range reads {
		switch n := r.Metric; {
		case strings.HasPrefix(n, "kigumi_"):
			if !core[n] && !core[Base(n)] {
				t.Errorf("%s reads %s, which core does not have", r.Where, n)
			}
		case n == "":
			t.Errorf("%s reads a series by labels alone", r.Where)
		}
	}
}

// TestRecordedRead: each recording rule is read by an alert or the
// dashboard, and each recorded series read is recorded.
func TestRecordedRead(t *testing.T) {
	rules, err := Rules()
	if err != nil {
		t.Fatal(err)
	}
	qs, _ := Queries()
	read := map[string]bool{}
	for _, q := range qs {
		ss, _ := Selectors(q.Expr)
		for _, s := range ss {
			read[s.Metric] = true
		}
	}
	recorded := map[string]bool{}
	for _, r := range rules {
		if r.Record == "" {
			continue
		}
		recorded[r.Record] = true
		if !read[r.Record] {
			t.Errorf("%s is recorded but nothing reads it", r.Record)
		}
		if !regexp.MustCompile(`^(job|plugin):[a-z_]+:[a-z0-9_]+$`).MatchString(r.Record) {
			t.Errorf("%s is not named level:metric:operations", r.Record)
		}
	}
	for n := range read {
		if strings.Contains(n, ":") && !recorded[n] {
			t.Errorf("%s is read but no rule records it", n)
		}
	}
}

// TestAlerts: each alert routes by severity, says what is wrong, and has
// its runbook in docs/operations/alerts.md, which has none for an alert
// that is not here, gives its severities and links it from its index.
// burnWindows finds the windows of the SLO ratios an alert reads.
var burnWindows = regexp.MustCompile(`:ratio_rate(\d+[mhd])\b`)

func TestAlerts(t *testing.T) {
	rules, err := Rules()
	if err != nil {
		t.Fatal(err)
	}
	doc := operations(t, "alerts.md")
	headings := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^### (Kigumi[A-Za-z]+)$`).FindAllStringSubmatch(doc, -1) {
		headings[m[1]] = true
	}
	index, _, _ := strings.Cut(doc, "\n### ")
	documented := map[string]string{}
	for _, m := range regexp.MustCompile(`(?m)^### (Kigumi[A-Za-z]+)\n\n\*\*Severity:\*\* (.+)$`).FindAllStringSubmatch(doc, -1) {
		documented[m[1]] = m[2]
	}
	severities := map[string][]string{}
	alerts := map[string]bool{}
	seen := map[string]bool{}
	for _, r := range rules {
		if r.Alert == "" {
			continue
		}
		alerts[r.Alert] = true
		// As promtool's lint: two alerts alike in name and labels are one
		// to Alertmanager, and to whoever is paged.
		key := r.Alert + fmt.Sprint(r.Labels)
		if seen[key] {
			t.Errorf("%s: another alert has its name and labels %v", r.Alert, r.Labels)
		}
		seen[key] = true
		// A burn-rate tier says which windows it reads.
		if w := burnWindows.FindAllStringSubmatch(r.Expr, -1); len(w) > 0 {
			if len(w) != 2 || r.Labels["long_window"] != w[0][1] || r.Labels["short_window"] != w[1][1] {
				t.Errorf("%s: labels long_window %q, short_window %q; its expr reads %v", r.Alert, r.Labels["long_window"], r.Labels["short_window"], w)
			}
		}
		if s := r.Labels["severity"]; s != "page" && s != "ticket" {
			t.Errorf("%s: severity %q, want page or ticket", r.Alert, s)
		}
		if s := r.Labels["severity"]; !slices.Contains(severities[r.Alert], s) {
			severities[r.Alert] = append(severities[r.Alert], s)
		}
		if r.Annotations["summary"] == "" {
			t.Errorf("%s has no summary", r.Alert)
		}
		if want := "operations/alerts.md#" + strings.ToLower(r.Alert); r.Annotations["runbook"] != want {
			t.Errorf("%s: runbook %q, want %q", r.Alert, r.Annotations["runbook"], want)
		}
		if !headings[r.Alert] {
			t.Errorf("docs/operations/alerts.md has no ### %s, its runbook", r.Alert)
		}
		if !regexp.MustCompile(`^Kigumi[A-Z][A-Za-z]+$`).MatchString(r.Alert) {
			t.Errorf("%s is not named Kigumi<What>", r.Alert)
		}
	}
	for h := range headings {
		if !alerts[h] {
			t.Errorf("docs/operations/alerts.md has a runbook for %s, which no rule alerts", h)
		}
		if !strings.Contains(index, "["+h+"](#"+strings.ToLower(h)+")") {
			t.Errorf("docs/operations/alerts.md does not link %s from its index", h)
		}
	}
	for a, s := range severities {
		slices.Sort(s) // page before ticket
		if want := strings.Join(s, " and "); documented[a] != want {
			t.Errorf("docs/operations/alerts.md gives %s the severity %q, want %q", a, documented[a], want)
		}
	}
}

// TestDashboard: the dashboard imports into any Grafana: its Prometheus is
// a variable, never a uid of one Grafana's, and its panels are laid out.
func TestDashboard(t *testing.T) {
	d, err := ReadDashboard()
	if err != nil {
		t.Fatal(err)
	}
	if d.UID != "kigumi-overview" || d.Title == "" {
		t.Errorf("uid %q, title %q", d.UID, d.Title)
	}
	var vars []string
	for _, v := range d.Templating.List {
		vars = append(vars, v.Name)
	}
	if !slices.Contains(vars, "datasource") {
		t.Errorf("no datasource variable: %v", vars)
	}
	ids := map[int]bool{}
	for _, p := range d.Panels {
		if ids[p.ID] {
			t.Errorf("panel id %d twice", p.ID)
		}
		ids[p.ID] = true
		if p.GridPos == nil || p.GridPos.W == 0 || p.GridPos.X+p.GridPos.W > 24 {
			t.Errorf("panel %d (%s): gridPos %+v", p.ID, p.Title, p.GridPos)
		}
		if p.Type == "row" {
			continue
		}
		if p.Datasource == nil || p.Datasource.UID != "${datasource}" {
			t.Errorf("panel %d (%s) does not use ${datasource}", p.ID, p.Title)
		}
		if len(p.Targets) == 0 {
			t.Errorf("panel %d (%s) has no queries", p.ID, p.Title)
		}
		for _, tg := range p.Targets {
			if tg.Datasource.UID != "${datasource}" {
				t.Errorf("panel %d (%s): a query does not use ${datasource}", p.ID, p.Title)
			}
		}
	}
}

var update = flag.Bool("update", false, "rewrite reads.json from the rules and the dashboard")

// TestReadsFile: reads.json is what the rules and the dashboard read, so
// the plugins' repository and smoke check it with no PromQL parser of
// their own. go test -run ReadsFile -update rewrites it.
func TestReadsFile(t *testing.T) {
	reads, err := Reads()
	if err != nil {
		t.Fatal(err)
	}
	want, err := ReadsJSON(reads)
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		if err := os.WriteFile("reads.json", want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile("reads.json")
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("reads.json is not what the rules and dashboard read (%v): go test -run ReadsFile -update", err)
	}
}

// TestExternal: each external metric is one the dashboard reads, and
// docs/operations/metrics.md says where it comes from.
func TestExternal(t *testing.T) {
	reads, err := Reads()
	if err != nil {
		t.Fatal(err)
	}
	read := map[string]bool{}
	for _, r := range reads {
		read[r.Metric] = true
	}
	doc := operations(t, "metrics.md")
	for m, source := range External {
		if !read[m] {
			t.Errorf("External lists %s, which nothing reads", m)
		}
		if !strings.Contains(doc, "`"+m+"`") || !strings.Contains(strings.ToLower(doc), source) {
			t.Errorf("docs/operations/metrics.md does not name %s and %s, its source", m, source)
		}
	}
}

// TestResources evaluates the dashboard's CPU and memory panels with
// Prometheus's own engine: core's figure for a plugin it runs, cAdvisor's
// for one in the namespace given, summed over its replicas; never a pod's
// own total, a pause container or another namespace's container.
func TestResources(t *testing.T) {
	d, err := ReadDashboard()
	if err != nil {
		t.Fatal(err)
	}
	exprs := map[string]string{}
	for _, p := range d.Panels {
		if p.Title == "CPU" || p.Title == "Memory" {
			e := strings.Join(strings.Fields(p.Targets[0].Expr), " ")
			e = strings.NewReplacer(`$plugin`, `.*`, `$k8s_namespace`, `kigumi`, `$__rate_interval`, `5m`).Replace(e)
			exprs[p.Title] = e
		}
	}
	if len(exprs) != 2 {
		t.Fatalf("panels: %v", exprs)
	}
	script := `load 1m
  kigumi_plugin_resident_memory_bytes{plugin="catalog"} 100x10
  kigumi_plugin_cpu_seconds_total{plugin="catalog"} 0+60x10
  container_memory_working_set_bytes{namespace="kigumi",pod="docs-a",container="docs"} 30x10
  container_memory_working_set_bytes{namespace="kigumi",pod="docs-b",container="docs"} 20x10
  container_memory_working_set_bytes{namespace="kigumi",pod="docs-a",container=""} 999x10
  container_memory_working_set_bytes{namespace="kigumi",pod="docs-a",container="POD"} 999x10
  container_memory_working_set_bytes{namespace="other",pod="x",container="docs"} 999x10
  container_memory_working_set_bytes{namespace="kigumi",pod="catalog-a",container="catalog"} 999x10
  container_cpu_usage_seconds_total{namespace="kigumi",pod="docs-a",container="docs"} 0+30x10
  container_cpu_usage_seconds_total{namespace="kigumi",pod="docs-b",container="docs"} 0+30x10
  container_cpu_usage_seconds_total{namespace="kigumi",pod="docs-a",container=""} 0+999x10
  container_cpu_usage_seconds_total{namespace="other",pod="x",container="docs"} 0+999x10

eval instant at 10m ` + exprs["Memory"] + `
  {plugin="catalog"} 100
  {plugin="docs"} 50

eval instant at 10m ` + exprs["CPU"] + `
  {plugin="catalog"} 1
  {plugin="docs"} 1
`
	promqltest.RunTest(t, script, promqltest.NewTestEngine(t, false, 0, promqltest.DefaultMaxSamplesPerQuery))
}

// TestRestartingLeavesOutAsked: KigumiPluginRestarting fires for a plugin
// that keeps crashing or hanging, never for restarts someone asked for, as
// while developing a plugin.
func TestRestartingLeavesOutAsked(t *testing.T) {
	rules, err := Rules()
	if err != nil {
		t.Fatal(err)
	}
	expr := ""
	for _, r := range rules {
		if r.Alert == "KigumiPluginRestarting" {
			expr = r.Expr
		}
	}
	if expr == "" {
		t.Fatal("no KigumiPluginRestarting")
	}
	script := `load 1m
  kigumi_plugin_restarts_total{plugin="catalog",reason="Requested"} 0+1x15
  kigumi_plugin_restarts_total{plugin="docs",reason="Exited"} 0+1x15

eval instant at 15m ` + strings.Join(strings.Fields(expr), " ") + `
  {plugin="docs",reason="Exited"} 15
`
	promqltest.RunTest(t, script, promqltest.NewTestEngine(t, false, 0, promqltest.DefaultMaxSamplesPerQuery))
}
