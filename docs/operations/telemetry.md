# Telemetry

Core can send its logs, metrics and traces to an OpenTelemetry collector over OTLP/HTTP, and have the UI's pages report what users see. This page explains what each part sends. [Observability](../observability.md) has a full collector and Grafana setup.

```yaml
telemetry:
  endpoint: http://otel-collector:4318   # turns tracing on; tracing.enabled: false keeps it off
  log:
    otlp: {}                             # every line, to /v1/logs
  metrics:
    otlp: {interval: 30s}                # every metric, to /v1/metrics
  browser: {}                            # what pages measure
```

- **Where it goes:** each signal can have its own `endpoint`. Without one, it uses `telemetry.endpoint`, then the standard `OTEL_EXPORTER_OTLP_*` variables.
- **Credentials, TLS and compression** come from the `OTEL_EXPORTER_OTLP_*` variables, such as `OTEL_EXPORTER_OTLP_HEADERS`. Never put them in `kigumi.yml`.
- **A slow or absent collector never slows kigumi.** Core drops what it can't send, counts it and logs it.
- **When core stops,** it sends what is left.

## Logs and metrics over OTLP

`telemetry.log.otlp` and `telemetry.metrics.otlp` turn these on. Core doesn't start if one is on and has no endpoint anywhere. Each signal's own variable is `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT` or `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT`.

### Logs

Core sends every line it logs: its own, the access lines and those of the plugins it runs.

- **Services:** a plugin's own lines arrive as its service, with `service.name: <plugin>`, `service.namespace: kigumi` and its version. Its spans do too, so Loki or Elastic group them. Core's lines arrive as `kigumi`, even those about a plugin.
- **Traces:** `trace_id` and `span_id` become the record's trace context, not fields.
- **Batches:** up to 512 lines, every second, from a queue of 2,048.

Lines can be lost on the way to the collector, but stderr and the files have every line. Keep those where you can't lose any. `kigumi_log_records_dropped_total` counts the losses by `reason`:

- **`queue_full`:** lines came too fast, and core dropped the oldest.
- **`export_failed`:** the collector didn't take them. Core logs this once, until it works again.

### Metrics

Core sends what a scrape would serve, plugins' metrics included, every `interval`. Counters stay cumulative, and histograms keep their buckets and exemplars.

Scraping still works, so Prometheus and the collector can both read the metrics while you move. A send that happens during a scrape shares its read of the plugins.

## Tracing

