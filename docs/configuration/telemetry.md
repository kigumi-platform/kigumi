# Telemetry options

The `telemetry` section: where core's logs, metrics and traces go, and those of its plugins. Logs go to stderr and metrics to `/_kigumi/metrics` without any setup.

To send all three to an [OpenTelemetry](https://opentelemetry.io) collector:

```yaml
telemetry:
  endpoint: http://otel-collector:4318
  log:
    otlp: {enabled: true}
  metrics:
    listen: 127.0.0.1:9100
    otlp: {enabled: true}
```

[Observability](../observability.md) sets up the collector and Grafana step by step.

## The collector

| Key | Default | Meaning |
|---|---|---|
| `telemetry.endpoint` | none | The collector's OTLP/HTTP address, for each of logs, metrics, traces and browser monitoring that has no `endpoint` of its own. |

- **It turns tracing on,** unless `telemetry.tracing.enabled` is `false`. Logs, metrics and browser monitoring are sent only when you turn them on.
- **Core adds the path,** such as `/v1/logs`. Give the address without it.
- **Credentials** go in the environment variable `OTEL_EXPORTER_OTLP_HEADERS`, never in the file.

If neither `telemetry.endpoint` nor an `endpoint` of its own is set, core uses the standard variables:

| For | Core uses |
|---|---|
| Logs | `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT`, else `OTEL_EXPORTER_OTLP_ENDPOINT` |
| Metrics | `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT`, else `OTEL_EXPORTER_OTLP_ENDPOINT` |
| Traces | `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`, else `OTEL_EXPORTER_OTLP_ENDPOINT` |
| Browser monitoring | `OTEL_EXPORTER_OTLP_ENDPOINT` |

Core doesn't start if you turn on `log.otlp` or `metrics.otlp` and no address is set anywhere.

## Logs

```yaml
telemetry:
  log:
    level: info
    format: json
    schema: otel
    file:
      path: /var/log/kigumi/kigumi.log
      format: json
      schema: ecs
      maxSize: 100MB
      maxFiles: 10
    access:
      mode: all
      file: /var/log/kigumi/access.log
    otlp:
      enabled: true
      endpoint: http://otel-collector:4318
```

| Key | Default | Meaning |
|---|---|---|
| `telemetry.log` | | Core's log lines, and those of its plugins. Always on stderr. |
| `telemetry.log.level` | `info` | `debug`, `info`, `warn` or `error`. Plugins that core runs get it as `KIGUMI_LOG_LEVEL`. |
| `telemetry.log.format` | `json` | `json`, or `text`, which is easier to read in a terminal. |
| `telemetry.log.schema` | `otel` | The names of the fields: OpenTelemetry's (`otel`) or the Elastic Common Schema's (`ecs`). |
| `telemetry.log.file` | | [A log file](#a-log-file) as well as stderr. |
| `telemetry.log.access` | | [The access log](#the-access-log). |
| `telemetry.log.otlp` | off | [Send the lines to a collector](#sending-logs-to-a-collector) as well. |

For one run at another level, use `kigumi run --log-level debug`. For one plugin, use [`plugins[].telemetry.log`](plugins.md#a-plugins-own-telemetry).

`format` and `schema` are for stderr. Any format goes with any schema. The [log schema](../operations/logs.md) lists the fields.

### A log file

Use this when an agent such as Filebeat or Splunk's forwarder reads files. The file gets every line, plugins' lines too.

| Key | Default | Meaning |
|---|---|---|
| `telemetry.log.file.path` | none | The file. Its folder must exist, or core doesn't start. |
| `telemetry.log.file.format` | `json` | `json` or `text`, whatever stderr has. |
| `telemetry.log.file.schema` | `otel` | `otel` or `ecs`, whatever stderr has. |
| `telemetry.log.file.maxSize` | none | Rotate the file at this size, `1MB` to `100GB`. |
| `telemetry.log.file.maxFiles` | `10` | How many rotated files to keep, 1 to 1000. Needs `maxSize`. |

- **For Filebeat and Elasticsearch,** use `ecs` with `json`. They take the lines as they are.
- **With logrotate,** leave `maxSize` unset. Have `postrotate` send `kill -HUP <core>`, so that core opens the new file.
- **Without logrotate,** set `maxSize`. The file becomes `<path>.1`, older ones move up, and the oldest is removed. This rotates the access log's file too.
- Core creates the file with mode `0640`. A relative path starts from the config file's folder.
- `K`, `M` and `G` are powers of 1024, with or without the `B`.

### The access log

One line, `access`, for each request core takes. It has who made it and from where, the method, path, route, status, size, duration, request id and trace. It never has the query string.

| Key | Default | Meaning |
|---|---|---|
| `telemetry.log.access.mode` | `all` | `all`, `errors` (answers of 400 and up) or `off`. |
| `telemetry.log.access.file` | none | A file for these lines alone, formatted and rotated as `telemetry.log.file` is. |

Without `file`, the lines go with the rest of the log.

- **It names people and addresses.** Keep it only as long as your rules for personal data allow. [`audit.sourceIp`](audit.md#addresses) can shorten the addresses or leave them out.
- **Behind a proxy,** set [`server.trustedProxies`](server.md#behind-a-proxy) to get the caller's address.
- Health checks, metrics scrapes, and calls plugins make for themselves are at `debug` level when they succeed.

### Sending logs to a collector

| Key | Default | Meaning |
|---|---|---|
| `telemetry.log.otlp.enabled` | `true` | `false` stops sending and keeps the other settings. |
| `telemetry.log.otlp.endpoint` | `telemetry.endpoint` | Another [collector](#the-collector) for logs. Lines go to `/v1/logs`. |

A plugin's lines are sent under its own name (`service.name: <plugin>`), as its traces are. The trace and span ids go along.

A collector that is down never holds core up. Lines wait in a queue of 2048, and the oldest are dropped when it is full. So keep stderr or the files as your lasting record. See [Telemetry](../operations/telemetry.md).

## Metrics

```yaml
telemetry:
  metrics:
    listen: 127.0.0.1:9100
    tokenFile: metrics-token
    otlp:
      enabled: true
      endpoint: http://otel-collector:4318
      interval: 60s
```

| Key | Default | Meaning |
|---|---|---|
| `telemetry.metrics` | | Core's [Prometheus metrics](../operations/metrics.md), and those of its plugins. |
| `telemetry.metrics.listen` | none | An address of their own, as `host:port`. Not the same as `server.listen`. |
| `telemetry.metrics.tokenFile` | none | A file with the bearer token a scraper must send, at least 16 characters. |
| `telemetry.metrics.otlp` | off | Send the metrics to a collector as well. |
| `telemetry.metrics.otlp.enabled` | `true` | `false` stops sending and keeps the other settings. |
| `telemetry.metrics.otlp.endpoint` | `telemetry.endpoint` | Another [collector](#the-collector) for metrics. They go to `/v1/metrics`. |
| `telemetry.metrics.otlp.interval` | `60s` | How often to send, `10s` to `1h`. |

To send, core reads the plugins' metrics as a scrape does. A send and a scrape at the same time share one read.

### Who may read the metrics

The metrics name every plugin, event type and route, and how busy each one is. Without `listen` or `tokenFile`, anyone who reaches core can read them at `/_kigumi/metrics`, and core logs a warning when it starts. In production, set one or both:

- **`listen`** serves them at `/metrics` and `/_kigumi/metrics` on that address, and nothing else. Choose one only your scraper reaches. On core's own address they are then `404`.
- **`tokenFile`** makes the scraper send `Authorization: Bearer <token>`. Without it, the answer is `401`. In Prometheus, set `authorization: {credentials_file: ...}`. Core reads the file when it starts, and drops spaces and line ends around the token.

## Tracing

```yaml
telemetry:
  tracing:
    enabled: true
    endpoint: http://otel-collector:4318
    sampleRatio: 0.2
    trustIncoming: false
```

| Key | Default | Meaning |
|---|---|---|
| `telemetry.tracing` | | A span for each request core serves and each call it makes to a plugin. |
| `telemetry.tracing.enabled` | `true` | `false` keeps tracing off, for example when `telemetry.endpoint` is for logs only. |
| `telemetry.tracing.endpoint` | `telemetry.endpoint` | Another [collector](#the-collector) for traces. Spans go to `/v1/traces`. |
| `telemetry.tracing.sampleRatio` | `1` | The share of new traces to keep, 0 to 1. A trace a plugin started keeps that plugin's choice. |
| `telemetry.tracing.trustIncoming` | `false` | Continue [callers' traces](#traces-from-outside). |

Tracing is on as soon as there is an address, in the file or in the variables. `OTEL_SDK_DISABLED=true` turns it off.

The other `OTEL_EXPORTER_OTLP_*` variables work too. `OTEL_SERVICE_NAME` and `OTEL_RESOURCE_ATTRIBUTES` name the service, which is `kigumi` by default.

Core passes the trace on to plugins in the W3C `traceparent` header. See [Telemetry](../operations/telemetry.md) for what the spans hold.

### Traces from outside

By default, core continues only traces that plugins started. A request from anyone else starts a new trace, linked to theirs. This way callers can't choose core's trace ids, or which traces are kept.

Set `trustIncoming: true` behind a gateway that traces.

With [browser monitoring](#browser-monitoring) on, a request from one of the UI's own pages also continues the page's trace.

## Browser monitoring

This measures what users see. The UI's pages send core how fast they load and respond (web vitals), script errors, and traces for a share of page loads. It is off until you add the section:

```yaml
telemetry:
  browser:
    enabled: true
    endpoint: http://otel-collector:4318
    sampleRatio: 0.1
    guests: false
    rate:
      perMinute: 60
      burst: 30
```

| Key | Default | Meaning |
|---|---|---|
| `telemetry.browser` | off | Browser monitoring. |
| `telemetry.browser.enabled` | `true` | `false` turns it off and keeps the other settings. |
| `telemetry.browser.endpoint` | `telemetry.endpoint` | Another [collector](#the-collector). Spans go to `/v1/traces`, errors and web vitals to `/v1/logs`. |
| `telemetry.browser.sampleRatio` | `0.1` | The share of page loads that send spans, 0 to 1. Their calls continue in core's trace. |
| `telemetry.browser.guests` | `false` | `true`: guests' pages send too. Otherwise they get `401`. |
| `telemetry.browser.rate` | | How often each user's pages may send, on top of [`server.rateLimit`](server.md#rate-limits). Over it, they get `429`. |
| `telemetry.browser.rate.perMinute` | `60` | Sends a minute on average, 0 to 1000000. `0` is no limit. A page sends a few. |
| `telemetry.browser.rate.burst` | half of `perMinute` | Sends at once, 1 to 100000. |

- **Every page sends web vitals and errors,** whatever `sampleRatio` is, so the metrics are complete.
- **Core counts them** as `kigumi_browser_*` metrics. Without a collector, that is all it does with them.
- **Privacy:** core names the plugin whose page it was, but no user. It cuts query strings and fragments from addresses. Browsers with Global Privacy Control on send nothing.

Pages send to `/_kigumi/telemetry/browser/v1/traces` and `/_kigumi/telemetry/browser/v1/logs` on core. See [Telemetry](../operations/telemetry.md) for how to read the results.
