# Operations

Running kigumi: what to watch, what each failure looks like and how kigumi recovers from it, which limits are fixed, and what to alert on. How it works is [architecture.md](architecture.md#health-and-self-healing); every setting is [configuration.md](configuration.md); sending traces, metrics and logs to an OpenTelemetry Collector and Grafana is [observability.md](observability.md).

kigumi runs as one core process that starts and supervises its plugins on the same host. Everything below holds for that. Several cores behind a load balancer need a shared store; see [Single host and HA](#single-host-and-ha).

## Where to look

| What | Where | Who |
|---|---|---|
| Is kigumi up? | `GET /_kigumi/health`: `200` when every plugin is `ready`, else `503` with each plugin's status. For load balancers and uptime checks | anyone |
| Each plugin's status, since when, its conditions, restarts and circuit breaker | The **Status** page (user menu, help), `kigumi plugins status` (exits 1 when a plugin is not ready), `GET /_kigumi/status` | `core.status.read`; restarting a plugin there or with `kigumi plugins restart` needs `core.plugins.restart` too |
| Live events, who watches and how far behind | The **Events** page, `kigumi events watch --all`, `/_kigumi/events/watchers` | `core.events.watch` |
| What a plugin found on an entity | The entity's **Status** panel in the catalog (`entity-status.v1`) | who may read the entity |
| Numbers over time | `GET /_kigumi/metrics` (Prometheus), below | your scraper, with [`telemetry.metrics`](configuration.md) |
| What happened | Core's log, which carries every plugin's output, with `plugin=<name>`, on stderr and in [`telemetry.log.file`](#logs) | the host |
| Who called what | The access log: an `access` line for each request ([Logs](#logs)) | the host |
| Where one request went and what was slow | Its trace, by the `trace_id` on its log lines ([Tracing](#tracing)) | your tracing backend |

`core.status.read` only reads, so it is safe to grant beyond the admins: to an on-call or support group, or to everyone, so users can see for themselves whether a tool is down. The conditions' messages name hosts, repositories and services, which is why it is not everyone's by default. With permission-rbac:

```yaml
apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: status-viewer}
spec:
  permissions: [core.status.read]
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: everyone-sees-status}
spec:
  role: status-viewer
  subjects: ["*"]   # every person; or a group, such as group:default/support
```

Restarting stays with `core.plugins.restart`, a permission of its own, so whoever sees the status does not also restart plugins. The CLI holds the same line: `kigumi plugins status` needs `core.status.read`, and `kigumi plugins restart` needs `core.plugins.restart` and a token with `core:write` (`kigumi auth login --scope core:write`).

Core logs these when something breaks or heals: `plugin status changed` (with `from` and `to`), `plugin exited, restarting`, `plugin restart failed`, `plugin stopped answering its health checks; restarting it`, `plugin ignored SIGTERM, killing` and `plugin unreachable`. A refused request says why in its answer: `503 plugin_unavailable` (not ready, or its breaker is open, with `Retry-After`), `503 plugin_busy` (too many in flight), `502 plugin_unreachable` and `504 plugin_timeout`. A browser opening one of the plugin's pages (a `GET` outside `/api` that accepts HTML) gets the same status with a notice instead of the JSON: drawn in the UI shell, so the top bar, sidebar and user menu stay and the notice ("Docs is not available right now. Try again in a moment…") takes the page's place; as a plain page when the shell (the `ui.v1` provider) is down itself. A page a user may not open (`plugin.access`) gets its `403` notice the same way. Scripts and API clients get the JSON. Users see no more than that: what is wrong is on the Status page, for whoever holds `core.status.read`.

## Failures and recovery

| Failure | What you see | What kigumi does | You do |
|---|---|---|---|
| A plugin crashes | `plugin exited, restarting`; its routes answer `503 plugin_unavailable` briefly | Its supervisor starts it again, waiting 0.5 s, doubling to 30 s while it keeps crashing; the wait resets after it runs 60 s | Read its log lines before the crash if it keeps crashing |
| A plugin hangs (deadlock, stuck call) | Its health goes unanswered; `plugin stopped answering its health checks; restarting it`; `livenessRestarts` rises on the Status page | After 3 unanswered polls (2 s apart) once it was ready, or 30 while it starts, core ends it (SIGTERM, with SIGCONT so a stopped process acts on it at once; SIGKILL after 10 s) and its supervisor starts it again. A plugin core does not run (`url:`) is only logged | Nothing; look into it if `livenessRestarts` keeps rising |
| Someone restarts a plugin (`kigumi plugins restart`, or **Restart** on the Status page) | `plugin restart requested` with `audit` and who asked (`by`); `plugin restarting, as asked` | Its process ends gracefully and starts again at once, without backoff; its restart counts as `Requested`, which `KigumiPluginRestarting` leaves out | Nothing |
| A plugin is not ready (no config yet, a source down) | Its health answers `503`; status `unhealthy` with its conditions saying why | Its routes answer `503 plugin_unavailable`; core pushes its config again; nothing restarts | Read its conditions: they name the cause |
| A plugin fails requests | `kigumi_plugin_breaker_trips_total` rises; its breaker is `open` on the Status page | After 5 transport failures or `502`/`504` in a row, core answers its requests `503` at once for 5 s, doubling to 60 s, then lets one request through to try it | Fix what it depends on; it closes by itself |
| A plugin is slow or flooded | `503 plugin_busy`, `504 plugin_timeout` | At most 256 requests (and 2000 streams) in flight per plugin, so it cannot take core's connections from the others | Find what is slow; scale it when replicas are possible |
| A required provider is down (such as the catalog) | Plugins that require it show `degraded` | They keep serving what they can; their informers relist when it is back | Fix the provider |
| Events are lost or a watcher falls behind | `kigumi_events_gone_total`, `kigumi_events_watchers_dropped_total` rise | The watcher is told `410` and relists the owner's state; browsers reload what they show; everyone also resyncs on a timer | Nothing: events are hints. Raise `server.events.retention` if relists are frequent |
| Core restarts | Every plugin restarts with it; browsers reconnect | Events get a new epoch, so every watcher relists; plugins report their entity status again | Nothing |
| An entity status looks old | The panel says it may be out of date | The plugin reports again within 2 minutes, at once on a change | Check the plugin's own status if it stays |

Restarting needs `core.plugins.restart`, the same in the browser and from the command line: core checks it on every `POST /_kigumi/plugins/<name>/restart`, whoever calls. An API token from `kigumi auth login` is read-only unless it asked for `--scope core:write`, and a token given a permission list needs `core.plugins.restart` in it; the CLI says so when a token falls short. The Status page offers **Restart**, after a confirmation, only to users core says may (`restart` in `GET /_kigumi/status`), and only for the plugins core runs (`managed`).

Core runs on: one plugin down takes its pages and capabilities, never core or the others.

## Fixed limits

Not settings today; listed so you know what to expect.

| Limit | Value |
|---|---|
| Health poll | every 2 s, 5 s timeout |
| Restart after unanswered health checks | 3 polls once ready; 30 while starting |
| Supervisor restart backoff | 0.5 s, doubling to 30 s; reset after 60 s up; 10 s to stop before SIGKILL |
| Circuit breaker | opens after 5 failures in a row; open 5 s, doubling to 60 s; one probe request when half-open |
| Bulkhead | 256 requests and 2000 streams in flight per plugin |
| Connection to a plugin | 5 s to connect, 60 s for its answer to start |
| Event watchers | 10 per caller, 10,000 in all; a heartbeat every 25 s; a browser's stream ends after 10 minutes to check its user again; a watcher more than 256 events behind is dropped and relists |
| Event data | 16 KiB, 500 events a publish |
| Conditions in a health answer | 16 |
| Stopping kigumi (SIGTERM or Ctrl-C) | event streams, core's and those to plugins, end at once and their watchers reconnect to the next core; other requests get 10 s to finish, then the plugins 60 s to stop |

The event window and publish rate are settings: [`server.events`](configuration.md).

## Metrics

`GET /_kigumi/metrics` serves Prometheus metrics. They name every plugin, event type and route, so keep them from anyone but the scraper: serve them on an address of their own with `telemetry.metrics.listen` (as `/metrics` there), ask for a bearer token with `telemetry.metrics.tokenFile`, or both. With neither they are open to anyone who reaches core, and core warns when it starts.

Each scrape reads every plugin's metrics, so core guards it whatever the config: scrapes at the same time share one read of the plugins, so more scrapers (an HA pair of Prometheus, a collector) are not more calls to plugins; more than 8 scrapes at once are answered `429` with `Retry-After: 1` rather than queued; and with a token, an address that sent 10 wrong ones within a minute is answered `429` before its token is looked at, until it may try again, and core logs `too many wrong metrics tokens` once. Behind a proxy, set `server.trustedProxies` so core tells scrapers apart; without it, wrong tokens are not limited by address. Refusals count in `kigumi_rate_limited_total`.

Scraping them with a collector, and their exemplars in Grafana, is in [observability.md](observability.md). A test in core fails when core registers a metric this table does not list.

The plugins' own metrics come with them, each with a `plugin` label. Plugins built on the Go SDK of [kigumi-plugins](https://kigumi.sadman.xyz/kigumi-plugins) all serve the same set, named alike in every plugin so one query covers them all: `http_client_request_duration_seconds` for each call a plugin makes, to core or to an engine, IdP or webhook (OpenTelemetry's `http.client.request.duration`); `informer_*` for each cache it keeps of the catalog or the events; `controller_reconcile_*` and `workqueue_*` for its controllers, named as Kubernetes' are; and `tracing_spans_*`. The SDK's README lists them; each plugin's README lists its own, named after it, such as `workflows_gate_answers_total`. Engines and channels share names too: every workflow.v1 engine serves `workflow_runs_*` (started by trigger, finished by result, how long, how many running), and every notify-channel.v1 channel `notify_channel_*` (deliveries by result, how long sending takes).

```yaml
scrape_configs:
  - job_name: kigumi
    static_configs: [{targets: ["127.0.0.1:9100"]}]   # telemetry.metrics.listen
    authorization: {credentials_file: /etc/prometheus/kigumi-token}   # telemetry.metrics.tokenFile
```

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `kigumi_requests_total` | counter | `plugin`, `route`, `code` | Requests forwarded to plugins, by status code. `route` is the pattern the plugin named in `X-Kigumi-Route` (at most 64 a plugin, the rest `other`; `""` when it named none). Requests core refuses itself (401, 503 and so on) are not counted |
| `kigumi_request_duration_seconds` | histogram | `plugin`, `route` | How long forwarded requests take; streams, which stay open, are left out |
| `kigumi_http_requests_total` | counter | `route`, `code` | Every request core took, by core's own route pattern, such as `GET /_kigumi/me`, `/_kigumi/cap/` (capability calls) or `/` (plugin traffic), its own answers included |
| `kigumi_http_request_duration_seconds` | histogram | `route` | How long core took to answer, streams left out |
| `kigumi_cap_requests_total` | counter | `capability`, `caller`, `provider`, `code` | Capability calls that reached a provider: who called which capability of whom, the edges of the plugins' service graph. `caller` is a plugin or `browser` |
| `kigumi_rate_limited_total` | counter | `kind` (`user`, `anonymous`, `webhook`, `metrics`, `metrics_token`) | Requests refused over `server.rateLimit` (`user`, `anonymous`, `webhook`), scrapes beyond 8 at once (`metrics`), and scrapes from an address over its wrong tokens (`metrics_token`) |
| `kigumi_permission_withheld_total` | counter | `plugin` | Permission checks core denied with reason `withheld`: the plugin that called for the user does not take the permission (manifest or kigumi.yml `delegation`), counted by the plugin that asked. Core logs each. A rise after a plugin upgrade means its manifest no longer takes what it uses; otherwise a plugin trying more than it declared |
| `kigumi_permission_undeclared_total` | counter | `plugin` | Permission checks a plugin asked of a permission no one declares (core, a contract or a plugin's manifest), which core denied with reason `undeclared-permission` and logged: a typo or a missing declaration in that plugin |
| `kigumi_build_info` | gauge | `version`, `goversion` | 1, labelled with core's version and the Go it was built with: join on it to see which version answered |
| `kigumi_start_time_seconds` | gauge | | When core started, in Unix seconds; `time() - kigumi_start_time_seconds` is its uptime |
| `kigumi_plugin_up` | gauge | `plugin` | 1 while the plugin is ready |
| `kigumi_plugin_status` | gauge | `plugin`, `status` (`starting`, `ready`, `degraded`, `unhealthy`, `stopped`) | 1 for the plugin's status, 0 for the others, so `degraded` (it answers, and says something is wrong) is told from down |
| `kigumi_plugin_condition` | gauge | `plugin`, `type`, `status` (`True`, `False`, `Unknown`), `severity` (`Error`, `Warning`, `Info`: how bad `False` is) | 1 for the status of each condition the plugin reports in its health answer, such as notify-webhook's `Delivering`, 0 for the others; at most 16 conditions a plugin |
| `kigumi_plugin_restarts_total` | counter | `plugin`, `reason` (`Exited`, `LivenessFailed`, `Requested`) | Restarts of a managed plugin's process: it ended by itself, core ended it for not answering its health checks, or someone asked (`kigumi plugins restart`) |
| `kigumi_plugin_cpu_seconds_total` | counter | `plugin` | CPU a managed plugin's process has used, user and system, since it last started; read from `/proc` (Linux only), not counting processes it starts |
| `kigumi_plugin_resident_memory_bytes` | gauge | `plugin` | Resident memory of a managed plugin's process, from `/proc` (Linux only) |
| `kigumi_auth_signins_total` | counter | `provider`, `result` (`success`, `refused`, `error`) | Sign-ins of auth plugins with `auth.sessions: core`: a session started, core would not take it (a bad identity, or an expired, spent or foreign ticket, whose `provider` is `unknown`), or core could not (the catalog down, the session store failing). Plugins that keep their own sessions count their own |
| `kigumi_sessions_active` | gauge | | Sessions core keeps that are in force; absent when no auth plugin keeps its sessions with core |
| `kigumi_plugin_breaker_trips_total` | counter | `plugin` | Times a plugin's circuit breaker opened |
| `kigumi_plugin_requests_refused_total` | counter | `plugin`, `reason` (`open`, `busy`) | Requests core answered `503` without calling the plugin |
| `kigumi_plugin_breaker_state` | gauge | `plugin`, `state` (`closed`, `open`, `half_open`) | 1 for the state of the plugin's circuit breaker, 0 for the others, once core has called the plugin; an open breaker shows `open` until the next request after its cool-down tries the plugin again |
| `kigumi_contract_violations_total` | counter | `plugin`, `document` | Plugin answers that break their contracts (`server.contractCheck`) |
| `kigumi_events_published_total` | counter | `source`, `type` | Events the hub took |
| `kigumi_events_refused_total` | counter | `source`, `reason` | Publishes refused: `malformed` (not a list of events), `invalid` (such as data that breaks its schema), `not_declared` (a type the manifest does not publish), `rate_limited` |
| `kigumi_events_watchers` | gauge | `kind` (`plugin`, `user`, `admin`) | Open watch streams |
| `kigumi_events_window` | gauge | | Events in the hub's window |
| `kigumi_events_watcher_lag_max` | gauge | | The most versions any watcher is behind |
| `kigumi_events_resource_version` | gauge | | The latest resource version since core started |
| `kigumi_events_watchers_dropped_total` | counter | | Watchers dropped for falling too far behind |
| `kigumi_events_gone_total` | counter | | Watches answered `410`, so the watcher relisted |
| `kigumi_tracing_spans_exported_total` | counter | | Spans sent to the collector ([Tracing](#tracing)) |
| `kigumi_tracing_spans_failed_total` | counter | | Spans the collector did not take, and so lost |
| `kigumi_log_records_exported_total` | counter | | Log lines sent to the collector ([`telemetry.log.otlp`](#sending-logs-and-metrics-over-otlp)) |
| `kigumi_log_records_dropped_total` | counter | `reason` (`queue_full`, `export_failed`) | Log lines not sent to the collector: the oldest when lines came faster than they went, or those the collector did not take; they still reach stderr and the files |
| `kigumi_browser_web_vital_seconds` | histogram | `plugin`, `vital` (`LCP`, `INP`, `FCP`, `TTFB`) | Web vitals the UI's pages measured ([browser telemetry](#browser-telemetry)), by the plugin whose page it was; the buckets include Google's good and poor thresholds. A sampled page's carry its trace as an exemplar |
| `kigumi_browser_cls` | histogram | `plugin` | Cumulative layout shift pages measured: good at most 0.1, poor over 0.25 |
| `kigumi_browser_page_loads_total` | counter | `plugin` | Page loads pages reported |
| `kigumi_browser_errors_total` | counter | `plugin`, `kind` (`error`, `rejection`) | Script errors pages reported: uncaught errors and unhandled promise rejections |
| `kigumi_audit_events_total` | counter | `type`, `outcome` | Audit events written to the [audit log](#audit-log), checkpoints included |
| `kigumi_audit_write_errors_total` | counter | | Writes to the audit log that failed, as on a full disk; until one succeeds, the log takes no events |
| `kigumi_audit_refused_total` | counter | | Audit events the log could not take: failing, full (`audit.maxSize`) or too busy. With `audit.onFailure: refuse` their actions were refused |
| `kigumi_audit_actions_refused_total` | counter | | Actions core refused with `503 audit_unavailable` because the audit log could not take their event (`audit.onFailure: refuse`). Any is an incident: people cannot act |
| `kigumi_audit_invalid_total` | counter | | Audit events not written because their data was not what their type allows: a bug in core or a plugin |
| `kigumi_audit_log_bytes` | gauge | | The size of this instance's audit log on disk |
| `kigumi_audit_log_max_bytes` | gauge | | How much it may hold, `audit.maxSize`; 0 when it has no limit |
| `kigumi_audit_checkpoint_timestamp_seconds` | gauge | | When its last checkpoint was signed, in Unix seconds |
| `kigumi_audit_write_seconds` | histogram | | How long a write to the audit log took, fsync included; an action waits for its event |
| `kigumi_audit_sink_events_total` | counter | `sink` | Audit events a sink (`audit.sinks`) took |
| `kigumi_audit_sink_errors_total` | counter | `sink` | Sends to a sink that failed; core sends the same events again |
| `kigumi_audit_sink_lag_events` | gauge | `sink` | Audit events in the log a sink has not taken yet |
| `kigumi_audit_sink_delay_seconds` | gauge | `sink` | How long ago the oldest event a sink has not taken was written; 0 when it has them all. Alert on it |
| `kigumi_audit_pruned_files_total` | counter | | Audit log files deleted after `audit.retentionDays`, each after a `core.audit.prune` event |
| `kigumi_audit_pruned_bytes_total` | counter | | Bytes of the audit log files deleted after their retention |
| `kigumi_audit_condition` | gauge | `type`, `status`, `severity` | 1 for the status of each of the audit log's conditions, as `kigumi plugins status core` shows them (`AuditRecording`, `AuditSinksCurrent`, `AuditSigned`, `AuditPruning`), 0 for the others; `severity` is how bad `False` is |
| `kigumi_audit_prune_blocked` | gauge | `reason` | 1 while files past their retention are kept, by why: `hold` (a legal hold covers one of their events), `sink_behind` (a sink has not taken them) or `unsigned` (no checkpoint signs them yet). A sink behind for long is worth a look |
| `kigumi_browser_received_total` | counter | `signal` (`traces`, `logs`) | Spans and log records pages sent that core took |
| `kigumi_browser_rejected_total` | counter | `reason` (`unauthenticated`, `cross_origin`, `too_large`, `rate_limited`, `malformed`, `unsupported_type`) | Sends core refused |
| `kigumi_browser_dropped_total` | counter | `reason` (`queue_full`, `export_failed`, `unknown_event`, `invalid`) | What core took but did not pass on: sends that found the queue full or the collector refusing, and items that were no event pages send or held impossible values |
| `kigumi_metrics_exports_total` | counter | | Sends of the metrics to the collector ([`telemetry.metrics.otlp`](#sending-logs-and-metrics-over-otlp)) |
| `kigumi_metrics_exports_failed_total` | counter | | Sends the collector did not take; the next send has every metric again |
| `kigumi_log_write_errors_total` | counter | `file` (`log`, `access`) | Lines that could not be written to a log file, such as on a full disk; they still reach stderr ([Logs](#logs)) |
| `kigumi_plugin_scrape_errors_total` | counter | `plugin` | Reads of a plugin's own metrics that failed or took over 2 s; its metrics are missing from that answer |
| `kigumi_plugin_scrape_duration_seconds` | histogram | `plugin` | How long reading a plugin's own metrics takes |
| `kigumi_plugin_scrape_dropped_total` | counter | `plugin`, `reason` | A plugin's series core left out, each scrape: `reserved` (a name of a reserved family: `kigumi_`, which is core's, `go_`, `process_`, `promhttp_`, `scrape_`), `foreign` (neither the plugin's prefix nor a shared family's: another plugin's names, say), `conflict` (a name an earlier plugin, by name, serves as another type), `invalid` (a series given twice or a bad label), `limit` (past 2,000 series) |

Core also serves the Go runtime's `go_*` metrics (goroutines, heap, GC pauses) and its own process's `process_*` (CPU, resident memory, open file descriptors against their limit, start time), as every Go service does; dashboards built for those work unchanged.

A plugin whose manifest has `telemetry.metrics` serves its own at its `GET /_kigumi/metrics`; core reads every ready or degraded one's each time its own are read, at most 2 s each, and serves them with a `plugin` label added (a plugin's own `plugin` label becomes `exported_plugin`). A slow or failing plugin never fails core's answer: it is counted and left out. Each plugin's README lists its metrics. A plugin serves names starting its prefix (`telemetry.metrics.prefix`, else its name with `-` as `_`) and the shared families every plugin may serve, such as `http_client_` and `workflow_runs_`; core drops any other ([plugin development](plugin-development.md#metrics)). Go plugins use the SDK's `metrics` package, which names them so.

### Plugins' CPU and memory

Core measures the plugins it runs (`run:`) itself, from `/proc` at each scrape: `kigumi_plugin_cpu_seconds_total` and `kigumi_plugin_resident_memory_bytes`. A plugin has no say in them, so they hold for a plugin in any language and one that misbehaves. They need Linux, and count the plugin's own process, not those it starts.

A plugin core reaches by `url:` runs where core cannot see it, so core has no figures for it, and a plugin's own `process_*` metrics are dropped as reserved: a `kigumi_` metric is one core measured. Take them from the platform the plugin runs on. On Kubernetes that is cAdvisor, which the kubelet serves and kube-prometheus and most Prometheus setups scrape already: `container_memory_working_set_bytes` (what the kubelet compares with the container's memory limit) and `container_cpu_usage_seconds_total`. Name each plugin's container as the plugin is configured in core, such as `catalog`, and give the dashboard's Kubernetes namespace: its CPU and memory panels then show core's figure for a plugin core runs and cAdvisor's, summed over replicas, for the others. Left empty, the namespace reads nothing from cAdvisor, so a container of the same name elsewhere is never taken for a plugin. `KigumiPluginMemory` reads core's figure only; for pods, set memory limits and use the platform's alerts on them.

## Audit log

Core records who did what in its audit log: one JSON event per line, kinds and fields listed in [Audit events](audit-events.md). It is not a log of core's own: nothing is dropped to save space, and an action waits until its event is on disk.

What core records:

- **Sign-ins and sessions:** each sign-in (and whether it proved again who the user is), sign-out, ended or revoked session, and each session that ended by itself: idle, past its lifetime, or one of a user's oldest beyond `auth.sessions.maxPerUser`.
- **Actions:** each operation a contract marks `x-kigumi-audit` with `emitter: core`, such as restarting a plugin or starting a workflow run, whether it succeeded, failed or was denied, with who did it, through which plugin, and the request's id and trace.
- **Permission decisions:** every denial, and the grants of the permissions in `audit.sensitivePermissions`. Pages ask the same checks on every load, so the same decision (actor, permission, resource, answer, reason) is recorded once in 5 minutes. Checks asked together, as when a list is filtered to what the user may see, are one event per permission and answer, with how many there were (`data.checks`) and no resource.
- **Plugins refused:** a plugin calling a capability it does not require, or one reserved to core, once in 5 minutes for the same plugin, capability and reason.
- **Config:** each load of `kigumi.yml`, with its hash, the settings and plugins that changed since the last load, and the plugins core trusts to authenticate and decide permissions.

Who called from where is kept as `audit.sourceIp` says: the whole address (default), its network only (`truncated`), or nothing (`off`).

- **Where:** `audit.dir`, by default `<dataDir>/audit`, one directory per instance (`audit.instance`, the host name by default), files named by their first event's number. Give it a volume of its own.
- **Integrity:** each event holds the hash of the one before. Every `audit.checkpoint.every` events, every `audit.checkpoint.interval`, and as core starts and stops, core signs the chain with its Ed25519 key.
- **Checking it:** `kigumi audit verify` reads the log and exits 1 when an event was changed, removed or reordered, or a checkpoint is not signed by a key it trusts:

```sh
kigumi audit verify -c kigumi.yml                                  # audit.dir, with the keys it keeps
kigumi audit verify --key audit-key.pub /var/lib/kigumi/audit      # with your own copy of the public key
```

- **The key:** by default core makes one in `audit.dir` and keeps its public key under `keys/`. Whoever can write the log can then sign it again, so in production mount the key from a secret (`audit.signingKeyFile`) and keep a copy of its public key with whoever checks the log. A new key is a new file: keep the old public keys, the old checkpoints need them.
- **When it cannot write:** with `audit.onFailure: refuse` (the default), an action that must be recorded answers `503 audit_unavailable` while the log cannot take its event, so nothing happens unrecorded; each refusal counts in `kigumi_audit_actions_refused_total`. Core tries again every second and goes on once a write succeeds. `continue` lets actions go on unrecorded, counted in `kigumi_audit_refused_total`.
- **Changes to kigumi.yml:** each start and reload writes `core.config.load` with the file's hash and the settings and plugins that changed. Core's security and compliance settings come with their values, before and after, and all of them at the first load, so the trail shows, for example, `audit.retentionDays` lowered or `audit.onFailure` set to `continue`. Those are the `audit`, `auth` and `permissions` controls, `server.trustedProxies` and `server.contractCheck`; [audit-events.md](audit-events.md) lists them. Plugins' settings may hold secrets and are only named. Who changed the file is in your git history.
- **Ending access is never refused:** signing out, ending sessions and revoking them go ahead while the log cannot write, so nobody is kept signed in by a full disk. Their events are lost then, logged and counted as failed writes.
- **Full:** set `audit.maxSize` below the volume's size, so the log stops before the disk does, and `audit.retentionDays` so old files go.
- **Retention:** by default core keeps the whole log. With `audit.retentionDays: 400`, it deletes the oldest files once all three hold:
  - their events are older than 400 days;
  - every sink has taken them, so a copy is kept elsewhere first;
  - a checkpoint signs them.

  Core looks every 10 minutes, deletes from the oldest on, never the file it writes to, and first writes a `core.audit.prune` event saying which events go (their seqs and the last one's hash). `kigumi audit verify` then accepts that the log starts late, and says why; a log that starts late with no such event fails, as someone removed its start. Choose the days from what your auditors and your law ask for, such as a year for SOC 2 evidence; keep the copy in your sinks as long as you must, with their own retention (S3 Object Lock, your SIEM's).
- **Legal holds** keep the events they cover whatever `retentionDays` says, such as while a lawsuit or an investigation needs them: those of one person, on one entity or what it owned, of a type, of one action, in a time span, or with none of these, every event. They are placed through core's API, never in kigumi.yml, so they take effect at once, record who placed them and why, and keep a matter's name out of git:

  ```sh
  kigumi audit hold create --reason "Matter 114: contract dispute" --actor user:default/bob --from 2026-06-01 --review-by 2027-06-30
  kigumi audit hold list                                           # --all with the released
  kigumi audit hold release hold-3f2a91c0e1d2b4a5 --reason "Settled"
  ```

  - **Who:** `core.audit.hold.manage` places and releases them, from the Audit page or the CLI (a token with `core:write`); `core.audit.hold.read` only sees them. Grant them to legal or compliance; nobody has them by default.
  - **Recorded:** each placing and release is an event of the trail itself (`core.audit.hold.create`, `core.audit.hold.release`), with the reason, and is refused when the trail cannot record it. Holds are released, never deleted; they are kept in `<audit.dir>/holds.json`, which a backup of the audit directory takes.
  - **In the log:** core keeps the file holding the oldest event a hold covers, and every file after it, so the log stays one chain. A hold over old events can keep much: `kigumi_audit_prune_blocked{reason="hold"}` says so.
  - **In the sinks:** each batch brings the active holds (`log.holds` of [`audit-sink.v1`](../spec/capabilities/audit-sink.v1/openapi.yml)), and each change to them is an event, so a sink hears of it at once. The audit plugin keeps what they cover in its store, and shows them. A storage's own retention, such as S3 Object Lock, is set apart from them.
  - A hold only keeps more: it never shortens a retention, and releasing it lets the retention delete what it kept, unless another hold covers it.
- **A crash** in the middle of a write leaves part of an event at the end of the last file. It was never acknowledged, so the next start drops it and logs a warning.

### Audit sinks

The log on disk is the first copy. Sinks keep a second one away from the host, where whoever runs core cannot change it: object storage with a retention lock, a syslog server, a SIEM.

```yaml
plugins:
  - name: audit-sink-s3
    config: { bucket: kigumi-audit, objectLock: { mode: compliance, retainDays: 2555 } }
audit:
  sinks:
    - plugin: audit-sink-s3
      maxDelay: 30m
      batchWait: 1m
```

- **Which plugins:** those `audit.sinks` names, each a provider of `audit-sink.v1`. Core sends nothing to a provider it does not name, and logs a warning for it, so installing a plugin never sends it the trail.
- **What they get:** every event of the log, checkpoints included, in order, from the first, as the lines core wrote, with the public keys of the checkpoints. A sink can therefore be checked on its own, without core.
- **Delivery:** each sink has a cursor, kept in `<audit.dir>/<instance>/sinks/<plugin>.json`. A sink that is down or refuses falls behind and gets the same events again, a minute apart at most, until it takes them: an event is never skipped. After a crash a few events may come twice; the same instance and seq is the same event. One sink falling behind holds up neither the log nor the other sinks.
- **Stopping:** core stops the sinks after the other plugins, once the audit log has sent them what is left, the stop checkpoint included, without waiting for `batchWait`. It gives them 10 seconds; what a sink has not taken by then stays in the log and is sent when core starts again. Give core's shutdown that long, such as `terminationGracePeriodSeconds` on Kubernetes.
- **Falling behind:** `kigumi_audit_sink_lag_events` and `kigumi_audit_sink_delay_seconds` say how far. With `maxDelay` set, once the oldest event a sink has not taken is older, actions that must be recorded answer `503 audit_unavailable` until it catches up.
- **Starting a sink later** sends it the whole log from its first file. To start from now instead, write `{"seq": N}` to its cursor file before naming it, N being the last event's `emitter.seq`.
- **Moving old files away** (see Full) while a sink is behind them leaves it stuck, logging that the event is not in the log: wait until `kigumi_audit_sink_lag_events` is low.
- **Schema:** each sink of kigumi's sends events as core wrote them (`schema: kigumi`, the default) or as [OCSF](audit-events.md#ocsf-output) events (`schema: ocsf`). Keep the archive as core wrote it; send OCSF to tools that search.

### Sending to a SIEM

Most SIEMs and security data lakes take the Open Cybersecurity Schema Framework (OCSF). With `schema: ocsf` a sink sends each event as an OCSF 1.1.0 event:

```json
{"class_uid":3002,"class_name":"Authentication","activity_id":1,"type_uid":300201,"severity_id":2,"status_id":1,
 "time":1797674400000,"user":{"uid":"user:default/alice","name":"alice"},"metadata":{"version":"1.1.0","event_code":"core.session.signin",...},
 "unmapped":{"kigumi":{"schemaVersion":1,"id":"01J...","type":"core.session.signin",...,"hash":"sha256:..."}}}
```

- **Searching:** rules match on `class_uid`, `type_uid` and `status_id` as for any OCSF source; `metadata.event_code` is kigumi's type. [audit-events.md](audit-events.md#ocsf-output) has each class's mapping.
- **Nothing lost:** `unmapped.kigumi` is the event whole, as core wrote it. `kigumi audit verify` checks a file of OCSF events from it, so a SIEM's copy can be checked against the log.
- **Two copies, two schemas:** run a sink twice under two names, one for each, such as an S3 archive as core wrote it and an OCSF stream:

  ```yaml
  plugins:
    - name: audit-sink-s3
      config: { bucket: kigumi-audit, objectLock: { mode: compliance, retainDays: 2555 } }
    - name: audit-sink-s3-ocsf
      run: ./kigumi-plugins/audit-sink-s3/bin/audit-sink-s3
      config: { bucket: kigumi-audit-ocsf, schema: ocsf }
  audit:
    sinks:
      - plugin: audit-sink-s3
      - plugin: audit-sink-s3-ocsf
  ```

Where each SIEM takes them:

- **Splunk:** [audit-sink-http](https://kigumi.sadman.xyz/kigumi-plugins/audit-sink-http) with `format: splunk-hec` and `schema: ocsf`. Events arrive with sourcetype `kigumi:audit:ocsf`.
- **Amazon Security Lake:** audit-sink-s3 with `securityLake` writes Parquet OCSF events to three custom sources, one per class kigumi writes: Authentication (3002), Account Change (3001) and API Activity (6003). It writes as each source's provider role. Its README has the steps.
- **Athena and other data lakes:** audit-sink-s3 with `format: parquet`, one table per class, partitioned by `eventDay`.
- **Microsoft Sentinel:** it reads OCSF as JSON, with no OCSF parser of its own. Two ways in:
  - audit-sink-syslog to a Linux forwarder running the Azure Monitor Agent, into the `Syslog` table; parse the message with `parse_json`.
  - audit-sink-http with `format: jsonl` to a collector that has the Logs Ingestion API's credentials, such as Fluent Bit or Logstash, into a custom table. The sink sends a bearer token from a file; it does not get Microsoft Entra tokens itself.
- **Elastic, OpenSearch, Datadog:** audit-sink-http with their format and `schema: ocsf`.

### Searching it

The log is for keeping, not for searching. The [audit plugin](https://kigumi.sadman.xyz/kigumi-plugins) is a sink that keeps recent weeks in a store of its own and shows them on an **Audit** page and an **Audit** tab of catalog entities, checking each event's place in the chain as it arrives. The same is there from a terminal:

```sh
kigumi audit query --since 24h --type 'core.session.*'            # newest first
kigumi audit query --entity component:default/payments --json      # one event per line, for jq
kigumi audit tail --outcome denied                                 # as they are stored
kigumi audit export --bundle --from 2026-10-01T00:00:00Z --to 2027-01-01T00:00:00Z -o q4.tar.gz
```

Those with `audit.event.read` read every event; everyone else signed in, only what they did. Reading others' events, and every export, is itself recorded. A bundle holds every event of the range on to the checkpoint signing it, with the public keys: check it with your own copy of the key, `kigumi audit verify --key audit-key.pub audit/<instance>`.

### Privacy

The audit trail holds personal data: who did what, when, from which address. Privacy law, such as the GDPR, lets you keep it for security and for legal obligations, and asks you to keep no more than you need, for no longer than you need.

- **Where a person's data is**, and how long each copy keeps it:

  | Copy | What of a person | Kept |
  |---|---|---|
  | Core's audit log | Their ref, sessions, tokens, address and browser in each event | `audit.retentionDays`, longer under a legal hold |
  | Audit sinks | The same | Their own retention, such as S3 Object Lock |
  | The audit plugin's store | The same | Its retention rules |
  | Core's logs, the access log | Their ref; the address and browser as `audit.sourceIp` says | Your log system's retention |
  | Traces, metrics | Nothing of a person: spans carry no user, and browser telemetry drops one | |

- **Keep less:** `audit.sourceIp: truncated` keeps an address's network only, `off` no address and no browser. It applies to core's log lines and access log as to the trail.
- **Keep it shorter:** set each copy's retention to what your law asks; retention is the only thing that deletes events.
- **A person asks for their data** (GDPR Art. 15): everyone signed in can export what they did themselves, from the Audit page or with `kigumi audit export --mine`. Events others did about them can name those others, so answer those through your data protection officer, with an export of `--entity user:<namespace>/<name>`.
- **A person asks to be erased** (Art. 17): the law lets you keep the trail for your legal obligations and claims (Art. 17(3)), until its retention ends. Restrict them meanwhile (Art. 18): the audit plugin then shows them as a pseudonym in their events and in others' events about them, on the page, in searches and in exports.

  ```sh
  kigumi audit restriction create user:default/bob --reason "DSR-2026-042"
  kigumi audit restriction list
  ```

  - Nothing is changed or deleted, in the plugin's store, core's log or the sinks: the trail stays as core signed it, and `kigumi audit verify` checks it as before. The signed bundle for auditors keeps the originals, as the evidence the law keeps them for.
  - It needs `audit.restriction.manage`, which nobody has by default. Nobody may restrict their own events, so nobody hides their own actions from those who review them. Restricting and lifting are recorded, naming the person only by the pseudonym.
  - It covers events up to its cutoff, now by default, not later ones: a person still at work still shows in what they do. Erasure is usually refused while they work for you, for this reason.
  - The pseudonym is the same for the same person, so their actions can still be followed. It is a pseudonym, not anonymity: the originals are kept, and someone who guesses who it is could check their guess against the chain's hashes.
  - Text someone typed that names the person another way, such as a reason, is not changed.
- **Personal data that should not be there,** such as a secret or an ID number typed into a reason, cannot be taken out of a signed log. When a court or your data protection officer orders it, delete the files that hold it from core's log and the sinks, by hand, and keep a signed record of why: `kigumi audit verify` then shows where the chain breaks. There is no button for it, on purpose: an audit trail anyone can cut is not one.



## Logs

Core writes its log, with every managed plugin's lines (`plugin=<name>`), to stderr, as `telemetry.log.format` says: JSON by default, or text for a terminal. Under systemd, Docker or Kubernetes that is all you need: journald, the container runtime or the kubelet keep and rotate it, and an agent reading them ships it.

For hosts where an agent such as Filebeat or Splunk's forwarder reads files, set [`telemetry.log.file`](configuration.md): core then writes the same lines to that file too, in its own format and [schema](#log-schema) (JSON with OpenTelemetry's names by default; `schema: ecs` for Elastic), creating it with mode `0640`. Its directory must exist, or core does not start.

- **logrotate** moves the file and tells core to open it again; use `postrotate`, not `copytruncate`, which can lose lines:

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

- **Without logrotate**, as in a container whose log directory a Filebeat sidecar shares, set `telemetry.log.file.maxSize` (and `maxFiles`): core rotates the file itself to `<path>.1` … `<path>.<maxFiles>`.
- **Filebeat** reads the JSON lines as they are:

  ```yaml
  filebeat.inputs:
    - type: filestream
      id: kigumi
      paths: [/var/log/kigumi/kigumi.log, /var/log/kigumi/access.log]
      parsers:
        - ndjson: {target: "", add_error_key: true}
  ```

Shipping the files or the journal with an OpenTelemetry Collector, with each line's `trace_id` linking it to its trace, is in [observability.md](observability.md).

When a file cannot be written, such as on a full disk, core keeps serving: the lines still reach stderr, `kigumi_log_write_errors_total` counts those lost to the file, and stderr says so once a minute. Each write tries the file again, so it heals once there is room.

### Access log

Core logs an `access` line for each request it takes, its own endpoints and those it forwards to plugins, one line a request, with who made it, from where, its route, status, size and duration; its fields are in the [log schema](#log-schema). `telemetry.log.access.mode` is `all`, `errors` (answers of 400 and up) or `off`; health checks, metrics scrapes and plugins' own calls that succeed are logged at debug. With `telemetry.log.access.file` the access lines go to that file alone, as nginx's `access.log`; otherwise they go with the rest of the log.

The access log names people, and their addresses and browsers as `audit.sourceIp` keeps them (see [Privacy](#privacy)). Keep it as your rules for personal data say, such as rotating it out after a set time. It is for running kigumi, not an audit trail: lines can be lost, as on a full disk.

### Log schema

A line's fields are named as `telemetry.log.schema` (stderr) and `telemetry.log.file.schema` (the files) say: `otel`, the default, follows OpenTelemetry's semantic conventions, with kigumi's own under `kigumi.`; `ecs` names the same fields as the Elastic Common Schema does and adds `ecs.version` and `service.name: kigumi`, for Filebeat and Elasticsearch to take as they are. The schema is apart from the format: `json` or `text` either way. Tests fail when the access line has a field this table does not list, or `ecs` names one otherwise than it says.

| `otel` name | `ecs` name | Type | Meaning | In |
|---|---|---|---|---|
| `time` | `@timestamp` | time | When the line was written | all |
| `level` | `log.level` | string | `DEBUG`, `INFO`, `WARN` or `ERROR` (lower case in ECS) | all |
| `msg` | `message` | string | What happened: `access` for an access line | all |
| `plugin` | `kigumi.plugin` | string | The plugin a relayed line is from; a field the plugin itself named `plugin` becomes `plugin_field` | plugin |
| `error` | `error.message` | string | What went wrong | errors |
| `request_id` | `http.request.id` | string | The request's id: the `X-Request-Id` core sends plugins and answers with, which plugins log too | access, request |
| `trace_id` | `trace.id` | string | The trace, with tracing on | access, span |
| `span_id` | `span.id` | string | The span within it | access, span |
| `http.request.method` | `http.request.method` | string | `GET`, `POST` and so on | access |
| `url.path` | `url.path` | string | The path; never the query, which may hold codes and tokens | access |
| `http.route` | `http.route` | string | Core's route pattern, such as `GET /_kigumi/me`, or `/` for a plugin's traffic | access |
| `kigumi.plugin` | `kigumi.plugin` | string | The plugin core forwarded the request to | access |
| `kigumi.route` | `kigumi.route` | string | That plugin's route, as its `X-Kigumi-Route` named it | access |
| `user.id` | `user.id` | string | Who made it: `user:default/alice`, `serviceaccount:default/deploy-bot`, or `plugin:<name>` for a plugin's own call; absent for nobody signed in | access |
| `client.address` | `client.address` | string | Where it came from, past [`server.trustedProxies`](configuration.md) | access |
| `http.response.status_code` | `http.response.status_code` | integer | The answer's status | access |
| `http.response.body.size` | `http.response.body.bytes` | integer | The bytes of the answer's body | access |
| `http.server.request.duration` | `event.duration` | number | How long the answer took, in seconds (nanoseconds in ECS) | access |
| `user_agent.original` | `user_agent.original` | string | The client's `User-Agent`, at most 256 bytes | access |

Other lines carry fields of their own, such as `from` and `to` on `plugin status changed`; they keep their names in either schema.

## Sending logs and metrics over OTLP

Besides stderr, the files and the scrape, core can send its logs and metrics to an OpenTelemetry collector over OTLP/HTTP, as it sends its spans: set `telemetry.endpoint` once, and `telemetry.log.otlp` and `telemetry.metrics.otlp` to turn each on.

```yaml
telemetry:
  endpoint: http://otel-collector:4318   # also turns tracing on; tracing.enabled: false keeps it off
  log:
    otlp: {}                             # every line to /v1/logs
  metrics:
    otlp: {interval: 30s}                # every metric to /v1/metrics every 30s
```

- **Logs** are every line core logs: its own, the access lines and each managed plugin's. A plugin's own lines go as its service (`service.name: <plugin>`, `service.namespace: kigumi`, its version), as its spans do, so Loki or Elastic group them with its traces; core's lines, its lines about plugins included, go as `kigumi`. `trace_id` and `span_id` become the record's trace context rather than fields. Lines wait in a queue of 2048 and go in batches of up to 512 every second; when lines come faster than they go, the oldest are dropped and counted in `kigumi_log_records_dropped_total{reason="queue_full"}`, and a collector that does not take them loses them, counted with `reason="export_failed"` and logged once until it takes them again. Logging never waits on the collector, and stderr and the files have every line, so keep them as the durable record where lines must not be lost.
- **Metrics** are what the scrape serves, plugins' metrics included, read through OpenTelemetry's Prometheus bridge every `interval`: counters stay cumulative, and histograms keep their buckets and exemplars. A send reads the plugins as a scrape does, and shares the read with scrapes at the same time. The scrape stays as it is, so Prometheus and the collector can both take them while you move.
- **Where to**: each signal's own `endpoint`, else `telemetry.endpoint`, else `OTEL_EXPORTER_OTLP_<SIGNAL>_ENDPOINT` or `OTEL_EXPORTER_OTLP_ENDPOINT`; core does not start when a signal is on with none of them. Credentials, TLS and compression come from the `OTEL_EXPORTER_OTLP_*` variables, such as `OTEL_EXPORTER_OTLP_HEADERS`, which plugins are never given. Core sends what is left when it stops: the last metrics before its plugins stop, the last lines after.

## Tracing

With [`telemetry.tracing`](configuration.md) core sends OpenTelemetry spans over OTLP/HTTP to a collector: a server span for each request it serves, named for its route (`GET /_kigumi/me`, `POST /_kigumi/cap/`), or for a plugin's traffic for the route the plugin names in `X-Kigumi-Route` (`workflows GET /workflows/{namespace}/{name}/gate`, with `kigumi.route`; else `GET /`), and under it a client span for each call it makes to a plugin while serving it, such as asking the auth plugin who the caller is and forwarding to the plugin. Spans carry `kigumi.plugin`, `kigumi.request_id` and, for capability calls, `kigumi.capability` and `kigumi.caller`; the path but never the query, which may hold codes and tokens, and nothing about the user. Calls core makes on its own, such as health checks, are not traced, nor are `/_kigumi/health` and `/_kigumi/metrics`, which load balancers and scrapers poll all the time. The latency histograms carry the trace of a sampled request as an exemplar (served in the OpenMetrics format, which Prometheus asks for), so a slow bucket on a dashboard opens a trace that fell in it.

The plugin is told of its span in `traceparent`, so a plugin that traces continues the trace, and its own capability calls, sent with its `traceparent`, continue it through core to the provider. Core trusts trace context only from plugins, and from the UI's own pages while [browser telemetry](#browser-telemetry) is on: anyone else's `traceparent` is linked, not continued, so nobody outside picks core's trace ids or which of its traces are kept; behind a gateway that traces, set `trustIncoming`. `tracestate` from a caller is dropped and `baggage` is never passed on. With tracing off, a plugin's trace context still passes through core, and nobody else's.

### Plugins' own spans

A managed plugin sends its own spans to the same collector, as its own service, so a trace shows core, each plugin and the calls they make as one, and the collector's service graph shows `kigumi` calling each plugin. While `telemetry.tracing` is on, core gives each managed plugin the standard OpenTelemetry environment (its own `OTEL_*` variables never reach plugins otherwise):

| Variable | Value |
|---|---|
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `telemetry.tracing.endpoint`, or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` as core has it |
| `OTEL_EXPORTER_OTLP_PROTOCOL`, `OTEL_TRACES_EXPORTER` | `http/protobuf`, `otlp` |
| `OTEL_SERVICE_NAME` | the plugin's name |
| `OTEL_RESOURCE_ATTRIBUTES` | `service.namespace=kigumi`, `kigumi.plugin=<name>`, and core's own `OTEL_RESOURCE_ATTRIBUTES` but `service.*`, such as `deployment.environment.name` |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | `parentbased_traceidratio`, `plugins[].telemetry.tracing.sampleRatio` or `telemetry.tracing.sampleRatio`: a trace core started keeps core's choice; the ratio is for traces the plugin starts itself, such as its background work |
| `OTEL_PROPAGATORS` | `tracecontext`: no baggage, as core passes none on |
| `OTEL_EXPORTER_OTLP_CERTIFICATE`, `_COMPRESSION`, `_TIMEOUT` (and their `_TRACES_` forms) | as core has them |
| `OTEL_BSP_SCHEDULE_DELAY`, `_EXPORT_TIMEOUT`, `_MAX_QUEUE_SIZE`, `_MAX_EXPORT_BATCH_SIZE` | as core has them, so plugins batch their spans as core does |

Core never passes on `OTEL_EXPORTER_OTLP_HEADERS` or a client certificate and key, the collector's credentials: run a collector next to kigumi that needs none and forwards to the one that does, as is usual, or give one plugin its own with `plugins[].env` (`OTEL_EXPORTER_OTLP_HEADERS: ${CATALOG_OTLP_HEADERS}`, read from core's environment). `plugins[].telemetry.tracing.enabled: false` gives a plugin none of it; `plugins[].env` has the last word over every variable. An external plugin is given the same variables where it runs. A Go plugin calls `sdk/go/tracing`'s `Setup`, which makes `logs.Middleware` record a server span for each request, named for the route the plugin names (`GET /workflows/{namespace}/{name}`), `logs.Transport` a client span for each call, and `sdk/go/controller` a span for each reconcile (`reconcile <controller>`); spans the plugin cannot send are dropped and counted in `<plugin>_tracing_spans_failed_total`, and never slow it.

Core's log lines written while serving a request carry `trace_id` and `span_id`, also with tracing off when a plugin's trace is continued. `sampleRatio` keeps a share of new traces; a trace a plugin started keeps the plugin's choice. A collector that does not answer loses spans, counted in `kigumi_tracing_spans_failed_total` and logged at most once a minute as `cannot send spans to the collector`; requests are never slowed by it. Core sends what is left when it stops. A collector config and Grafana's links from traces to logs and metrics are in [observability.md](observability.md).

## Browser telemetry

With [`telemetry.browser`](configuration.md) the UI shell has every page, each plugin's too, tell what users see: how fast it drew and answered (the web vitals LCP, INP, CLS, FCP and TTFB), that it loaded, its uncaught script errors and unhandled promise rejections, and for `sampleRatio` of page loads its spans, the page load and each call it made to kigumi. The page sends them to core over OTLP/HTTP at `/_kigumi/telemetry/browser/v1/traces` and `/_kigumi/telemetry/browser/v1/logs`, same origin, so no content security policy or CORS changes; nothing is loaded from elsewhere.

Core is the gate:

- **Who**: only pages of this site (`Sec-Fetch-Site`, `Origin`) of signed-in users send, guests' only with `guests: true`; others get `401` and send nothing, as `/_kigumi/me` tells the shell. Each user sends within `rate` as well as `server.rateLimit` (`429`), at most 64 KiB at once (`413`).
- **What leaves the browser**: URLs lose their query and fragment, in attributes and in error messages alike; attributes that name the user (`enduser.*`, `user.*`) or carry request or response headers are left out, as are lists and maps; values are cut to 1 KiB, stack traces to 4 KiB. The resource is core's: `service.name: kigumi-browser`, `kigumi.plugin` (the plugin whose page it was, from the `Referer` core gets, never what the page says) and only the page's `session.id`, a random id per browser tab, `user_agent.original`, `browser.*` and `telemetry.sdk.*`. Log records other than the three events are dropped. No user is named anywhere: who sent what is not kept.
- **Privacy**: a browser that sends Global Privacy Control sends nothing; the feature is off until set. Keep the collector's copy under the same access rules as the access log.
- **Metrics**: core counts the events as the `kigumi_browser_*` metrics above, by plugin, from every page load, so the vitals and error rates are whole while spans are sampled. Prometheus needs nothing more: the dashboard's Browser row and the alerts work from core's metrics alone.
- **On to the collector**: what core keeps goes to `endpoint` (else `telemetry.endpoint`, else `OTEL_EXPORTER_OTLP_ENDPOINT`) with `OTEL_EXPORTER_OTLP_HEADERS`, as protobuf. A queue of 64 sends stands between: when it is full, or the collector refuses, the send is dropped and counted in `kigumi_browser_dropped_total`, logged at most once a minute. Pages never wait on the collector. With no endpoint core only counts.

**One trace, browser to plugin.** A sampled page load sends `traceparent` on its calls to kigumi's origin only, and core continues it (`Sec-Fetch-Site: same-origin`): the page's click, core's span and the plugin's are one trace. An unsampled page sends none, and core samples its calls as any other's. A caller forging the header only picks its own trace's id. Script errors are log records carrying the page's trace, so an error opens the trace it happened in, and that trace the server's log lines; a vital's exemplar opens the trace of a page that measured it.

## Health notifications

Admins hear of problems two ways:

- **Prometheus and Alertmanager,** with the [alerts](#alerts-and-slos) below. For a kigumi with an operations team and its pager.
- **kigumi's own notifications,** with the [notifications plugin](https://kigumi.sadman.xyz/kigumi-plugins)'s `platformHealth.routes`: it reads `/_kigumi/status` and tells the groups you name when a plugin or core has a problem for two minutes, again while it lasts, and when it is well again. For a kigumi without Prometheus, or for the teams that own a plugin.

Both start from the same place: what core sees of each plugin, the conditions each plugin reports of itself, and core's own conditions, all on the Status page and in `kigumi plugins status`:

| Core's condition | `False` when | Severity |
|---|---|---|
| `AuditRecording` | The audit log cannot write (`WriteFailed`) or holds `audit.maxSize` (`Full`); over 80% of it (`NearlyFull`) | Error; Warning when nearly full |
| `AuditSinksCurrent` | A sink has not taken events for 5 minutes, or half its `maxDelay` (`Behind`); past its `maxDelay`, when core takes no events (`PastMaxDelay`) | Warning; Error past `maxDelay` |
| `AuditSigned` | Events have waited twice `audit.checkpointInterval`, 5 minutes at least, for a checkpoint (`CheckpointLate`) | Warning |
| `AuditPruning` | Files past `audit.retentionDays` are kept: by a legal hold (`Held`), a sink behind (`SinkBehind`) or no checkpoint (`Unsigned`) | Info when held; else Warning |

A condition's severity says how bad `False` is: `Error`, `Warning`, or `Info` for one that is no problem, such as files a legal hold keeps. Neither alerts nor notifications tell of `Info`.

## Alerts and SLOs

[`monitoring/prometheus/kigumi-rules.yml`](../monitoring/prometheus/kigumi-rules.yml) holds kigumi's alerts and SLOs as Prometheus rules; load it as it is (`rule_files:`). Every alert has a `severity`: `page` wakes someone, as when users are affected, and `ticket` waits for working hours, as when a cause shows before users feel it. Each alert's `runbook` annotation names its runbook below; prefix it with where you publish these docs. [`monitoring/grafana/kigumi.json`](../monitoring/grafana/kigumi.json) is a Grafana dashboard of the same metrics: import it and pick the Prometheus. Tests check every rule and panel against the metrics core and the plugins serve, and against a running kigumi, so they never name a metric that is not there.

The SLOs are over 30 days, for core as a whole (`job`) and for each plugin's traffic (`plugin`): 99.9% of answers not a `5xx`, and 99% within 1 s. A `5xx` core answers itself, a plugin not ready or its breaker open, counts against core's; streams are counted but not timed. Recording rules keep the ratios over each window, as `job:kigumi_http_requests_errors:ratio_rate1h` and `plugin:kigumi_requests_slow:ratio_rate6h`, and the burn-rate alerts read them with a long window to be sure and a short one to stop once it is over, as in Google's SRE workbook. Each tier carries `long_window` and `short_window` labels, so its alerts stay apart in Alertmanager and say which fired. For other objectives, change the budgets in the file: `0.001` for availability, `0.01` for latency.

With [browser telemetry](#browser-telemetry) one more, for each plugin's pages: 90% of page loads draw their largest content within 2.5 s (LCP, Google's "good"), as `plugin:kigumi_browser_lcp_slow:ratio_rate6h`. A 10% budget cannot burn 14.4 times over, so its tiers start at 6 times, and all open tickets: slow pages hurt, but nobody is woken for them. Change `0.1` in the file for another objective.

### KigumiPluginDown

A plugin has not been ready for 5 minutes, so its pages and the capabilities it provides fail. Severity: page. Look at: `kigumi plugins status` (or the admin status page) shows its status, conditions and last restart; a managed plugin's log says why it ended; an external one, its own host.

### KigumiPluginDegraded

A plugin answers but says, in its health answer, that something is wrong. Severity: ticket. Look at: Its conditions on `kigumi plugins status` say what; the next runbooks of its conditions apply.

### KigumiPluginConditionFalse

A condition a plugin reports of itself has been `False` for 15 minutes, other than one of severity `Info`. A health condition says what is well (`Synced`, `Configured`), so `False` is the problem. Severity: ticket. Look at: The condition's reason and message on `kigumi plugins status`; the plugin's README says what each of its conditions means.

### KigumiPluginRestarting

A managed plugin keeps ending: `Exited` by itself, or `LivenessFailed`, ended by core for not answering its health checks. Severity: ticket. Look at: Its log before each restart; for `LivenessFailed`, whether it is stuck or starved (`kigumi_plugin_cpu_seconds_total`).

### KigumiPluginMemory

A plugin holds over 1 GB. Severity: ticket. Look at: Whether it grows without end (a leak) or with its data; its README says what it keeps in memory.

### KigumiPluginFlapping

A plugin's breaker keeps opening: it fails requests in a row, recovers, and fails again. Severity: ticket. Look at: Its log and its `5xx` answers in `kigumi_requests_total`; often a dependency it calls (`KigumiPluginUpstreamErrors`).

### KigumiPluginBreakerOpen

Core has stopped calling a plugin, answering `503` for it, after failures in a row; it tries again after a cool-down. Severity: ticket. Look at: Why the plugin fails (`KigumiPluginFlapping`); the breaker closes by itself once a call works.

### KigumiPluginBusy

Core refuses requests to a plugin because 256 are in flight. Severity: ticket. Look at: Whether the plugin is slow (`p95` by plugin on the dashboard) or flooded (its request rate).

### KigumiPluginMetricsMissing

Core cannot read a plugin's metrics, or drops some: `foreign` or `reserved` are names not the plugin's to serve, `limit` past its series, `conflict` a name another plugin serves as another type. Severity: ticket. Look at: Core's log names the plugin and the first name dropped; [plugin development](plugin-development.md#metrics) says which names a plugin serves.

### KigumiContractViolations

A plugin answers outside its contract (`document`). Severity: ticket. Look at: Core's log has the call and what did not match; the plugin needs fixing, or its contract a version that allows the answer.

### KigumiCapabilityErrors

One plugin's calls to a capability another provides keep failing. Severity: ticket. Look at: The provider's log and status; the caller acts on what it last had or fails closed, as its README says.

### KigumiSignInsFailing

Most sign-ins through a provider fail. Severity: ticket. Look at: Core's log for the sign-in; for OIDC, the provider's availability and its client secret; `auth_oidc_callbacks_total` by result says where they fail.

### KigumiFileDescriptors

Core has used over 80% of its file descriptors. Severity: ticket. Look at: raise `LimitNOFILE` in core's unit; look for a plugin that holds streams open.

### KigumiEventsRelisting

Watchers keep falling out of the event window and list everything again. Severity: ticket. Look at: Raise `server.events.retention`, or find the slow plugin by `kigumi_events_watcher_lag_max`.

### KigumiTracingLost

Core cannot send spans to the collector. Severity: ticket. Look at: The collector's availability and `telemetry.tracing.endpoint`.

### KigumiTelemetryLost

Core cannot send its log records or metrics to the collector. Severity: ticket. Look at: The collector and `telemetry.endpoint`; `reason` says whether the queue was full or the export failed.

### KigumiPluginUpstreamErrors

Over 10% of a plugin's calls to a host fail. Severity: ticket. Look at: That host (`server_address`); the plugin's README says what it calls and what it does without it.

### KigumiPluginCacheStale

A plugin's informer is not watching core's events, or has not listed for an hour, so it acts on what it last saw. Severity: ticket. Look at: Core's event hub and the plugin's log; it lists again by itself once it reaches core.

### KigumiPluginReconcileErrors

A plugin's controller keeps failing to reconcile. Severity: ticket. Look at: The plugin's log names the object and the error; the object's Status panel may say more.

### KigumiWorkflowRunsFailing

Over 20% of the runs a workflow engine finished failed. Severity: ticket. Look at: The failed runs on the Workflows page and in the engine (Dagu); often one Workflow.

### KigumiCatalogSourceDown

A catalog source has not answered well for 15 minutes; the catalog keeps serving its last good documents. Severity: ticket. Look at: The source plugin's log and status, and what it reads (a repository, a feed).

### KigumiGitSourceStale

catalog-source-git has not fetched its repository for an hour, so the catalog serves an old commit. Severity: ticket. Look at: Its log: the remote, its credentials, the network.

### KigumiPolicyReloadRejected

permission-rbac rejected a policy change; the policies before it stay in force. Severity: ticket. Look at: permission-rbac's log names the problems; `permission_rbac_last_reload_success_timestamp_seconds` says when the policies in force were loaded.

### KigumiNotificationsStuck

A delivery has waited over 30 minutes: its channel is down or refusing. Notifications can carry security warnings, such as a leaked token, so this pages. Severity: page. Look at: The channel plugin's status and log (notify-email's mail server, notify-webhook's receiver).

### KigumiAuditNotRecording

Core's audit log cannot write: the disk failed or filled, or the log holds `audit.maxSize`. With `audit.onFailure: refuse` core refuses every action it should record; with `keep`, those actions go unrecorded. Severity: page. Look at: `kigumi plugins status core` (the reason and message), the disk under `audit.dir`, and core's log for `audit events not written`. Free space or raise `audit.maxSize`; the log writes again on its own, within a second.

### KigumiAuditLogFilling

The audit log holds over 80% of `audit.maxSize`. Past it, it takes no events. Severity: ticket. Look at: `kigumi_audit_log_bytes` against `kigumi_audit_log_max_bytes`, `kigumi_audit_prune_blocked` (a hold or a sink keeping old files), and `audit.retentionDays`. Raise `audit.maxSize`, or let the files go: release holds no longer needed, fix the sink.

### KigumiAuditActionsRefused

Core refused actions, `503 audit_unavailable`, because its audit log could not take their events (`audit.onFailure: refuse`). People cannot do what they came to do. Severity: page. Look at: `kigumi plugins status core`: `AuditRecording` (the log cannot write) or `AuditSinksCurrent` (a sink past its `maxDelay`).

### KigumiAuditSinkBehind

An audit sink has not taken events for 10 minutes, or half its `maxDelay`. Past its `maxDelay` core takes no more events. Until it catches up, the log keeps every file it has not taken. Severity: ticket. Look at: `kigumi plugins status core` names the sink and its last error; then the sink plugin's status and log, and what it sends to (the bucket, the syslog server, the endpoint).

### KigumiAuditUnsigned

Events have waited longer than twice `audit.checkpointInterval` (five minutes at least) for a checkpoint to sign them, so `kigumi audit verify` cannot yet tell they are whole. Severity: ticket. Look at: core's log for `audit checkpoint not written`, and the signing key (`audit.keyFile`).

### KigumiAuditPruneBlocked

Files past `audit.retentionDays` have been kept for a day because a sink has not taken them or no checkpoint signs them. A legal hold keeping them is no problem and does not alert. Severity: ticket. Look at: `kigumi_audit_prune_blocked`, then KigumiAuditSinkBehind or KigumiAuditUnsigned, whichever says why.

### KigumiAuditChainBroken

The audit plugin found events that do not link to the one before, or a checkpoint that does not verify: events were changed, removed or forged on the way, or in core's log. Severity: page. Look at: the Audit page's status, which names the first event; check core's log itself with `kigumi audit verify audit/<instance>`. Treat it as a security incident: place a legal hold, keep copies of the log and the sinks, and find who could write to them.

### KigumiPasswordGuessing

Failed sign-ins at auth-basic are high, or an address was locked out: someone may be guessing passwords. Severity: page. Look at: auth-basic's log names the addresses and users; block the addresses upstream, and move people to single sign-on.

### KigumiTokenExchangeAbuse

A CI platform's token was exchanged a second time (`replay`), or a token of the issuer that lacks its locked claims, such as another organisation's, was sent (`issuer_claims`): a job never does either by mistake, so someone may hold a stolen platform token or be probing. Severity: page. Look at: auth-token's log (`token exchange refused`) names the issuer, the token's subject and claims; on the service account's page, **CI jobs** shows what was exchanged. Revoke the account's CI tokens there, and tighten its trust rule (pin ids and a protected environment, see auth-token's README).

### KigumiTokenIssuerUnavailable

auth-token cannot read a CI platform's discovery document or keys, so its jobs cannot get tokens. Severity: ticket. Look at: auth-token's log for the fetch error; whether the platform is down, the network or a proxy blocks it, or its certificate no longer chains to a CA kigumi trusts (`caFile`).

### KigumiDiagramsSaturated

Diagrams are refused as busy or time out. Severity: ticket. Look at: Whether one diagram is too big (its page) or many are asked for at once; diagram-d2 draws half as many at once as there are CPUs.

### KigumiAvailabilityBudgetBurn

Core answers too many `5xx`: at this rate, the 30-day budget of 0.1% runs out early. It pages when 2% of it burns in an hour or 5% in 6 hours, and opens a ticket when 10% burns in a day or in 3 days. Severity: page and ticket. Look at: Which plugin (`KigumiPluginAvailabilityBudgetBurn`, the dashboard's 5xx ratio), then its own alerts.

### KigumiLatencyBudgetBurn

Too many of core's answers take over 1 s, burning the 1% budget, at the same rates. Severity: page and ticket. Look at: Which plugin is slow (`p95` by plugin), then its traces.

### KigumiPluginAvailabilityBudgetBurn

One plugin's traffic burns its own 0.1% budget of `5xx`. Severity: page and ticket. Look at: That plugin's alerts and log; its owners.

### KigumiBrowserSlowInteraction

A plugin's pages answer clicks and keys slowly for users: three in four interactions show their result within 500 ms only for the rest (INP p75, Google's "poor"). Severity: ticket. Look at: The Browser row of the dashboard, then sampled page traces of that plugin (`service.name: kigumi-browser`, `kigumi.plugin`): long tasks in the page, or slow calls to the plugin.

### KigumiBrowserErrors

A plugin's pages throw script errors, uncaught or unhandled rejections, on over one load in ten. Severity: ticket. Look at: The `browser.error` log records of `kigumi-browser` in your log backend, by `kigumi.plugin`, with their message and stack; a sampled one opens its trace. Often a new version of the plugin.

### KigumiBrowserTelemetryDropped

Core takes the pages' telemetry but cannot pass it on: its queue to the collector is full, or the collector refuses (`kigumi_browser_dropped_total` by `reason`). The metrics are whole; the collector's copy is not. Severity: ticket. Look at: Core's log, `could not send browser telemetry to the collector`, and the collector's health and `telemetry.browser.endpoint`.

### KigumiBrowserLoadBudgetBurn

Too many of a plugin's page loads take over 2.5 s to draw their largest content, burning the 10% budget of the LCP SLO. Severity: ticket. Look at: LCP p75 by plugin on the dashboard, then sampled page-load traces: slow calls the page waits on, a bigger bundle, or a slow network for some users (`browser.*` on the resource).

### KigumiPluginLatencyBudgetBurn

One plugin's traffic burns its own 1% budget of answers over 1 s. Severity: page and ticket. Look at: Its slow routes (`kigumi_request_duration_seconds` by route) and their traces.

Tune the thresholds to your traffic. Also alert on `/_kigumi/health` from outside the host, which catches the host and core themselves.

## Trusting plugins

kigumi limits what a plugin may do through kigumi; the operating system limits what its process may do on the host. Both matter.

**What kigumi enforces for every plugin, however it runs:**

- Its own bearer token, and an identity per call: as the person it calls for, or as itself (`plugin:default/<name>`, or its `plugins[].serviceAccount`) when it calls for no one. Identity tokens last 5 minutes and work only for the plugin they were signed for.
- Only the capabilities its manifest requires or uses.
- For a person, only the contract permissions it declares (`delegation`; set `permissions.delegation: declared` so one that declares nothing takes nothing). For itself, only what the policies that name it grant.
- No say in the facts a policy judges: the permission provider reads the entities a check is about from the catalog.
- Its pages' UI extensions sandboxed in other plugins' pages (`plugins[].isolation`: `kit` or `frame`, never `native`).

**What a managed plugin (`run:`) shares with core:** its process runs as core's operating-system user on core's host, and can read and write whatever that user can: every other plugin's data directory (`<server.dataDir>/<name>/`, such as an auth plugin's keys or stored tokens), core's files and `kigumi.yml`, and core's network. `0700` data directories keep out other users, not other plugins. So run a plugin as a managed one only if you trust it as much as core: in practice, the plugins you build and review.

**Run any other plugin as an external one (`url:`), isolated by the platform:**

The plugin images do this out of the box ([Running in containers](containers.md)): non-root, read-only, health checked with `-probe`, the token from a file (`KIGUMI_TOKEN_FILE`).

- Its own container or pod, as a non-root user, with a read-only root filesystem and its own volume for its data; never a volume of core's or another plugin's.
- `tokenFile:` from a secret mounted into core only; the plugin gets its copy from its own secret.
- A network policy that lets core reach it, lets it reach core, and lets out only the hosts it needs.
- `permissions.delegation: declared`, and a `plugins[].delegation` that narrows its manifest to what you checked it needs.
- No `serviceAccount`, or one granted only what it needs; check what its policies allow with the Status page's Access column and `permission_rbac_plugin_decisions_total`.
- `isolation: frame` until you trust its UI, and never `native`.

**The trust root** (`trustRoot: true`: the auth, permission and catalog providers) is beyond policy by its nature and holds the keys to every identity and decision: run it as part of core, managed or in core's own pod, and change it only through reviewed configuration. Its calls are not scoped even where they need not be, such as an auth plugin sending a notification: a trust-root plugin can already decide who anyone is, what they may do, or what the catalog says, so scoping its other calls would take nothing from one that is compromised. Keep the trust root small instead: a feature that does not need to be in it belongs in a plugin of its own.

## Backup and restore

Core keeps its audit trail in `audit.dir` (`<dataDir>/audit` by default), and its sessions in one file, below the table. Each plugin's own files are in its data directory; what each keeps, and whether to back it up, is in the plugins' [backup guide](https://kigumi.sadman.xyz/kigumi-plugins).

| File in `audit.dir` | Holds | Back up | If lost |
|---|---|---|---|
| `<instance>/*.jsonl` | The audit log | Yes, or rely on your [sinks](#audit-sinks) as the copy away from the host | Its events are only in the sinks and backups; see Restoring below |
| `<instance>/sinks/<plugin>.json` | How far each sink has taken the log | With the log | Each sink gets the whole log again, which a sink takes as duplicates |
| `checkpoint.key` | The key core signs the chain with, when `audit.signingKeyFile` is not set | Apart, as a secret; better, mount it from your secret store with `audit.signingKeyFile` | Core makes a new one; old checkpoints still verify with the public keys |
| `keys/*.pem` | Every public key the chain was signed with | Yes, and give a copy to whoever checks the log | Old checkpoints cannot be checked without your own copy |
| `holds.json` | Legal holds, placed and released | Yes | Retention may delete what holds kept; place them again at once |
| `config-state.json` | The settings last loaded, for the changes the next `core.config.load` records | With the log | The next load records every setting, as at a first start |

Core also keeps `<dataDir>/kigumi/sessions.json`, when it keeps sessions: the sessions, and what it knows of each user, such as when they were last active and the time zone they chose. Back it up with the rest of the data directory; when it is lost, everyone signs in again, API tokens wait for their owners to sign in, and people choose their time zone again. Rate limits and events live in memory.

- **Taking a backup:** copy the whole directory while core runs. Core only appends to the log and writes every other file to a temporary one first, so a copy holds no half-written file, at most a last event cut short, which the next start drops. Take it with the plugins' data directories, at the same time.
- **Checking a backup:** `kigumi audit verify --key audit-key.pub <backup>/audit/<instance>` must pass, as for the live log.

### Restoring

A chain only grows. Restoring an older log under the same name would make core write new events with numbers it already gave others, which the sinks have.

1. Stop core.
2. Put the directory back with its modes: directories `0700`, files `0600`.
3. If the log lost events the sinks have, which is likely after any loss, start core under a new `audit.instance`, such as `kigumi-1-r1`, so it starts a new chain. The old one stays whole in the sinks and the backup, and `kigumi audit verify` checks each apart.
4. Start core and check `kigumi status`: core's conditions say whether the log records, the sinks take it and checkpoints sign it.
5. Record why in your incident ticket: the new chain's first event is the start, and the old instance's last event in the sinks is where it ended.

Restored under the same name by mistake, the audit plugin says so: its `ChainIntact` goes `False` with "a different event with this seq was received before", and `KigumiAuditChainBroken` fires. Stop core, give it a new `audit.instance` and start it again. The events written in between are in core's log under the old name; keep that directory as evidence.

## Single host and HA

Today every piece of shared state lives in core's memory or on its disk: sessions, rate limits, the event window, entity status in the catalog. That is right for one host, and core restarting is covered above: plugins come back, watchers relist, status is reported again.

Running several cores, for high availability, will need a Redis-compatible store (Valkey, Redis or Dragonfly) for what must be shared: sessions, rate limits, the event window (as a Redis Stream) and leases, so that a background job such as resuming a paused schedule runs on one replica only. Lasting data, such as API tokens, would go to a database rather than Redis. While that store is down, rate limits let requests through, background jobs wait and pages poll. It is not built yet.
