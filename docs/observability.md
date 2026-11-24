# Observability

Setting up kigumi's traces, metrics and logs with an OpenTelemetry Collector, and linking them in Grafana: a slow bucket on a dashboard opens a trace, a trace opens its log lines, a log line opens its trace. What each signal holds, and what to alert on, is in [operations.md](operations.md); every setting is in [configuration.md](configuration.md).

## What kigumi sends

| Signal | How it leaves core | Settings |
|---|---|---|
| Traces | Core pushes spans over OTLP/HTTP to `<endpoint>/v1/traces` | [`telemetry.tracing`](configuration.md) |
| Metrics | The scraper pulls `/metrics` from core's metrics address, in the Prometheus text format or OpenMetrics with exemplars; plugins' own metrics come through core's, with a `plugin` label | [`server.metrics`](configuration.md) |
| Logs | Core writes JSON lines to stderr and, with `log.file`, to files an agent reads; plugins' lines come through core's | [`log`](configuration.md) |

The three share their keys: log lines and exemplars carry `trace_id`, log lines and metrics carry `plugin`, and log lines and spans carry the request id (`request_id`, and `kigumi.request_id` on spans). Core makes every span itself, for each request it serves and each call it makes to a plugin while serving it, so a request that goes from the browser through core to a plugin, and from the plugin through core to a capability's provider, is one trace without plugins tracing. Plugins send no spans of their own yet; when they do, they will send them to the collector directly, not through core.

## kigumi.yml

All three on, with the collector on the same host:

```yaml
server:
  metrics:
    listen: 127.0.0.1:9100          # the collector scrapes http://127.0.0.1:9100/metrics
    tokenFile: /etc/kigumi/metrics-token

log:
  file:
    path: /var/log/kigumi/kigumi.log
    format: json                    # the collector parses JSON
    schema: otel
    maxSize: 100MB                  # or leave rotation to logrotate
    maxFiles: 10
  access:
    file: /var/log/kigumi/access.log

telemetry:
  tracing:
    endpoint: http://127.0.0.1:4318 # the collector's OTLP/HTTP receiver
    sampleRatio: 0.2                # keep a fifth of new traces; 1 keeps all
```

Credentials for a collector that asks for them go in `OTEL_EXPORTER_OTLP_HEADERS`, never in the file. The metrics token is at least 16 characters, readable by core and by the collector (mode `0640`, a group both are in). Only sampled requests have a trace, so with `sampleRatio` below 1 only some log lines carry `trace_id` and only some buckets an exemplar.

## The collector

