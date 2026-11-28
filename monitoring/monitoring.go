// Package monitoring is kigumi's Prometheus rules and Grafana dashboard,
// and reads the queries in them, so tests can check each against the
// metrics core and the plugins serve: core's in this repository, the
// plugins' in theirs, and both against a running kigumi.
package monitoring

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/prometheus/prometheus/promql/parser"
	"gopkg.in/yaml.v3"
)

//go:embed prometheus/kigumi-rules.yml grafana/kigumi.json
var files embed.FS

// The files, as published under monitoring/.
const (
	RulesFile     = "prometheus/kigumi-rules.yml"
	DashboardFile = "grafana/kigumi.json"
)

// Rule is an alerting or recording rule.
type Rule struct {
	Group       string
	Alert       string            `yaml:"alert"`
	Record      string            `yaml:"record"`
	Expr        string            `yaml:"expr"`
	For         string            `yaml:"for"`
	Labels      map[string]string `yaml:"labels"`
	Annotations map[string]string `yaml:"annotations"`
}

// Rules are the rules of RulesFile, in order.
func Rules() ([]Rule, error) {
	b, err := files.ReadFile(RulesFile)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Groups []struct {
			Name  string `yaml:"name"`
			Rules []Rule `yaml:"rules"`
		} `yaml:"groups"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("%s: %w", RulesFile, err)
	}
	var out []Rule
	for _, g := range doc.Groups {
		for _, r := range g.Rules {
			r.Group = g.Name
			out = append(out, r)
		}
	}
	return out, nil
}

// Panel is a dashboard panel with the queries it draws.
type Panel struct {
	ID      int    `json:"id"`
	Title   string `json:"title"`
	Type    string `json:"type"`
	Targets []struct {
		Expr       string `json:"expr"`
		Datasource struct {
			UID string `json:"uid"`
		} `json:"datasource"`
	} `json:"targets"`
	GridPos *struct {
		H, W, X, Y int
	} `json:"gridPos"`
	Datasource *struct {
		UID string `json:"uid"`
	} `json:"datasource"`
}

// Dashboard is the parts of DashboardFile the tests read.
type Dashboard struct {
	UID        string  `json:"uid"`
	Title      string  `json:"title"`
	Panels     []Panel `json:"panels"`
	Templating struct {
		List []struct {
			Name  string `json:"name"`
			Type  string `json:"type"`
			Query any    `json:"query"`
		} `json:"list"`
	} `json:"templating"`
}

// ReadDashboard reads DashboardFile.
func ReadDashboard() (*Dashboard, error) {
	b, err := files.ReadFile(DashboardFile)
	if err != nil {
		return nil, err
	}
	var d Dashboard
	if err := json.Unmarshal(b, &d); err != nil {
		return nil, fmt.Errorf("%s: %w", DashboardFile, err)
	}
	return &d, nil
}

// Query is a PromQL expression and where it is.
type Query struct {
	Where string // such as "rule KigumiPluginDown" or "panel 3 (Requests)"
	Expr  string // with Grafana's variables put in, so it parses
}

// Queries are every rule's expression and every dashboard query.
func Queries() ([]Query, error) {
	rules, err := Rules()
	if err != nil {
		return nil, err
	}
	var out []Query
	for _, r := range rules {
		name := r.Alert
		if name == "" {
			name = r.Record
		}
		out = append(out, Query{Where: "rule " + name, Expr: r.Expr})
	}
	d, err := ReadDashboard()
	if err != nil {
		return nil, err
	}
	for _, p := range d.Panels {
		for i, t := range p.Targets {
			if t.Expr != "" {
				out = append(out, Query{Where: fmt.Sprintf("panel %d (%s) target %d", p.ID, p.Title, i), Expr: withVariables(t.Expr)})
			}
		}
	}
	for _, v := range d.Templating.List {
		q, _ := v.Query.(map[string]any)
		s, _ := q["query"].(string)
		if m := labelValues.FindStringSubmatch(s); m != nil {
			out = append(out, Query{Where: "variable " + v.Name, Expr: withVariables(m[1])})
		}
	}
	return out, nil
}

var (
	labelValues = regexp.MustCompile(`^label_values\((.+),\s*[a-z_]+\)$`)
	rangeVar    = regexp.MustCompile(`\[\$\{?__[a-z_]+\}?\]`)
	anyVar      = regexp.MustCompile(`\$\{?[A-Za-z_][A-Za-z0-9_]*(?::[a-z]+)?\}?`)
)

// withVariables puts values in for Grafana's variables: a range such as
// [$__rate_interval] becomes [5m], any other variable x.
func withVariables(expr string) string {
	return anyVar.ReplaceAllString(rangeVar.ReplaceAllString(expr, "[5m]"), "x")
}

// Selector is a metric a query reads, with the labels it matches on.
type Selector struct {
	Metric string
	Labels []string
}

// Selectors are the metrics expr reads.
func Selectors(expr string) ([]Selector, error) {
	e, err := parser.NewParser(parser.Options{}).ParseExpr(expr)
	if err != nil {
		return nil, err
	}
	var out []Selector
	parser.Inspect(e, func(n parser.Node, _ []parser.Node) error {
		vs, ok := n.(*parser.VectorSelector)
		if !ok {
			return nil
		}
		s := Selector{Metric: vs.Name}
		for _, m := range vs.LabelMatchers {
			if m.Name != "__name__" {
				s.Labels = append(s.Labels, m.Name)
			}
		}
		sort.Strings(s.Labels)
		out = append(out, s)
		return nil
	})
	return out, nil
}

// Read is one metric read by the rules or the dashboard, and where.
type Read struct {
	Selector
	Where    string
	External string // what serves the metric when neither kigumi nor a plugin does, such as cadvisor
}

// External are the metrics the dashboard reads that neither kigumi nor a
// plugin serves, by what does: cAdvisor's, which the kubelet serves, for
// the CPU and memory of plugins core does not run. Exact names, so that a
// plugin whose prefix is container cannot pass for one.
var External = map[string]string{
	"container_cpu_usage_seconds_total":  "cadvisor",
	"container_memory_working_set_bytes": "cadvisor",
}

// Reads are every metric the rules and the dashboard read, besides the
// rules' own recorded series; err on a query that does not parse.
func Reads() ([]Read, error) {
	qs, err := Queries()
	if err != nil {
		return nil, err
	}
	rules, _ := Rules()
	recorded := map[string]bool{}
	for _, r := range rules {
		if r.Record != "" {
			recorded[r.Record] = true
		}
	}
	var out []Read
	for _, q := range qs {
		ss, err := Selectors(q.Expr)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", q.Where, err)
		}
		for _, s := range ss {
			if !recorded[s.Metric] {
				out = append(out, Read{s, q.Where, External[s.Metric]})
			}
		}
	}
	return out, nil
}

// Base is the metric a histogram's or summary's series belongs to:
// x for x_bucket, x_count and x_sum, else name.
func Base(name string) string {
	if m := histogramSeries.FindStringSubmatch(name); m != nil {
		return m[1]
	}
	return name
}

var histogramSeries = regexp.MustCompile(`^(.+)_(bucket|count|sum)$`)

// ReadsJSON is reads as reads.json keeps them: each metric and the labels
// it is matched on, with where, sorted.
func ReadsJSON(reads []Read) ([]byte, error) {
	type entry struct {
		Metric   string   `json:"metric"`
		Labels   []string `json:"labels"`
		External string   `json:"external,omitempty"`
		Where    []string `json:"where"`
	}
	byKey := map[string]*entry{}
	for _, r := range reads {
		key := r.Metric + "{" + strings.Join(r.Labels, ",") + "}"
		e := byKey[key]
		if e == nil {
			e = &entry{Metric: r.Metric, Labels: append([]string{}, r.Labels...), External: r.External}
			byKey[key] = e
		}
		if !slices.Contains(e.Where, r.Where) {
			e.Where = append(e.Where, r.Where)
		}
	}
	keys := slices.Sorted(maps.Keys(byKey))
	out := make([]*entry, 0, len(keys))
	for _, k := range keys {
		out = append(out, byKey[k])
	}
	b, err := json.MarshalIndent(out, "", "  ")
	return append(b, '\n'), err
}
