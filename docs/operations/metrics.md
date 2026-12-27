# Metrics

Core serves its own metrics and every plugin's at one address, in Prometheus's format. You scrape only core.

## Scrape them

1. In `kigumi.yml`, give the metrics an address of their own and a token:

   ```yaml
   telemetry:
     metrics:
       listen: 127.0.0.1:9100
       tokenFile: /etc/kigumi/metrics-token   # at least 16 characters
   ```

2. In Prometheus:

   ```yaml
   scrape_configs:
     - job_name: kigumi
       static_configs: [{targets: ["127.0.0.1:9100"]}]
       authorization: {credentials_file: /etc/prometheus/kigumi-token}   # the same token
   ```

   With `listen`, the metrics are at `/metrics` on that address, where Prometheus looks by default. Without it, they are at `/_kigumi/metrics` on core's own address.

3. Load the [alerts and the dashboard](monitoring.md#alerts-and-slos).

[Observability](../observability.md) shows how to scrape with a collector, and how to open a trace from a graph. Core can also [push its metrics](telemetry.md#logs-and-metrics-over-otlp).

### Keep them private

The metrics name every plugin, event type and route. Set `listen`, `tokenFile` or both. With neither, `GET /_kigumi/metrics` is open to anyone who can reach core, and core logs a warning when it starts.

### Limits on scraping

Each scrape reads every plugin's metrics, so core limits it:

- **Scrapes at the same time share one read** of the plugins. A second Prometheus or a collector costs the plugins nothing more.
- **More than 8 scrapes at once** get `429` with `Retry-After: 1`.
- **Wrong tokens:** an address that sends 10 within a minute gets `429` until it may try again. Core logs `too many wrong metrics tokens` once.

Behind a proxy, set `server.trustedProxies`. Without it, core can't tell scrapers apart, and doesn't limit wrong tokens.

`kigumi_rate_limited_total` counts the refusals.

## Core's metrics

A test keeps these tables the same as the code.

### Requests

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `kigumi_http_requests_total` | counter | `route`, `code` | Every request core took, including those it answered itself |
| `kigumi_http_request_duration_seconds` | histogram | `route` | How long core took to answer, without streams |
| `kigumi_requests_total` | counter | `plugin`, `route`, `code` | Requests core forwarded to plugins, without those it refused itself (`401`, `503` and so on) |
| `kigumi_request_duration_seconds` | histogram | `plugin`, `route` | How long forwarded requests took, without streams |
| `kigumi_cap_requests_total` | counter | `capability`, `caller`, `provider`, `code` | Capability calls that reached a provider. `caller` is a plugin or `browser` |
| `kigumi_rate_limited_total` | counter | `kind` | Requests refused by a rate limit |
| `kigumi_contract_violations_total` | counter | `plugin`, `document` | Plugin answers that break their contract (`server.contractCheck`) |

- **`route` in `kigumi_http_…`** is core's own pattern, such as `GET /_kigumi/me`, `/_kigumi/cap/` for capability calls, or `/` for plugin traffic.
- **`route` with a `plugin`** is the pattern the plugin named in `X-Kigumi-Route`, or empty if it named none. Core keeps 64 per plugin, and counts the rest as `other`.
- **`kind`** is `user`, `anonymous` or `webhook` for `server.rateLimit`. `metrics` is a scrape beyond 8 at once, and `metrics_token` is an address with too many wrong tokens.
- **`kigumi_cap_requests_total`** shows which plugin depends on which, as a service graph.

### Core's database

With [`database`](../configuration/database.md), core keeps sessions there. Plugins report their own use of it as `store_…`.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `kigumi_database_up` | gauge | | 1 while core can use its database, else 0 |
| `kigumi_database_listening` | gauge | | 1 while core hears of other replicas' changes at once. At 0 it finds them within 5 seconds |
| `kigumi_database_call_duration_seconds` | histogram | | How long core's calls take |
| `kigumi_database_failures_total` | counter | `reason` | Calls that failed: `unavailable` while the database is away, else `error` |
| `kigumi_replica_commands_total` | counter | `kind`, `state` | What this core had the other replicas do: `reload` or `restart`, and how each did, such as `done` or `timeout` |

Core's own state is also a metric, with or without a database:

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `kigumi_replicas` | gauge | `state` | [Replicas of core](high-availability.md) by state: `ready`, `notReady` or `missing`. Only with a database |
| `kigumi_core_condition` | gauge | `type`, `status`, `severity` | 1 for the current status of each of [core's conditions](monitoring.md#cores-conditions), 0 for the others. The audit log's are in `kigumi_audit_condition` |

Every replica reports the same for these two: use `max`, not `sum`.

### Permissions and sign-ins

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `kigumi_permission_withheld_total` | counter | `plugin` | Checks denied as `withheld`: the plugin acted for a user, but didn't declare the permission in its `delegation` |
| `kigumi_permission_undeclared_total` | counter | `plugin` | Checks denied as `undeclared-permission`: neither core, a contract nor a manifest declares the permission |
| `kigumi_auth_signins_total` | counter | `provider`, `result` | Sign-ins through auth plugins with `auth.sessions: core` |
| `kigumi_sessions_active` | gauge | | Sessions core keeps. Absent when no auth plugin keeps its sessions with core |

With [`database`](../configuration/database.md), every replica of core reports the same `kigumi_sessions_active`: use `max`, not `sum`.

Core logs each withheld and undeclared check. Both name the plugin that asked:

- **`withheld` rises after an upgrade:** the plugin's manifest no longer declares what it uses. Otherwise, the plugin tries to do more than it declared.
- **`undeclared-permission`:** a typo, or a missing declaration, in that plugin.

For `kigumi_auth_signins_total`, `result` is one of these:

- **`success`:** a session started.
- **`refused`:** core didn't accept the sign-in. Its identity was bad, or its ticket was expired, used or not the plugin's. In that last case, `provider` is `unknown`.
- **`error`:** core couldn't start a session, for example because the catalog or the session store was down.

Plugins that keep their own sessions count their own sign-ins.

### Plugins

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `kigumi_plugin_up` | gauge | `plugin` | 1 while the plugin is ready |
| `kigumi_plugin_status` | gauge | `plugin`, `status` | 1 for the plugin's [status](../plugins/health.md#see-it), 0 for the others |
| `kigumi_plugin_replicas` | gauge | `plugin`, `state` | [Replicas](../configuration/plugins.md#several-replicas) of a plugin that runs elsewhere, by state: `ready`, `notReady`, `unreachable` or `waiting` |
| `kigumi_plugin_condition` | gauge | `plugin`, `type`, `status`, `severity` | 1 for the current status of each condition the plugin reports, 0 for the others. At most 16 conditions a plugin |
| `kigumi_plugin_restarts_total` | counter | `plugin`, `reason` | Restarts of a plugin core runs: `Exited` (by itself), `LivenessFailed` (it didn't answer health checks) or `Requested` (someone asked) |
| `kigumi_plugin_cpu_seconds_total` | counter | `plugin` | [CPU](#plugins-cpu-and-memory) the plugin's process used since it last started, user and system |
| `kigumi_plugin_resident_memory_bytes` | gauge | `plugin` | [Memory](#plugins-cpu-and-memory) of the plugin's process |
| `kigumi_plugin_breaker_state` | gauge | `plugin`, `state` | 1 for the state of the plugin's circuit breaker, 0 for the others: `closed`, `open` or `half_open` |
| `kigumi_plugin_breaker_trips_total` | counter | `plugin` | Times the breaker opened |
| `kigumi_plugin_requests_refused_total` | counter | `plugin`, `reason` | Requests core answered `503` without calling the plugin: breaker `open`, or plugin `busy` |
| `kigumi_plugin_scrape_errors_total` | counter | `plugin` | Reads of the plugin's metrics that failed or took over 2 s |
| `kigumi_plugin_scrape_duration_seconds` | histogram | `plugin` | How long reading the plugin's metrics takes |
| `kigumi_plugin_scrape_dropped_total` | counter | `plugin`, `reason` | Series [core dropped](#plugins-own-metrics), each scrape |

- **`status` of a plugin** is `starting`, `ready`, `degraded`, `unhealthy` or `stopped`. `degraded` means that it answers, but no provider of a capability it requires is ready.
- **`status` of a condition** is `True`, `False` or `Unknown`. `severity` is how bad `False` is: `Error`, `Warning` or `Info`.
- **The breaker's state** appears once core has called the plugin. It stays `open` after the wait is over, until the next request tries the plugin again.

### Events

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `kigumi_events_published_total` | counter | `source`, `type` | Events this replica of core accepted |
| `kigumi_events_refused_total` | counter | `source`, `reason` | Publishes core refused |
| `kigumi_events_watchers` | gauge | `kind` | Open watch streams, by `plugin`, `user` or `admin` |
| `kigumi_events_window` | gauge | | Events core keeps for watchers to resume from |
| `kigumi_events_watcher_lag_max` | gauge | | How many versions the slowest watcher is behind |
| `kigumi_events_resource_version` | gauge | | The latest resource version |
| `kigumi_events_watchers_dropped_total` | counter | | Watchers dropped for being too far behind |
| `kigumi_events_gone_total` | counter | | Watches answered `410`, so the watcher listed everything again |

A publish is refused for one of these reasons:

- **`malformed`:** it isn't a list of events.
- **`invalid`:** an event is wrong, such as data that breaks its schema.
- **`not_declared`:** the plugin's manifest doesn't publish the type.
- **`rate_limited`:** the plugin publishes too fast.

### Audit log

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `kigumi_audit_events_total` | counter | `type`, `outcome` | Events written to the [audit log](audit.md), checkpoints included |
| `kigumi_audit_write_errors_total` | counter | | Failed writes, as on a full disk. The log takes no events until a write succeeds |
| `kigumi_audit_refused_total` | counter | | Events the log couldn't take, because it was failing, full (`audit.maxSize`) or too busy |
| `kigumi_audit_actions_refused_total` | counter | | Actions refused with `503 audit_unavailable`. Any is an incident: people can't act |
| `kigumi_audit_invalid_total` | counter | | Events not written because their type doesn't allow their data. A bug in core or a plugin |
| `kigumi_audit_write_seconds` | histogram | | How long a write took, including fsync. An action waits for its event |
| `kigumi_audit_log_bytes` | gauge | | Size of this instance's log on disk |
| `kigumi_audit_log_max_bytes` | gauge | | `audit.maxSize`, or 0 without a limit |
| `kigumi_audit_checkpoint_timestamp_seconds` | gauge | | When the last checkpoint was signed, in Unix seconds |
| `kigumi_audit_condition` | gauge | `type`, `status`, `severity` | 1 for the current status of each of [core's conditions](monitoring.md#cores-conditions), 0 for the others |
| `kigumi_audit_sink_events_total` | counter | `sink` | Events a sink took |
| `kigumi_audit_sink_errors_total` | counter | `sink` | Failed sends to a sink. Core sends the same events again |
| `kigumi_audit_sink_lag_events` | gauge | `sink` | Events a sink hasn't taken yet |
| `kigumi_audit_sink_delay_seconds` | gauge | `sink` | Age of the oldest event a sink hasn't taken, or 0. Alert on this one |
| `kigumi_audit_pruned_files_total` | counter | | Files deleted after `audit.retentionDays`, each after a `core.audit.prune` event |
| `kigumi_audit_pruned_bytes_total` | counter | | Bytes of the files deleted |
| `kigumi_audit_prune_blocked` | gauge | `reason` | 1 while files past their retention are kept |

`kigumi_audit_prune_blocked` has one of these reasons:

- **`hold`:** a legal hold covers one of their events.
- **`holds_unknown`:** core can't read the legal holds, as while its database is away. One may cover them.
- **`sink_behind`:** a sink hasn't taken them. Look into it if it lasts.
- **`unsigned`:** no checkpoint signs them yet.

### Telemetry

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `kigumi_tracing_spans_exported_total` | counter | | Spans sent to the collector |
| `kigumi_tracing_spans_failed_total` | counter | | Spans lost, because the collector didn't take them |
| `kigumi_log_records_exported_total` | counter | | Log lines sent to the collector |
| `kigumi_log_records_dropped_total` | counter | `reason` | Log lines not sent to the collector. They still reach stderr and the files |
| `kigumi_log_write_errors_total` | counter | `file` | Lines not written to a log file (`log` or `access`), as on a full disk. They still reach stderr |
| `kigumi_metrics_exports_total` | counter | | Times core sent its metrics to the collector |
| `kigumi_metrics_exports_failed_total` | counter | | Times the collector didn't take them. The next send has every metric again |

`reason` is `queue_full` when lines came faster than core could send them, and the oldest were dropped. It is `export_failed` when the collector didn't take them.

### Pages in the browser

These need [browser telemetry](telemetry.md#browser-telemetry). `plugin` is the plugin whose page it was.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `kigumi_browser_page_loads_total` | counter | `plugin` | Page loads |
| `kigumi_browser_web_vital_seconds` | histogram | `plugin`, `vital` | The web vitals `LCP`, `INP`, `FCP` and `TTFB` |
| `kigumi_browser_cls` | histogram | `plugin` | How much the layout shifted (CLS). Good is at most 0.1, poor is over 0.25 |
| `kigumi_browser_errors_total` | counter | `plugin`, `kind` | Script errors: an uncaught `error`, or an unhandled promise `rejection` |
| `kigumi_browser_received_total` | counter | `signal` | Spans (`traces`) and log records (`logs`) core accepted |
| `kigumi_browser_rejected_total` | counter | `reason` | Sends core refused |
| `kigumi_browser_dropped_total` | counter | `reason` | What core accepted but didn't pass on |

- **Web vitals:** the buckets include Google's limits for good and poor. A sampled page's values link to its trace.
- **Rejected** for `unauthenticated`, `cross_origin`, `too_large`, `rate_limited`, `malformed` or `unsupported_type`.
- **Dropped** because the queue was full (`queue_full`) or the collector refused (`export_failed`). Also dropped: records that aren't events pages send (`unknown_event`), and impossible values (`invalid`).

### Core itself

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `kigumi_build_info` | gauge | `version`, `goversion` | Always 1. Join on it to see which version answered |
| `kigumi_config_reloads_total` | counter | `result` | Reloads of kigumi.yml while core ran: `applied` or `rejected` |
| `kigumi_start_time_seconds` | gauge | | When core started, in Unix seconds. `time() - kigumi_start_time_seconds` is its uptime |

Core also serves the usual metrics of a Go service, so dashboards made for those work:

- **`go_*`:** goroutines, heap and garbage collection.
- **`process_*`:** CPU, memory, open file descriptors and their limit, and start time.

## Plugins' own metrics

Core adds a `plugin` label to each metric a plugin serves. Each plugin's README lists its own, such as `workflows_gate_answers_total`.

**Shared names.** One query on these covers every plugin that serves them:

| Metrics | What they measure | Served by |
|---|---|---|
| `http_client_request_duration_seconds` | Each call the plugin makes, to core or to an engine, identity provider or webhook | Plugins built on the Go SDK |
| `informer_*` | Its caches of the catalog or the events | The same |
| `controller_reconcile_*`, `workqueue_*` | Its controllers, named as in Kubernetes | The same |
| `store_*` | Its database: whether it can be used, its schema version, how long calls take or fail, and which jobs this replica does | Plugins that keep records |
| `tracing_spans_*` | The spans it sent or lost | The same |
| `workflow_runs_*` | Runs started by trigger, finished by result, how long they took, and how many are running | Every `workflow.v1` engine |
| `notify_channel_*` | Deliveries by result, and how long sending takes | Every `notify-channel.v1` channel |

The README of the SDK in [kigumi-plugins](https://kigumi.sadman.xyz/kigumi-plugins) lists them in full.

**How core reads them.** On each scrape, core reads every plugin that is ready or degraded and declares metrics in its manifest. It waits at most 2 seconds. A slow or failing plugin is counted and left out, and never fails core's answer.

**Replicas.** Core reads each [replica of a plugin](../configuration/plugins.md#several-replicas) and adds a `replica` label with its name. When core itself has replicas, only one of them serves the metrics of plugins that run elsewhere, so no series is counted twice.

**What core drops.** `kigumi_plugin_scrape_dropped_total` counts it by reason:

| Reason | What was dropped |
|---|---|
| `reserved` | A name starting with `kigumi_`, `go_`, `process_`, `promhttp_` or `scrape_` |
| `foreign` | A name with neither the plugin's prefix nor a shared one, such as another plugin's |
| `conflict` | A name that another plugin, earlier by name, serves as another type |
| `invalid` | A series given twice, or a bad label |
| `limit` | Everything past 2,000 series, or the plugin's own [limit](../configuration/plugins.md#a-plugins-own-telemetry) |

[Metrics and traces](../plugins/telemetry.md#metrics) has the rules for plugin authors.

## Plugins' CPU and memory

**Plugins core runs (`run:`).** Core measures them itself from `/proc` at each scrape, so the numbers hold for a plugin in any language, even a misbehaving one. This needs Linux, and counts only the plugin's own process, not those it starts.

**External plugins (`url:`).** Core can't see them, and drops their `process_*` metrics as reserved. Take the numbers from the platform they run on. On Kubernetes that is cAdvisor, which most Prometheus setups scrape already:

- `container_memory_working_set_bytes`, which the kubelet compares with the memory limit
- `container_cpu_usage_seconds_total`

To see them on kigumi's dashboard:

1. Name each plugin's container as the plugin is named in `kigumi.yml`, such as `catalog`.
2. Give the dashboard your Kubernetes namespace. While it is empty, the dashboard reads nothing from cAdvisor, so that it never mistakes another container for a plugin.

The CPU and memory panels then show core's numbers for the plugins it runs, and cAdvisor's for the others, summed over replicas.

`KigumiPluginMemory` only covers plugins core runs. For pods, set memory limits and use your platform's alerts.