A complete config for the [OpenTelemetry Collector Contrib](https://github.com/open-telemetry/opentelemetry-collector-contrib) distribution (`otelcol-contrib`), whose `filelog`, `journald`, `prometheus`, `resource` and `prometheusremotewrite` components the core distribution lacks. It sends to the Grafana stack: traces to Tempo, metrics to Prometheus or Mimir, logs to Loki. [Other backends](#other-backends) change only the exporters.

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
            - targets: ["127.0.0.1:9100"]   # server.metrics.listen
          authorization:
            credentials_file: /etc/kigumi/metrics-token   # server.metrics.tokenFile

  filelog:
    include: [/var/log/kigumi/kigumi.log, /var/log/kigumi/access.log]
    start_at: end
    operators:
      - type: json_parser
        timestamp:
          parse_from: attributes.time
          layout_type: gotime
          layout: "2006-01-02T15:04:05.999999999Z07:00"
        severity:
          parse_from: attributes.level      # DEBUG, INFO, WARN, ERROR
      - type: trace_parser
        trace_id:
          parse_from: attributes.trace_id
        span_id:
          parse_from: attributes.span_id
      - type: move
        from: attributes.msg
        to: body
      - type: remove
        field: attributes.time
      - type: remove
        field: attributes.level

processors:
  memory_limiter:
    check_interval: 1s
    limit_percentage: 80
    spike_limit_percentage: 20
  resource:
    attributes:
      - key: service.name
        value: kigumi
        action: upsert
      - key: deployment.environment
        value: production
        action: upsert
  batch: {}

exporters:
  otlphttp/tempo:
    endpoint: http://tempo:4318
  prometheusremotewrite:
    endpoint: http://prometheus:9090/api/v1/write   # Mimir: http://mimir:9009/api/v1/push
    resource_to_telemetry_conversion:
      enabled: true                 # service.name and deployment.environment as labels
  otlphttp/loki:
    endpoint: http://loki:3100/otlp # Loki's own OTLP endpoint (Loki 3)

service:
  pipelines:
    traces:
      receivers: [otlp]
      processors: [memory_limiter, resource, batch]
      exporters: [otlphttp/tempo]
    metrics:
      receivers: [prometheus]
      processors: [memory_limiter, resource, batch]
      exporters: [prometheusremotewrite]
    logs:
      receivers: [filelog]
      processors: [memory_limiter, resource, batch]
      exporters: [otlphttp/loki]
```

- **Order of processors**: `memory_limiter` first, so a flood is refused before it is held, and `batch` last.
- **The `filelog` receiver** reads both files and follows them across rotation, whether core or logrotate rotates them. It needs JSON lines with `schema: otel`: `text`, or `ecs`'s other names, do not parse with these operators. The `trace_parser` makes `trace_id` and `span_id` the log record's own trace context, which Loki keeps as structured metadata of that name, so Grafana finds a trace's lines by it. Lines without a trace keep none. The access lines' other fields, such as `http.route`, `user.id` and `http.response.status_code`, stay as the record's attributes with their names from the [log schema](operations.md#log-schema).
- **Prometheus or Mimir** must accept remote writes (Prometheus: `--web.enable-remote-write-receiver`) and keep exemplars (Prometheus: `--enable-feature=exemplar-storage`; Mimir: `max_global_exemplars_per_user` above 0).
- **Without `server.metrics.listen`**, scrape core's own address with `metrics_path: /_kigumi/metrics`.

### journald instead of files

Under systemd, with no `log.file`, read core's stderr from the journal instead. `log.format` must be `json`, the default:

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
      - type: move
        from: attributes.msg
        to: body
```

and put `journald` in place of `filelog` in the logs pipeline. The collector's user must be able to read the journal (the `systemd-journal` group).

### Other backends

| Backend | Change |
|---|---|
| Any OTLP backend (Grafana Cloud, Honeycomb, Datadog, New Relic, Dynatrace, Elastic APM) | One `otlphttp` exporter, `endpoint: https://<their OTLP endpoint>` and `headers: {authorization: "Bearer ${env:OTLP_TOKEN}"}` as they say, in all three pipelines; for a backend that wants metrics pushed rather than scraped this sends the scraped metrics on as OTLP |
| Prometheus alone, no collector | Prometheus scrapes core itself, below; no traces or logs |
| Elasticsearch or OpenSearch, logs | Filebeat, below, rather than the collector |

**Prometheus alone** scrapes core as the collector does; start it with `--enable-feature=exemplar-storage` to keep the exemplars:

```yaml
scrape_configs:
  - job_name: kigumi
    scrape_protocols: [OpenMetricsText1.0.0, PrometheusText0.0.4]
    static_configs: [{targets: ["127.0.0.1:9100"]}]
    authorization: {credentials_file: /etc/prometheus/kigumi-metrics-token}
```

**Elastic and OpenSearch** take the Elastic Common Schema as it is. Set `log.file.schema: ecs` (and `format: json`), and Filebeat ships the files with no ingest pipeline; `trace.id` then matches the trace in Elastic APM, which takes core's spans over OTLP:

```yaml
filebeat.inputs:
  - type: filestream
    id: kigumi
    paths: [/var/log/kigumi/kigumi.log, /var/log/kigumi/access.log]
    parsers:
      - ndjson: {target: "", add_error_key: true}
output.elasticsearch:
  hosts: ["https://elasticsearch:9200"]
```

With `schema: ecs` the collector's `filelog` operators above do not apply: send the files through Filebeat, or point the operators at `@timestamp`, `log.level`, `message`, `trace.id` and `span.id`.

## Linking them in Grafana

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
        filterByTraceID: true
        spanStartTimeShift: -1m
        spanEndTimeShift: 1m
        customQuery: true
        query: '{service_name="kigumi"} | trace_id="$${__trace.traceId}"'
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
- **Metrics ↔ logs** share `plugin` and the route: filter both by `plugin="catalog"`, or a metric's `route` and an access line's `kigumi.route`.

`$$` is how Grafana's provisioning files write a literal `$`.

## Checking it works

| Look at | Expect |
|---|---|
| Tempo, search `service.name = kigumi` | Server spans named for core's routes (`GET /_kigumi/me`, `POST /_kigumi/cap/`) or a plugin's (`catalog GET /entities`); none for `/_kigumi/health` or `/_kigumi/metrics` |
| A trace of a page | The server span, and under it client spans named `<method> <plugin>`, such as `GET catalog` for the forward and one for each auth plugin core asked; a plugin's capability calls appear as server spans of the same trace |
| Prometheus, `kigumi_plugin_up` | 1 for each plugin; `kigumi_tracing_spans_failed_total` stays 0 |
| A latency panel with *Exemplars* on | Dots once traced requests came in |
| Loki, `{service_name="kigumi"} \|= "access"` | An access line for each request, sampled ones with `trace_id` |
| Core's log | No `cannot send spans to the collector`; `kigumi_log_write_errors_total` stays 0 |

When nothing arrives: tracing is on only with `telemetry.tracing.endpoint` (or `OTEL_EXPORTER_OTLP_ENDPOINT`) set and not `OTEL_SDK_DISABLED=true`; the scrape answers `401` without the token and `404` on core's own address when `server.metrics.listen` is set; and `filelog` reads only files its user may read (core makes them `0640`).
