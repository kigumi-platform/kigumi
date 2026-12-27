# Observability

Send kigumi's traces, metrics and logs to a collector, and link them in Grafana. A slow point on a graph then opens a trace, a trace opens its log lines, and a log line opens its trace.

1. [Turn them on in `kigumi.yml`](#kigumiyml).
2. [Run the collector](#the-collector).
3. [Link them in Grafana](#linking-them-in-grafana).
4. [Check that it works](#checking-it-works).

[Telemetry](operations/telemetry.md) explains what each signal holds, [Setting up monitoring](operations/monitoring.md) covers alerts, and [Configuration](configuration.md) lists every setting.

## What kigumi sends

```mermaid
flowchart TB
    browser(["<b>Browsers</b><br/>every plugin's pages"]):::user -- "spans, vitals,<br/>errors" --> core(["<b>kigumi core</b><br/>/metrics and log files"]):::core
    plugins("<b>Plugins</b>"):::plugin -- "metrics,<br/>log lines" --> core
    core -- "spans, logs,<br/>metrics" --> otel("<b>OpenTelemetry Collector</b><br/>passes on, stores nothing"):::platform
    plugins -- "their spans" --> otel
    otel -- "metrics" --> prom[("<b>Prometheus</b><br/>or Mimir,<br/>runs alerts")]:::data
    otel -- "traces" --> tempo[("<b>Tempo</b>")]:::data
    otel -- "logs" --> loki[("<b>Loki</b>")]:::data
    prom & tempo & loki --> grafana("<b>Grafana</b>"):::ok

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef platform fill:#d977061f,stroke:#d97706,stroke-width:1.5px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef data fill:#64748b1f,stroke:#64748b,stroke-width:1.5px
    classDef ok fill:#16a34a2e,stroke:#16a34a,stroke-width:1.5px
```

| Signal | How it leaves core | Setting |
|---|---|---|
| Traces | Core sends its spans to `<endpoint>/v1/traces`. Each plugin core runs sends its own to the same place | `telemetry.tracing` |
| Metrics | A scraper reads `/metrics`, which includes the plugins' metrics. Or core sends them to `<endpoint>/v1/metrics` | `telemetry.metrics`, `telemetry.metrics.otlp` |
| Logs | JSON lines on stderr and in files, with the plugins' lines. Or core sends them to `<endpoint>/v1/logs` | `telemetry.log`, `telemetry.log.otlp` |
| Browser | Pages send core their spans, web vitals and script errors. Core counts them, and sends them to `/v1/traces` and `/v1/logs` | `telemetry.browser` |

Core sends everything over OTLP/HTTP.

**The collector only forwards.** You need something to store each signal:

- **Metrics:** a store that answers PromQL, such as Prometheus, Mimir, VictoriaMetrics or Thanos. kigumi's rules and dashboard need it.
- **Traces and logs:** a backend for each. This page uses Tempo and Loki. For others, [only the exporters change](#other-backends).

### What links them

| Key | On |
|---|---|
| `trace_id` | Log lines, and exemplars of core's and the plugins' metrics |
| `plugin` | Log lines and metrics |
| `request_id` (`kigumi.request_id` on spans) | Log lines and spans |

A request that goes from the browser through core to a plugin, and on through core to another plugin, is one trace. Core records each step, so this works even for plugins that don't trace. Plugins built with the SDK [add their own spans](operations/telemetry.md#plugins-own-spans), each as a service of its own. The service graph then shows `kigumi` calling each plugin.

### Work that goes on after the request

A trace also follows the work that a request started:

| Work | Its trace |
|---|---|
| An event a plugin published while serving a request | The request's |
| A reconcile that an event or a request caused | The one that caused it, in a span `reconcile <name>` |
| Each attempt to deliver a notification, retries too | The one that sent the notification, in a span `deliver <channel>`. The channel's own span is under it |
| The steps of a workflow run | The request that started the run |

- **Events** carry a `traceparent`, set by the SDK's `PublishContext`. A plugin that hears the event continues the trace. People who may watch every event see it in core's event list.
- **Reconciles** are traced by the SDK's `controller`, or by a loop that keeps the trace of what last woke it, as workflow-dagu's status does.
- **Notifications** made before deliveries kept their `traceparent` start a trace of their own.
- **Workflow steps** get the trace in the `TRACEPARENT` parameter of workflow-dagu's runs. Tools that know OpenTelemetry read it from the environment.

Work that no request started begins a trace of its own, such as a scheduled run or a catalog source read on its timer.

## kigumi.yml

This turns everything on, with the collector on the same host:

```yaml
telemetry:
  log:
    file:
      path: /var/log/kigumi/kigumi.log
      format: json                  # the collector parses JSON
      schema: otel
      maxSize: 100MB                # or leave rotation to logrotate
      maxFiles: 10
    access:
      file: /var/log/kigumi/access.log
  metrics:
    listen: 127.0.0.1:9100          # the collector scrapes http://127.0.0.1:9100/metrics
    tokenFile: /etc/kigumi/metrics-token
  tracing:
    endpoint: http://127.0.0.1:4318 # the collector's OTLP/HTTP receiver
    sampleRatio: 0.2                # keep a fifth of new traces; 1 keeps all
  browser:
    endpoint: http://127.0.0.1:4318 # pages' spans and logs, through core
    sampleRatio: 0.1                # spans of a tenth of page loads; vitals and errors of all
```

- **Collector credentials** go in `OTEL_EXPORTER_OTLP_HEADERS`, never in this file. Plugins never get them, so [run a collector next to kigumi](operations/telemetry.md#a-collector-that-needs-credentials) that needs none.
- **The metrics token** has at least 16 characters. Core and the collector must both be able to read it: use mode `0640` and a group they share.
- **With `sampleRatio` below 1,** only some log lines have a `trace_id`, and only some points on a graph link to a trace.
- **Browser data** shows what users do. Give it the same access rules as the access log.

## The collector

This is a complete config for the [OpenTelemetry Collector](https://opentelemetry.io/docs/collector/), 0.160 or later. It sends traces to Tempo, metrics to Prometheus or Mimir, and logs to Loki. The core distribution (`otelcol`) has every component it uses.

```yaml
receivers:
  otlp:
    protocols:
      http:
        endpoint: 127.0.0.1:4318    # telemetry.tracing.endpoint

  prometheus:
    config:
      scrape_configs:
        - job_name: kigumi
          scrape_interval: 15s
          # OpenMetrics first: exemplars only come in it.
          scrape_protocols: [OpenMetricsText1.0.0, PrometheusText0.0.4]
          static_configs:
            - targets: ["127.0.0.1:9100"]   # telemetry.metrics.listen
          authorization:
            credentials_file: /etc/kigumi/metrics-token   # telemetry.metrics.tokenFile

  file_log:
    include: [/var/log/kigumi/kigumi.log, /var/log/kigumi/access.log]
    start_at: end
    operators:
      - type: json_parser
        timestamp:
          parse_from: attributes.time       # RFC 3339 with up to nanoseconds and the zone offset
          layout_type: gotime
          layout: "2006-01-02T15:04:05.999999999Z07:00"
        severity:
          parse_from: attributes.level      # DEBUG, INFO, WARN, ERROR
      - type: trace_parser
        trace_id:
          parse_from: attributes.trace_id
        span_id:
          parse_from: attributes.span_id
      - type: remove                        # now the record's own trace context
        if: '"trace_id" in attributes'
        field: attributes.trace_id
      - type: remove
        if: '"span_id" in attributes'
        field: attributes.span_id
      - type: remove                        # parsed into time and severity; collectors after 0.165.1 can say drop_field: true there instead
        field: attributes.time
      - type: remove
        field: attributes.level
      - type: move
        from: attributes.msg
        to: body

processors:
  memory_limiter:
    check_interval: 1s
    limit_percentage: 80
    spike_limit_percentage: 20
  resource:
    attributes:
      - key: deployment.environment.name
        value: production
        action: upsert
  resource/logs:                            # the files are core's; spans and metrics name their own service
    attributes:
      - key: service.name
        value: kigumi
        action: insert
  batch: {}

exporters:
  otlp_http/tempo:
    endpoint: http://tempo:4318
  prometheus_remote_write:
    http:
      endpoint: http://prometheus:9090/api/v1/write # Mimir: http://mimir:9009/api/v1/push
    resource_constant_labels:
      included: [deployment.environment.name]  # as deployment_environment_name; service.name is already job
  otlp_http/loki:
    endpoint: http://loki:3100/otlp # Loki's own OTLP endpoint (Loki 3)

service:
  pipelines:
    traces:
      receivers: [otlp]
      processors: [memory_limiter, resource, batch]
      exporters: [otlp_http/tempo]
    metrics:
      receivers: [prometheus]
      processors: [memory_limiter, resource, batch]
      exporters: [prometheus_remote_write]
    logs:
      receivers: [file_log, otlp]           # otlp: the pages' errors and vitals, which name their service
      processors: [memory_limiter, resource, resource/logs, batch]
      exporters: [otlp_http/loki]
```

Component names are the collector's current ones, such as `file_log` and `otlp_http`. The older `filelog`, `otlphttp` and `prometheusremotewrite` still work as deprecated names.

### Prepare the backends

- **Tempo** listens for OTLP only on `localhost` by default. Set `distributor.receivers.otlp.protocols.http.endpoint: 0.0.0.0:4318`, so that the collector can reach it as `tempo:4318`.
- **Loki** must be version 3 or later, for OTLP at `/otlp`. Structured metadata must be on (`limits_config.allow_structured_metadata`), which is the default since 3.0.
- **Prometheus** must accept remote writes and keep exemplars. Start it with `--web.enable-remote-write-receiver` and `--enable-feature=exemplar-storage`.
- **Mimir** needs `max_global_exemplars_per_user` above 0.

### If you change the config

- **Processors:** keep `memory_limiter` first, so that a flood is refused before it takes memory. Keep `batch` last.
- **`service.name`:** set it only on the logs, as here. Spans and metrics already name their service. Setting it for all of them would make every plugin the same service.
- **No `telemetry.metrics.listen`:** scrape core's own address, with `metrics_path: /_kigumi/metrics`.

### How the log files are read

The `file_log` receiver follows both files, whether core or logrotate rotates them. It needs JSON lines with `schema: otel`. These operators can't parse `text` lines or the names of `schema: ecs`.

- **Traces:** `trace_parser` makes `trace_id` and `span_id` the record's own trace context. Loki keeps them as structured metadata, and Grafana finds a trace's lines by them. The `remove` operators stop them from being stored twice. A line without a trace has none.
- **Other fields** stay as attributes, with the names in the [log schema](operations/logs.md#log-schema). Loki writes `_` for `.`, such as `http_route`, `user_id` and `http_response_status_code`.
- **Labels in Loki:** `service_name` and `deployment_environment_name`.

### OTLP instead of scraping and files

Core can send its logs and metrics to the collector too, as it does its traces. You then need no `prometheus` or `file_log` receiver:

```yaml
telemetry:
  endpoint: http://127.0.0.1:4318
  log: {otlp: {}}
  metrics: {otlp: {interval: 30s}}
```

In the collector, every pipeline takes `otlp`:

```yaml
service:
  pipelines:
    traces:  {receivers: [otlp], processors: [memory_limiter, resource, batch], exporters: [otlp_http/tempo]}
    metrics: {receivers: [otlp], processors: [memory_limiter, resource, batch], exporters: [prometheus_remote_write]}
    logs:    {receivers: [otlp], processors: [memory_limiter, resource, batch], exporters: [otlp_http/loki]}
```

You don't need `resource/logs`, because each record names its service: `kigumi` or the plugin. If lines come faster than the collector takes them, core drops the oldest and counts them. Keep the files and an agent where every line must arrive.

### Prometheus's OTLP receiver

When core sends its metrics, Prometheus 3 can take them over OTLP instead of remote write:

1. Start Prometheus with `--web.enable-otlp-receiver`, and with `--enable-feature=exemplar-storage` for exemplars.
2. Give it `otlp: {translation_strategy: UnderscoreEscapingWithSuffixes}`. The names then match the scrape's (`_total`, `_seconds`), which the rules and the dashboard need.
3. In the collector, use an `otlp_http` exporter with `metrics_endpoint: http://prometheus:9090/api/v1/otlp/v1/metrics`.

The job is `kigumi`, from `service.name`. There is no `up` series without a scrape, and none of kigumi's rules need it. The demo's `make monitoring` runs this way.

### journald instead of files

Under systemd, without `telemetry.log.file`, you can read core's stderr from the journal. This needs the contrib distribution (`otelcol-contrib`), whose `journald` receiver runs `journalctl`. `telemetry.log.format` must be `json`, the default.

```yaml
receivers:
  journald:
    units: [kigumi.service]
    priority: info
    operators:
      - type: json_parser
        parse_from: body.MESSAGE
        timestamp:
          parse_from: attributes.time
          layout_type: gotime
          layout: "2006-01-02T15:04:05.999999999Z07:00"
        severity:
          parse_from: attributes.level
      - type: trace_parser
        trace_id:
          parse_from: attributes.trace_id
        span_id:
          parse_from: attributes.span_id
      - type: remove
        if: '"trace_id" in attributes'
        field: attributes.trace_id
      - type: remove
        if: '"span_id" in attributes'
        field: attributes.span_id
      - type: remove                        # parsed into time and severity; collectors after 0.165.1 can say drop_field: true there instead
        field: attributes.time
      - type: remove
        field: attributes.level
      - type: move
        from: attributes.msg
        to: body                      # in place of the journal entry's fields
```

Put `journald` in place of `file_log` in the logs pipeline. The collector's user must be able to read the journal, through the `systemd-journal` group.

### Other backends

| Backend | What to change |
|---|---|
| Any OTLP backend, such as Grafana Cloud, Honeycomb, Datadog, New Relic, Dynatrace or Elastic APM | [One exporter](#any-otlp-backend) |
| Prometheus alone, with no traces or logs | [Scrape core directly](#prometheus-alone) |
| Elasticsearch, for logs | [Filebeat](#elasticsearch) instead of the collector |
| OpenSearch, for logs | [Logstash](#opensearch) |

If one plugin has more metrics than core should carry:

- **Raise its limit** with `plugins[].telemetry.metrics.maxSeries` (default 2000).
- **Or set `plugins[].telemetry.metrics.enabled: false`,** and let Prometheus scrape the plugin itself. This suits an external plugin that serves its metrics where Prometheus can reach them.

#### Any OTLP backend

Use one `otlp_http` exporter in all three pipelines. The backend's docs give the endpoint and the header, such as:

```yaml
exporters:
  otlp_http:
    endpoint: https://<their OTLP endpoint>
    headers: {authorization: "Bearer ${env:OTLP_TOKEN}"}
```

This also sends on the metrics the collector scraped, for a backend that only takes them pushed.

#### Prometheus alone

Start Prometheus with `--enable-feature=exemplar-storage` to keep the exemplars:

```yaml
scrape_configs:
  - job_name: kigumi
    scrape_protocols: [OpenMetricsText1.0.0, PrometheusText0.0.4]
    static_configs: [{targets: ["127.0.0.1:9100"]}]
    authorization: {credentials_file: /etc/prometheus/kigumi-token}
```

#### Elasticsearch

Set `telemetry.log.file.schema: ecs` and `format: json`. Filebeat then sends the files with no ingest pipeline. Elastic APM can take core's spans over OTLP, and `trace.id` links the two.

```yaml
filebeat.inputs:
  - type: filestream
    id: kigumi
    paths: [/var/log/kigumi/kigumi.log, /var/log/kigumi/access.log]
    parsers:
      - ndjson:
          target: ""
          overwrite_keys: true      # the line's @timestamp, not the time Filebeat read it
          expand_keys: true         # log.level as {log: {level: ...}}, as for an ECS logger
          add_error_key: true
output.elasticsearch:
  hosts: ["https://elasticsearch:9200"]
```

To read these files with the collector instead, point the `file_log` operators at `@timestamp`, `log.level`, `message`, `trace.id` and `span.id`.

#### OpenSearch

Use Logstash with OpenSearch's `logstash-output-opensearch` plugin. Current versions of Filebeat refuse to talk to OpenSearch. The last one that does, Filebeat OSS 7.12.1, is too old for the `filestream` parsers above.

## Linking them in Grafana

Import kigumi's dashboard, [`kigumi.json`](../monitoring/grafana/kigumi.json), and pick your Prometheus. It covers service level, plugins, catalog, workflows, notifications and access. [Setting up monitoring](operations/monitoring.md#alerts-and-slos) adds the alerts.

Then add three data sources, each linked to the next by trace id:

```yaml
apiVersion: 1
datasources:
  - name: Prometheus
    uid: prometheus
    type: prometheus
    url: http://prometheus:9090
    jsonData:
      exemplarTraceIdDestinations:
        - name: trace_id            # the exemplar's label, as core writes it
          datasourceUid: tempo
  - name: Tempo
    uid: tempo
    type: tempo
    url: http://tempo:3200
    jsonData:
      tracesToLogsV2:
        datasourceUid: loki
        spanStartTimeShift: -1m
        spanEndTimeShift: 1m
        customQuery: true
        query: '{service_name="kigumi"} | trace_id="$${__trace.traceId}"'  # trace_id is structured metadata, not in the line
  - name: Loki
    uid: loki
    type: loki
    url: http://loki:3100
    jsonData:
      derivedFields:
        - name: trace_id
          matcherType: label        # the structured metadata trace_parser set
          matcherRegex: trace_id
          datasourceUid: tempo
          url: "$${__value.raw}"
```

`$$` is how Grafana's provisioning files write a literal `$`.

You can now go:

- **From a metric to its trace:** turn on *Exemplars* on a latency panel. Each dot is one sampled request, and opens its trace in Tempo. For example:

  ```promql
  histogram_quantile(0.95, sum by (plugin, route, le) (rate(kigumi_request_duration_seconds_bucket[5m])))
  ```

- **From a trace to its logs:** *Logs for this span* opens the lines with its `trace_id`. These are core's access line, and every line core and the plugins wrote while serving the request.
- **From a log line to its trace:** a line with a `trace_id` has a link.
- **Between metrics and logs:** filter both by plugin. A plugin's own lines have `plugin="catalog"`. Access lines have `kigumi_plugin="catalog"`, and `kigumi_route` for the `route` of a metric.

## Checking it works

| Look at | Expect |
|---|---|
| Tempo, `{resource.service.name="kigumi"}` | Spans named for core's routes (`GET /_kigumi/me`) or a plugin's (`catalog GET /entities`). None for `/_kigumi/health` or `/_kigumi/metrics` |
| A trace of a page | Core's span, and under it `GET catalog` for the forwarded request and one for each auth plugin core asked. A plugin's capability calls are in the same trace |
| Prometheus, `kigumi_plugin_up` | 1 for each plugin |
| A latency panel with *Exemplars* on | Dots, once there were sampled requests |
| Loki, `{service_name="kigumi"} \|~ "^access$"` | A line for each request, sampled ones with a `trace_id` |
| Core's log | No `cannot send spans to the collector`, `cannot send log lines` or `cannot send metrics` |
| Prometheus: `kigumi_tracing_spans_failed_total`, `kigumi_log_write_errors_total`, `kigumi_log_records_dropped_total` | They stay 0 |

With `telemetry.log.otlp`:

| Look at | Expect |
|---|---|
| Loki, `{service_name="catalog"}` | The catalog plugin's own lines, those with a trace linked to it |

With `telemetry.browser`:

| Look at | Expect |
|---|---|
| Tempo, `{resource.service.name="kigumi-browser"}` | Sampled page loads (`documentLoad`) and their calls (`HTTP GET`). Each call's trace goes on into core and the plugin |
| Prometheus, `kigumi_browser_page_loads_total` | Rises by plugin as people use pages |
| Prometheus, `kigumi_browser_dropped_total{reason=~"queue_full\|export_failed"}` | Stays 0 |

Work after a request:

| Look at | Expect |
|---|---|
| A trace of pausing a schedule | workflow-dagu's span, `reconcile workflow status` after it, and the plugins' log lines. Exemplars on a panel of the plugin's own histogram open it |
| A notification's delivery, by its `kigumi.delivery.id` | A `deliver <channel>` span for each attempt, in the sender's trace, with the channel plugin's span under it |

### When nothing arrives

- **No traces:** set `telemetry.endpoint`, `telemetry.tracing.endpoint` or `OTEL_EXPORTER_OTLP_ENDPOINT`. Check that `OTEL_SDK_DISABLED` isn't `true`.
- **The scrape gets `401`:** the token is missing or wrong.
- **The scrape gets `404`:** you scrape core's own address, but `telemetry.metrics.listen` is set. Use that address.
- **No logs:** the user `file_log` runs as must be able to read the files. Core creates them with mode `0640`.
