// Package metrics is who may serve which metric names through core's
// /_kigumi/metrics. Core serves kigumi_. Each plugin serves names starting
// with its prefix, its manifest's telemetry.metrics.prefix or else its
// configured name with - as _, and _: workflow-dagu's are workflow_dagu_.... Every plugin may also
// serve the shared families, named the same in every plugin so one query
// covers them all by core's plugin label: the Go SDK's packages' and those
// of contracts such as workflow.v1. Core drops any other name a plugin
// serves, and plugintest fails a plugin's tests on one.
//
// A family is added here, with the contract or SDK package that defines
// it; a plugin never needs to.
package metrics

import (
	"fmt"
	"regexp"
	"strings"
)

// Shared are the families every plugin may serve, as name prefixes, and
// what defines each.
var Shared = []Family{
	{"controller_", "the Go SDK's controller: reconciles"},
	{"http_client_", "the Go SDK's HTTP client: calls the plugin makes (OpenTelemetry's http.client)"},
	{"informer_", "the Go SDK's informer: lists and watches of core's events"},
	{"notify_channel_", "notify-channel.v1: deliveries of a notification channel"},
	{"store_", "the Go SDK's store: the plugin's database"},
	{"tracing_", "the Go SDK's tracing: spans exported"},
	{"workflow_run_", "workflow.v1: how long runs take"},
	{"workflow_runs_", "workflow.v1: runs started, finished and active"},
	{"workqueue_", "the Go SDK's controller: its work queue"},
}

// Reserved are the families no plugin may serve: core's own, those of the
// Go runtime and process core reports of itself, and the Prometheus
// client's and scraper's.
var Reserved = []Family{
	{"kigumi_", "core's"},
	{"go_", "the Go runtime's, which core reports of itself"},
	{"process_", "the process's, which core reports of itself"},
	{"promhttp_", "the Prometheus client's"},
	{"scrape_", "the Prometheus scraper's"},
}

// Family is the names starting Prefix, and what defines them.
type Family struct {
	Prefix string
	What   string
}

// The reasons a name is not a plugin's to serve.
const (
	NotReserved = "reserved" // in a Reserved family
	NotOwn      = "foreign"  // neither the plugin's prefix nor Shared
)

var prefixRE = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)

// Prefix is the metrics prefix, without its trailing _, of a plugin
// configured as name whose manifest's telemetry.metrics.prefix is
// declared.
func Prefix(name, declared string) string {
	if declared != "" {
		return declared
	}
	return strings.ReplaceAll(name, "-", "_")
}

// CheckPrefix says why a plugin cannot have prefix p: it is not lower-case
// words joined by _, or the plugin's names could be a shared or reserved
// family's, as workflow's workflow_runs_started_total or http's
// http_client_....
func CheckPrefix(p string) error {
	if !prefixRE.MatchString(p) {
		return fmt.Errorf("metrics prefix %q is not lower-case words joined by _", p)
	}
	own := p + "_"
	for _, fs := range [][]Family{Reserved, Shared} {
		for _, f := range fs {
			if strings.HasPrefix(own, f.Prefix) || strings.HasPrefix(f.Prefix, own) {
				return fmt.Errorf("metrics prefix %q could name %s metrics (%s*)", p, f.What, f.Prefix)
			}
		}
	}
	return nil
}

// Allowed says whether a plugin with prefix p may serve the metric name,
// and if not, why: NotReserved or NotOwn. A prefix CheckPrefix refuses
// serves only the shared families.
func Allowed(p, name string) (ok bool, why string) {
	if _, ok := familyOf(Reserved, name); ok {
		return false, NotReserved
	}
	if _, ok := familyOf(Shared, name); ok {
		return true, ""
	}
	if CheckPrefix(p) == nil && strings.HasPrefix(name, p+"_") {
		return true, ""
	}
	return false, NotOwn
}

func familyOf(fs []Family, name string) (Family, bool) {
	for _, f := range fs {
		if strings.HasPrefix(name, f.Prefix) {
			return f, true
		}
	}
	return Family{}, false
}