With tracing on, you can follow one request through core and every plugin it touches. Turn it on with `telemetry.endpoint` or [`telemetry.tracing`](../configuration/telemetry.md#tracing).

| Core records | Span name |
|---|---|
| Each request it serves | Its route, such as `GET /_kigumi/me` or `POST /_kigumi/cap/` |
| Each request for a plugin | The plugin and the route it names in `X-Kigumi-Route`, such as `workflows GET /workflows/{namespace}/{name}/gate`. Without one, `GET /` |
| Each call to a plugin while serving a request | A client span under it, such as asking the auth plugin who the caller is |

- **Not traced:** calls core makes for itself, such as health checks, and requests to `/_kigumi/health` and `/_kigumi/metrics`.
- **On a span:** `kigumi.plugin`, `kigumi.route` and `kigumi.request_id`. Capability calls also have `kigumi.capability` and `kigumi.caller`.
- **Never on a span:** anything about the user, or the query of a URL, which may hold codes and tokens.
- **On log lines:** `trace_id` and `span_id`, for lines core writes while serving a request.
- **On graphs:** latency histograms link to the trace of a sampled request, as an exemplar. Prometheus gets these when it asks for the OpenMetrics format.

### Keep fewer traces

`telemetry.tracing.sampleRatio` is the share of new traces to keep. When a plugin started the trace, its choice counts.

### Which traces core continues

Core tells each plugin its span in `traceparent`. The plugin sends it on with its own calls, so the trace goes on through core to the next plugin.

Core continues a trace only from plugins, and from the UI's own pages with [browser telemetry](#browser-telemetry) on. It links to anyone else's `traceparent` instead. Outsiders therefore can't choose core's trace ids, or which traces are kept.

- Behind a gateway that traces, set `telemetry.tracing.trustIncoming`.
- Core drops a caller's `tracestate`, and never passes on `baggage`.
- With tracing off, core still passes on a plugin's trace context, and puts its `trace_id` and `span_id` on the log lines. It ignores everyone else's.

### When the collector doesn't answer

The spans are lost. Core counts them in `kigumi_tracing_spans_failed_total`, and logs `cannot send spans to the collector` at most once a minute. Requests don't wait.

## Plugins' own spans

A plugin core runs sends its own spans straight to the same collector, as a service with its own name. One trace then shows core, each plugin and the calls between them.

While tracing is on, core sets these variables for each plugin it runs. A plugin never gets core's own `OTEL_*` variables in any other way.

| Variable | Value |
|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `telemetry.tracing.endpoint`, else `telemetry.endpoint`, else core's own variable |
| `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | Core's own, when neither setting is there |
| `OTEL_EXPORTER_OTLP_PROTOCOL` | `http/protobuf` |
| `OTEL_TRACES_EXPORTER` | `otlp` |
| `OTEL_SERVICE_NAME` | The plugin's name |
| `OTEL_RESOURCE_ATTRIBUTES` | `service.namespace=kigumi`, `kigumi.plugin=<name>`, and core's own except `service.*`, such as `deployment.environment.name` |
| `OTEL_TRACES_SAMPLER` | `parentbased_traceidratio` |
| `OTEL_TRACES_SAMPLER_ARG` | `plugins[].telemetry.tracing.sampleRatio`, else `telemetry.tracing.sampleRatio` |
| `OTEL_PROPAGATORS` | `tracecontext`, so no baggage |
| `OTEL_EXPORTER_OTLP_CERTIFICATE`, `_COMPRESSION`, `_TIMEOUT`, and their `_TRACES_` forms | As core has them |
| `OTEL_BSP_SCHEDULE_DELAY`, `_EXPORT_TIMEOUT`, `_MAX_QUEUE_SIZE`, `_MAX_EXPORT_BATCH_SIZE` | As core has them |

- **Sampling:** a trace core started keeps core's choice. The ratio is for traces the plugin starts itself, such as its background work.
- **To change a variable,** set it in `plugins[].env`, which wins over all of these.
- **To give a plugin none of them,** set `plugins[].telemetry.tracing.enabled: false`.
- **For an external plugin,** set the same variables where it runs.
- **Spans it can't send** are dropped and counted, and don't slow it. The metric is `<plugin>_tracing_spans_failed_total`.

[Metrics and traces](../plugins/telemetry.md#send-your-own-spans) shows how a plugin uses them. In Go, the SDK records a span for each request, call and reconcile.

### A collector that needs credentials

Core never gives plugins the collector's credentials: `OTEL_EXPORTER_OTLP_HEADERS`, or a client certificate and key. You can:

- **Run a collector next to kigumi** that needs none, and forwards to the one that does. This is the usual way.
- **Give one plugin its own:**

  ```yaml
  plugins:
    - name: catalog
      env:
        OTEL_EXPORTER_OTLP_HEADERS: ${CATALOG_OTLP_HEADERS}   # from core's environment
  ```

## Browser telemetry

[`telemetry.browser`](../configuration/telemetry.md#browser-monitoring) shows how kigumi feels to its users. It is off until you set it. Every page, each plugin's too, then sends core:

- **How fast it was:** the web vitals LCP, INP, CLS, FCP and TTFB
- **That it loaded**
- **Its script errors:** uncaught ones, and unhandled promise rejections
- **Its spans,** for a share of page loads (`sampleRatio`): the page load, and each call to kigumi

Core turns these into the [`kigumi_browser_*` metrics](metrics.md#pages-in-the-browser). They cover every page load, even when spans are sampled. Prometheus is enough for the alerts and the dashboard's Browser row; you need no collector.

Pages send to core's own address, `/_kigumi/telemetry/browser/v1/traces` and `/_kigumi/telemetry/browser/v1/logs`. Nothing loads from elsewhere, so your content security policy and CORS settings stay as they are.

### Who can send

- Only pages of this site can (`Sec-Fetch-Site`, `Origin`), for signed-in users. Others get `401`, and their pages don't try. `guests: true` lets guests send too.
- Each user has a limit, `rate`, besides `server.rateLimit`. Past it, core answers `429`.
- One send holds at most 64 KiB. A bigger one gets `413`.

### Privacy in the browser

No user is named anywhere, and core doesn't keep who sent what. A browser that sends Global Privacy Control sends nothing.

Before anything goes on to the collector, core cleans it:

- URLs lose their query and fragment, also inside error messages.
- Attributes that name the user (`enduser.*`, `user.*`) or hold request or response headers are left out, and so are lists and maps.
- Values are cut to 1 KiB, and stack traces to 4 KiB.
- Log records other than kigumi's three events are dropped.

The data still shows what users do. Give the collector's copy the same access rules as the access log.

The records arrive as the service `kigumi-browser`, with these attributes:

| Attribute | Value |
|---|---|
| `kigumi.plugin` | The plugin whose page it was. Core takes it from the `Referer`, not from what the page claims |
| `session.id` | A random id for each browser tab |
| `user_agent.original`, `browser.*`, `telemetry.sdk.*` | As the page sent them |

### On to the collector

Core sends the records to `telemetry.browser.endpoint`, else `telemetry.endpoint`, else `OTEL_EXPORTER_OTLP_ENDPOINT`, as protobuf and with `OTEL_EXPORTER_OTLP_HEADERS`. With no endpoint, it only counts.

Up to 64 sends wait in a queue. When it is full, or the collector refuses one, core drops that send. It counts it in `kigumi_browser_dropped_total`, and logs it at most once a minute. Pages never wait.

### One trace from click to plugin

In a sampled page load, the page sends `traceparent` with its calls to kigumi, and to nowhere else. Core continues it, so the click, core's span and the plugin's are one trace. In the others, core samples the page's calls as usual.

- **A script error** links to the trace it happened in, and that trace to the server's log lines.
- **A web vital** on a graph links to the trace of a page that measured it.
- **Someone who forges the header** only chooses the id of their own trace.
