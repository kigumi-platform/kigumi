# Observability

Setting up kigumi's traces, metrics and logs with an OpenTelemetry Collector, and linking them in Grafana: a slow bucket on a dashboard opens a trace, a trace opens its log lines, a log line opens its trace. What each signal holds, and what to alert on, is in [operations.md](operations.md); every setting is in [configuration.md](configuration.md).

## What kigumi sends

| Signal | How it leaves core | Settings |
|---|---|---|
| Traces | Core pushes spans over OTLP/HTTP to `<endpoint>/v1/traces`, and each managed plugin its own, to the same collector | [`telemetry.tracing`](configuration.md), [`plugins[].telemetry.tracing`](configuration.md) |
| Metrics | The scraper pulls `/metrics` from core's metrics address, in the Prometheus text format or OpenMetrics with exemplars; plugins' own metrics come through core's, with a `plugin` label and their exemplars. Or core pushes them over OTLP/HTTP to `<endpoint>/v1/metrics` | [`telemetry.metrics`](configuration.md), [`telemetry.metrics.otlp`](configuration.md) |
| Logs | Core writes JSON lines to stderr and, with `telemetry.log.file`, to files an agent reads; plugins' lines come through core's. Or core pushes them too over OTLP/HTTP to `<endpoint>/v1/logs`, each plugin's as its own service | [`telemetry.log`](configuration.md), [`telemetry.log.otlp`](configuration.md) |
| Browser | The UI's pages send spans, web vitals and script errors to core, which counts them in its metrics and pushes what it keeps over OTLP/HTTP to `<endpoint>/v1/traces` and `/v1/logs`, as the service `kigumi-browser` | [`telemetry.browser`](configuration.md) |

```mermaid
flowchart LR
  browser["Users' browsers<br/>(every plugin's pages)"] -- "OTLP: spans, vitals, errors" --> core
  plugins["Plugins"] -- "OTLP: their own spans" --> otel
  plugins -- "metrics, log lines" --> core
  core["kigumi core<br/>counts kigumi_browser_*"] -- "OTLP: spans, logs, pages' telemetry" --> otel["OpenTelemetry Collector<br/>(a pipe; stores nothing)"]
  core -. "or: scraped /metrics, log files" .-> otel
  otel -- "metrics (remote write)" --> prom[("Prometheus or Mimir<br/>stores metrics, runs alerts")]
  otel -- traces --> tempo[("Tempo")]
  otel -- logs --> loki[("Loki")]
  prom --> grafana["Grafana"]
  tempo --> grafana
  loki --> grafana
```

