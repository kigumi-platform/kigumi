package tracing

import (
	"strconv"
	"strings"

	"kigumi.sadman.xyz/kigumi/internal/config"
)

// passedEnv are the exporter and span batching settings of core's
// environment a managed plugin gets as they are: none is a credential.
// OTEL_EXPORTER_OTLP_HEADERS and the client certificate and key stay with
// core; a plugin that needs them gets them from plugins[].env.
var passedEnv = []string{
	"OTEL_EXPORTER_OTLP_CERTIFICATE", "OTEL_EXPORTER_OTLP_TRACES_CERTIFICATE",
	"OTEL_EXPORTER_OTLP_COMPRESSION", "OTEL_EXPORTER_OTLP_TRACES_COMPRESSION",
	"OTEL_EXPORTER_OTLP_TIMEOUT", "OTEL_EXPORTER_OTLP_TRACES_TIMEOUT",
	"OTEL_BSP_SCHEDULE_DELAY", "OTEL_BSP_EXPORT_TIMEOUT", "OTEL_BSP_MAX_QUEUE_SIZE", "OTEL_BSP_MAX_EXPORT_BATCH_SIZE",
}

// PluginEnv is the OpenTelemetry environment of the managed plugin named
// name, so its own spans go where core's do: the same collector over
// OTLP/HTTP, as service name, in core's resource (deployment.environment
// and the like, not core's service.*), sampled as core samples, following
// core's choice for a trace core started. Nil when tracing is off. The
// plugin's plugins[].env overrides any of it.
func PluginEnv(cfg config.Tracing, getenv func(string) string, name string) map[string]string {
	if !Enabled(cfg, getenv) {
		return nil
	}
	env := map[string]string{
		"OTEL_SERVICE_NAME":           name,
		"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf",
		"OTEL_TRACES_EXPORTER":        "otlp",
		"OTEL_PROPAGATORS":            "tracecontext", // no baggage, as core passes none on
		"OTEL_TRACES_SAMPLER":         "parentbased_traceidratio",
		"OTEL_TRACES_SAMPLER_ARG":     strconv.FormatFloat(cfg.Ratio(), 'g', -1, 64),
	}
	switch {
	case cfg.Endpoint != "":
		env["OTEL_EXPORTER_OTLP_ENDPOINT"] = strings.TrimRight(cfg.Endpoint, "/")
	case getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != "":
		env["OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"] = getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")
	default:
		env["OTEL_EXPORTER_OTLP_ENDPOINT"] = getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	}
	for _, k := range passedEnv {
		if v := getenv(k); v != "" {
			env[k] = v
		}
	}
	env["OTEL_RESOURCE_ATTRIBUTES"] = strings.Join(PluginAttributes(getenv, name), ",")
	return env
}

// PluginAttributes are the resource attributes of the plugin named name, as
// key=value: kigumi's namespace, the plugin, and core's own from
// OTEL_RESOURCE_ATTRIBUTES (deployment.environment and the like) but not
// core's service.*, as the plugin is its own service.
func PluginAttributes(getenv func(string) string, name string) []string {
	attrs := []string{"service.namespace=kigumi", "kigumi.plugin=" + name}
	for kv := range strings.SplitSeq(getenv("OTEL_RESOURCE_ATTRIBUTES"), ",") {
		k, _, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok || strings.HasPrefix(k, "service.") || k == "kigumi.plugin" {
			continue
		}
		attrs = append(attrs, strings.TrimSpace(kv))
	}
	return attrs
}
