# Logs

Core writes its log to stderr, as JSON lines. It includes the output of every plugin core runs, on lines with `plugin=<name>`.

**Under systemd, Docker or Kubernetes, you need nothing more.** They keep and rotate the log, and an agent can ship it from there.

For a terminal, `telemetry.log.format: text` is easier to read. To link each line to its trace in Grafana, see [Observability](../observability.md).

## Write log files

Set [`telemetry.log.file`](../configuration/telemetry.md#a-log-file) when an agent such as Filebeat or Splunk's forwarder reads files:

```yaml
telemetry:
  log:
    file:
      path: /var/log/kigumi/kigumi.log
```

Core then writes the same lines to the file too, with mode `0640`. The folder must exist, or core doesn't start. The file has its own `format` and `schema`; for Elastic, set `schema: ecs`.

### Rotate them with logrotate

Use `postrotate`, which tells core to open the file again. `copytruncate` can lose lines.

```
/var/log/kigumi/*.log {
    daily
    rotate 14
    compress
    delaycompress
    missingok
    notifempty
    postrotate
        systemctl kill -s HUP kigumi.service
    endscript
}
```

### Rotate them without logrotate

Set `telemetry.log.file.maxSize`, and `maxFiles` if you like. Core then rotates the file itself, to `<path>.1` up to `<path>.<maxFiles>`. This suits a container that shares its log folder with a Filebeat sidecar.

### Read them with Filebeat

```yaml
filebeat.inputs:
  - type: filestream
    id: kigumi
    paths: [/var/log/kigumi/kigumi.log, /var/log/kigumi/access.log]
    parsers:
      - ndjson: {target: "", add_error_key: true}
```

### When a file can't be written

Core keeps serving, for example when the disk is full. The lines still reach stderr, which reports the problem once a minute. `kigumi_log_write_errors_total` counts the lines the file lost. Core tries the file again with each line, so it heals once there is room.

## Access log

Core logs one `access` line for each request, its own and those it forwards to plugins. It shows who made the request, from where, its route, status, size and duration.

| Setting | What it does |
|---|---|
| `telemetry.log.access.mode` | `all`, `errors` (answers of 400 and up) or `off` |
| `telemetry.log.access.file` | Writes the access lines to this file alone, like nginx's `access.log`. Otherwise they go with the rest of the log |

Health checks and metrics scrapes are logged at debug level, and so are calls plugins make for themselves when they succeed.

**It names people.** It also has their addresses and browsers, as far as `audit.sourceIp` allows. Keep it only as long as your rules for personal data allow. See [Privacy](privacy.md).

**It isn't an audit trail.** Lines can be lost, as on a full disk. Use the [audit log](audit.md) for that.

## Log schema

`telemetry.log.schema` sets the field names on stderr, and `telemetry.log.file.schema` those in the files:

- **`otel`,** the default, uses OpenTelemetry's names, with kigumi's own under `kigumi.`.
- **`ecs`** uses the Elastic Common Schema's names, and adds `ecs.version` and `service.name: kigumi`. Filebeat and Elasticsearch take these lines as they are.

Both work with `json` and with `text`. Tests keep this table the same as the code.

| `otel` name | `ecs` name | Type | Meaning | In |
|---|---|---|---|---|
| `time` | `@timestamp` | time | When the line was written | all |
| `level` | `log.level` | string | `DEBUG`, `INFO`, `WARN` or `ERROR` (lower case in ECS) | all |
| `msg` | `message` | string | What happened: `access` for an access line | all |
| `plugin` | `kigumi.plugin` | string | The plugin the line is from. A field the plugin itself named `plugin` becomes `plugin_field` | plugin |
| `error` | `error.message` | string | What went wrong | errors |
| `request_id` | `http.request.id` | string | The request's id, the `X-Request-Id` that core answers with and sends to plugins. Plugins log it too | access, request |
| `trace_id` | `trace.id` | string | The trace, with tracing on | access, span |
| `span_id` | `span.id` | string | The span within it | access, span |
| `http.request.method` | `http.request.method` | string | `GET`, `POST` and so on | access |
| `url.path` | `url.path` | string | The path. Never the query, which may hold codes and tokens | access |
| `http.route` | `http.route` | string | Core's route pattern, such as `GET /_kigumi/me`, or `/` for a plugin's traffic | access |
| `kigumi.plugin` | `kigumi.plugin` | string | The plugin core forwarded the request to | access |
| `kigumi.route` | `kigumi.route` | string | That plugin's route, as its `X-Kigumi-Route` named it | access |
| `user.id` | `user.id` | string | Who made it: `user:default/alice`, `serviceaccount:default/deploy-bot`, or `plugin:default/<name>` or `plugin:<name>` for a plugin's own call. Absent when nobody is signed in | access |
| `client.address` | `client.address` | string | Where it came from, past [`server.trustedProxies`](../configuration/server.md#behind-a-proxy) | access |
| `http.response.status_code` | `http.response.status_code` | integer | The answer's status | access |
| `http.response.body.size` | `http.response.body.bytes` | integer | The bytes of the answer's body | access |
| `http.server.request.duration` | `event.duration` | number | How long the answer took, in seconds (nanoseconds in ECS) | access |
| `user_agent.original` | `user_agent.original` | string | The client's `User-Agent`, at most 256 bytes | access |

Other lines have fields of their own, such as `from` and `to` on `plugin status changed`. Those names are the same in both schemas.