The collector forwards and stores nothing: metrics need a store that answers PromQL, as the rules and dashboard are written in it (Prometheus, Mimir, VictoriaMetrics, Thanos), and traces and logs a backend of their own (Tempo and Loki here; [other backends](#other-backends) change only the exporters). With `telemetry.metrics.otlp` core pushes its metrics too, and Prometheus only stores them; without it, the collector or Prometheus scrapes them.

The three share their keys: log lines and exemplars, core's and the plugins', carry `trace_id`, log lines and metrics carry `plugin`, and log lines and spans carry the request id (`request_id`, and `kigumi.request_id` on spans). Core makes every span itself, for each request it serves and each call it makes to a plugin while serving it, so a request that goes from the browser through core to a plugin, and from the plugin through core to a capability's provider, is one trace even without plugins tracing. Managed plugins built with the SDK add their own spans to it, sent to the collector directly, never through core: core gives them the collector's address as `OTEL_*` variables ([plugins' own spans](operations.md#plugins-own-spans)), each plugin is its own service, named for it, and the collector's or Tempo's service graph shows `kigumi` calling each plugin. Core never passes on the collector's credentials: run the collector next to kigumi without them, as here, or give one plugin its own with `plugins[].env`.

A trace also goes on after the request, into the work it set going later:

| Work | In the trace of | How |
|---|---|---|
| An event a plugin publishes while serving a request | The request | The event's `traceparent` (the SDK's `PublishContext`); a plugin that hears it continues it, and core's event list shows it to those who may watch every event |
| A reconcile an event or a request kicked | What kicked it | An internal span `reconcile <name>` in that trace (the SDK's `controller`, or a loop that keeps the latest kick's trace, as workflow-dagu's status) |
| Each attempt of a notification's delivery, retries too | The send that made the delivery | A span `deliver <channel>` per attempt, under the send; the channel's span of it under that. A delivery keeps its `traceparent` (see the notifications API); one made before deliveries kept it starts a trace of its own |
| A workflow run's steps | The request that started the run | The DAG's `TRACEPARENT` param (workflow-dagu's run params), OpenTelemetry's name for a trace in the environment, which OpenTelemetry-aware tools in a step read |

Work no request set going, such as a schedule's run or a catalog source read on its timer, starts a trace of its own.

The browser is traced too with [`telemetry.browser`](operations.md#browser-telemetry): the UI's pages send their spans, web vitals and script errors to core, which counts them as `kigumi_browser_*` metrics and sends them on to the collector as the `kigumi-browser` service. A sampled page load's calls carry `traceparent`, which core continues, so a trace starts at the user's click and runs through core to the plugin. Keep that data, which shows what users do, under the same access rules as the access log.

## kigumi.yml

All three on, with the collector on the same host:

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

Credentials for a collector that asks for them go in `OTEL_EXPORTER_OTLP_HEADERS`, never in the file. The metrics token is at least 16 characters, readable by core and by the collector (mode `0640`, a group both are in). Only sampled requests have a trace, so with `sampleRatio` below 1 only some log lines carry `trace_id` and only some buckets an exemplar.

## The collector

A complete config for the [OpenTelemetry Collector](https://opentelemetry.io/docs/collector/), 0.160 or later: the core distribution (`otelcol`) has every component it uses, and the contrib one (`otelcol-contrib`) also has `journald`, [below](#journald-instead-of-files). Component names follow the collector's current snake case (`file_log`, `otlp_http`, `prometheus_remote_write`); the old `filelog`, `otlphttp` and `prometheusremotewrite` still work, as deprecated aliases. It sends to the Grafana stack: traces to Tempo, metrics to Prometheus or Mimir, logs to Loki. [Other backends](#other-backends) change only the exporters.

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

- **Order of processors**: `memory_limiter` first, so a flood is refused before it is held, and `batch` last.
- **Prometheus's OTLP receiver** instead of remote write: with core pushing its metrics (`telemetry.metrics.otlp`, the `otlp` receiver in the metrics pipeline, no `prometheus` one), the collector can send them on with `otlp_http`, `metrics_endpoint: http://prometheus:9090/api/v1/otlp/v1/metrics`, to a Prometheus 3 started with `--web.enable-otlp-receiver`, and `--enable-feature=exemplar-storage` for exemplars. Give Prometheus `otlp: {translation_strategy: UnderscoreEscapingWithSuffixes}`: the names then match the scrape's (`_total`, `_seconds`), which the rules and dashboard read, and the job is `kigumi`, from `service.name`. The demo's `make monitoring` runs it this way. There is no `up` series without a scrape; none of kigumi's rules read it.
- **`service.name`** is set only on the logs: core's spans say `kigumi` and each managed plugin's its own name, and the scrape names its job, so setting it on every pipeline would make all plugins one service.
- **The `file_log` receiver** reads both files and follows them across rotation, whether core or logrotate rotates them. It needs JSON lines with `schema: otel`: `text`, or `ecs`'s other names, do not parse with these operators. The `trace_parser` makes `trace_id` and `span_id` the log record's own trace context, which Loki keeps as structured metadata of that name, so Grafana finds a trace's lines by it; the `remove`s keep them from being stored a second time as attributes. Lines without a trace keep none. The access lines' other fields, such as `http.route`, `user.id` and `http.response.status_code`, stay as the record's attributes with their names from the [log schema](operations.md#log-schema); Loki keeps them as structured metadata with `_` for `.` (`http_route`, `user_id`, `http_response_status_code`), and makes `service.name` and `deployment.environment.name` the stream's labels `service_name` and `deployment_environment_name`.
- **Tempo** listens for OTLP only on `localhost` unless told otherwise: give it `distributor.receivers.otlp.protocols.http.endpoint: 0.0.0.0:4318` for the collector to reach it as `tempo:4318`.
- **Loki** takes OTLP at `/otlp` from Loki 3 on, with structured metadata on (`limits_config.allow_structured_metadata`, the default since 3.0).
- **Prometheus or Mimir** must accept remote writes (Prometheus: `--web.enable-remote-write-receiver`) and keep exemplars (Prometheus: `--enable-feature=exemplar-storage`; Mimir: `max_global_exemplars_per_user` above 0).
- **Without `telemetry.metrics.listen`**, scrape core's own address with `metrics_path: /_kigumi/metrics`.

### OTLP instead of scraping and files

With [`telemetry.log.otlp` and `telemetry.metrics.otlp`](operations.md#sending-logs-and-metrics-over-otlp) core pushes its logs and metrics to the collector's `otlp` receiver, as it pushes spans: no `prometheus` or `file_log` receiver, and no file operators, as the records come with their level, trace context and service already.

```yaml
telemetry:
  endpoint: http://127.0.0.1:4318
  log: {otlp: {}}
  metrics: {otlp: {interval: 30s}}
```

and in the collector, every pipeline takes `otlp`:

```yaml
service:
  pipelines:
    traces:  {receivers: [otlp], processors: [memory_limiter, resource, batch], exporters: [otlp_http/tempo]}
    metrics: {receivers: [otlp], processors: [memory_limiter, resource, batch], exporters: [prometheus_remote_write]}
    logs:    {receivers: [otlp], processors: [memory_limiter, resource, batch], exporters: [otlp_http/loki]}
```

`resource/logs` is not needed: each record names its service, `kigumi` or the plugin's. Lines that come faster than the collector takes them are dropped from a queue, oldest first, and counted; keep the file and an agent where every line must arrive.

### journald instead of files

Under systemd, with no `telemetry.log.file`, read core's stderr from the journal instead, with the contrib distribution (`otelcol-contrib`), whose `journald` receiver runs `journalctl`. `telemetry.log.format` must be `json`, the default:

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

and put `journald` in place of `file_log` in the logs pipeline. The collector's user must be able to read the journal (the `systemd-journal` group).

### Other backends

| Backend | Change |
|---|---|
| Any OTLP backend (Grafana Cloud, Honeycomb, Datadog, New Relic, Dynatrace, Elastic APM) | One `otlp_http` exporter, `endpoint: https://<their OTLP endpoint>` and `headers: {authorization: "Bearer ${env:OTLP_TOKEN}"}` as they say, in all three pipelines; for a backend that wants metrics pushed rather than scraped this sends the scraped metrics on as OTLP |
| Prometheus alone, no collector | Prometheus scrapes core itself, below; no traces or logs |
| A plugin with more series than core should carry | `plugins[].telemetry.metrics.maxSeries` raises its limit (default 2000); or `enabled: false` stops core reading its metrics, and Prometheus scrapes the plugin where it serves them itself, an external plugin's own business |
| Elasticsearch, logs | Filebeat, below, rather than the collector |
| OpenSearch, logs | Logstash with OpenSearch's `logstash-output-opensearch` plugin: current Filebeat refuses to talk to OpenSearch, and the last that does, Filebeat OSS 7.12.1, predates the `filestream` parsers below |

**Prometheus alone** scrapes core as the collector does; start it with `--enable-feature=exemplar-storage` to keep the exemplars:

```yaml
scrape_configs:
  - job_name: kigumi
    scrape_protocols: [OpenMetricsText1.0.0, PrometheusText0.0.4]
    static_configs: [{targets: ["127.0.0.1:9100"]}]
    authorization: {credentials_file: /etc/prometheus/kigumi-token}
```

**Elasticsearch** takes the Elastic Common Schema as it is. Set `telemetry.log.file.schema: ecs` (and `format: json`), and Filebeat ships the files with no ingest pipeline; `trace.id` then matches the trace in Elastic APM, which takes core's spans over OTLP:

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

With `schema: ecs` the collector's `file_log` operators above do not apply: send the files through Filebeat, or point the operators at `@timestamp`, `log.level`, `message`, `trace.id` and `span.id`.

## Linking them in Grafana

For kigumi's own dashboard, import [`monitoring/grafana/kigumi.json`](../monitoring/grafana/kigumi.json) and pick the Prometheus that scrapes core: service level, plugins, catalog, workflows, notifications and access. Its alerts and SLOs are [`monitoring/prometheus/kigumi-rules.yml`](../monitoring/prometheus/kigumi-rules.yml) ([operations](operations.md#alerts-and-slos)).

Three data sources, each pointing at the next by trace id:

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

- **Metric → trace**: on a latency panel, such as `histogram_quantile(0.95, sum by (plugin, route, le) (rate(kigumi_request_duration_seconds_bucket[5m])))`, turn on *Exemplars*: each dot is one sampled request in that bucket, and opens its trace in Tempo.
- **Trace → logs**: a span's *Logs for this span* opens Loki's lines with its `trace_id`: core's access line for the request and every line core and the plugins wrote while serving it.
- **Log → trace**: a Loki line with `trace_id` has a link to its trace.
- **Metrics ↔ logs** share the plugin and its route: a metric's `plugin` and `route` are an access line's `kigumi_plugin` and `kigumi_route` in Loki, and a plugin's own lines carry `plugin`, so filter both by `plugin="catalog"` (`kigumi_plugin="catalog"` for access lines).

`$$` is how Grafana's provisioning files write a literal `$`.

## Checking it works

| Look at | Expect |
|---|---|
| Tempo, TraceQL `{resource.service.name="kigumi"}` | Server spans named for core's routes (`GET /_kigumi/me`, `POST /_kigumi/cap/`) or a plugin's (`catalog GET /entities`); none for `/_kigumi/health` or `/_kigumi/metrics` |
| A trace of a page | The server span, and under it client spans named `<method> <plugin>`, such as `GET catalog` for the forward and one for each auth plugin core asked; a plugin's capability calls appear as server spans of the same trace |
| Prometheus, `kigumi_plugin_up` | 1 for each plugin; `kigumi_tracing_spans_failed_total` stays 0 |
| A latency panel with *Exemplars* on | Dots once traced requests came in |
| Loki, `{service_name="kigumi"} \|~ "^access$"` | An access line for each request, sampled ones with `trace_id` |
| Core's log | No `cannot send spans to the collector`, `cannot send log lines` or `cannot send metrics`; `kigumi_log_write_errors_total` and `kigumi_log_records_dropped_total` stay 0 |
| With `log.otlp`, Loki, `{service_name="catalog"}` | The catalog plugin's own lines, each linked to its trace |
| A trace of pausing a schedule | workflow-dagu's span of it, `reconcile workflow status` after it, and the plugins' lines; on a latency panel of a plugin's histogram, exemplars that open it |
| With `telemetry.browser`, Tempo, `{resource.service.name="kigumi-browser"}` | Sampled page loads (`documentLoad`) and their calls (`HTTP GET`), each call's trace going on into core's server span and the plugin's |
| With `telemetry.browser`, Prometheus, `kigumi_browser_page_loads_total` | Rising by plugin as people use pages; `kigumi_browser_dropped_total{reason=~"queue_full\|export_failed"}` stays 0 |
| A notification's delivery, by its `kigumi.delivery.id` | A `deliver <channel>` span per attempt, in the send's trace, with the channel plugin's span under it |

When nothing arrives: tracing is on only with `telemetry.tracing.endpoint` (or `OTEL_EXPORTER_OTLP_ENDPOINT`) set and not `OTEL_SDK_DISABLED=true`; the scrape answers `401` without the token and `404` on core's own address when `telemetry.metrics.listen` is set; and `file_log` reads only files its user may read (core makes them `0640`).
