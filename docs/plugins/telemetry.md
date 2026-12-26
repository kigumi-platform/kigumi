# Metrics and traces

For logs, see [Running a plugin](running.md#logs).

## Metrics

Declare that you have metrics, and serve them at `GET /_kigumi/metrics` in Prometheus's text format:

```yaml
telemetry:
  metrics:
    prefix: hello
```

Core collects them each time its own `/_kigumi/metrics` is read, and adds a `plugin` label. Prometheus has only core to scrape. Users never reach your endpoint.

- **Be quick.** Core waits at most 2 seconds. Answer with what you have already counted; don't start counting then.
- **A slow or failing plugin** is left out of that answer, and counted.
- **A `plugin` label of your own** becomes `exported_plugin`.

### Name them

Use `<prefix>_<what>_<unit>`, such as `workflows_gate_answers_total`. The prefix is your plugin's name, with `_` for `-`. Set `prefix` when the plugin can run under other names, so that its metrics keep theirs.

Some names are taken:

- **Shared,** the same in every plugin: `controller_`, `http_client_`, `informer_`, `notify_channel_`, `store_`, `tracing_`, `workflow_run_`, `workflow_runs_` and `workqueue_`. They come from the Go SDK and the contracts. Serve them only as those describe.
- **Reserved:** `kigumi_`, `go_`, `process_`, `promhttp_` and `scrape_`.

Core refuses a prefix that could be one of these, such as `workflow`.

### What core drops

Core drops a metric rather than let it damage the rest, and counts it in `kigumi_plugin_scrape_dropped_total`:

- a reserved name (`reserved`)
- a name that is neither yours nor shared (`foreign`)
- a name another plugin already serves as a different type
- a series that appears twice, or has a bad label
- everything past 2,000 series for one plugin; a histogram counts once

So keep labels to a small set of values, such as a reason or a kind. Never use a user, an entity or a run.

List every metric in your README. Go plugins use the SDK's `metrics` package, which does all of this. [Operations](../operations/metrics.md) lists core's own.

### Link a metric to a trace

Observe a histogram with the `trace_id` as an exemplar, and a slow bucket on a dashboard leads to its trace.

The text format can't carry exemplars, so core first asks for Prometheus's delimited protobuf:

```http
Accept: application/vnd.google.protobuf; proto=io.prometheus.client.MetricFamily; encoding=delimited
```

Prometheus's client libraries answer this by themselves. If yours doesn't, answer in the text format.

## Traces

With tracing on (`telemetry.tracing` in kigumi.yml), one trace follows a request through every plugin it touches. You need to do only one thing: send the `traceparent` you received with the calls you make to core for that request.

Also put its trace id on your log lines as `trace_id`. Core trusts the trace context a plugin sends, never a browser's.

### Send your own spans

Any OpenTelemetry SDK works. Core sets the standard variables for a managed plugin while [tracing is on](../operations/telemetry.md#plugins-own-spans):

- `OTEL_EXPORTER_OTLP_ENDPOINT` or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`, for OTLP over HTTP. With neither, send nothing.
- `OTEL_SERVICE_NAME`, your plugin's name.
- `OTEL_RESOURCE_ATTRIBUTES`.
- `OTEL_TRACES_SAMPLER`. It follows core's choice for a trace core started.

For each request:

1. Continue core's `traceparent` with a server span, named `<method> <route>` as in [`X-Kigumi-Route`](requests.md#name-the-route).
2. Send your own span's `traceparent` with the calls you make.

Never put a query, a token or a person's details on a span.

### In Go

The SDK does the work:

- **`tracing.Setup`** in `main` sends spans. Call the function it returns when the plugin stops, so that the last spans go out.
- **`logs.Middleware`** puts `request_id`, `trace_id` and `span_id` on the log lines of a request.
- **`logs.Transport`,** after `logs.Propagate(KIGUMI_CORE)`, sends the ids on with calls to core, and nowhere else.
- **`events.Publisher.PublishContext`** puts the trace on an event, and its watchers continue it. They read it with `Received.Context`, or pass it on with `controller.EnqueueTraced`.
