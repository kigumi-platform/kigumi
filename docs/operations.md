# Operations

Running kigumi: what to watch, what each failure looks like and how kigumi recovers from it, which limits are fixed, and what to alert on. How it works is [architecture.md](architecture.md#health-and-self-healing); every setting is [configuration.md](configuration.md).

kigumi runs as one core process that starts and supervises its plugins on the same host. Everything below holds for that. Several cores behind a load balancer need a shared store; see [Single host and HA](#single-host-and-ha).

## Where to look

| What | Where | Who |
|---|---|---|
| Is kigumi up? | `GET /_kigumi/health`: `200` when every plugin is `ready`, else `503` with each plugin's status. For load balancers and uptime checks | anyone |
| Each plugin's status, since when, its conditions, restarts and circuit breaker | The **Status** page (user menu, admin), `kigumi status` (exits 1 when a plugin is not ready), `GET /_kigumi/status` | `core.status.read` |
| Live events, who watches and how far behind | The **Events** page, `kigumi events watch --all`, `/_kigumi/events/watchers` | `core.events.watch` |
| What a plugin found on an entity | The entity's **Status** panel in the catalog (`entity-status.v1`) | who may read the entity |
| Numbers over time | `GET /_kigumi/metrics` (Prometheus), below | your scraper, with [`server.metrics`](configuration.md) |
| What happened | Core's log, which carries every plugin's output, with `plugin=<name>` | the host |
| Where one request went and what was slow | Its trace, by the `trace_id` on its log lines ([Tracing](#tracing)) | your tracing backend |

Core logs these when something breaks or heals: `plugin status changed` (with `from` and `to`), `plugin exited, restarting`, `plugin restart failed`, `plugin stopped answering its health checks; restarting it`, `plugin ignored SIGTERM, killing` and `plugin unreachable`. A refused request says why in its answer: `503 plugin_unavailable` (not ready, or its breaker is open, with `Retry-After`), `503 plugin_busy` (too many in flight) and `504 plugin_timeout`.

## Failures and recovery

| Failure | What you see | What kigumi does | You do |
|---|---|---|---|
| A plugin crashes | `plugin exited, restarting`; its routes answer `503 plugin_unavailable` briefly | Its supervisor starts it again, waiting 0.5 s, doubling to 30 s while it keeps crashing; the wait resets after it runs 60 s | Read its log lines before the crash if it keeps crashing |
| A plugin hangs (deadlock, stuck call) | Its health goes unanswered; `plugin stopped answering its health checks; restarting it`; `livenessRestarts` rises on the Status page | After 3 unanswered polls (2 s apart) once it was ready, or 30 while it starts, core ends it (SIGTERM, SIGKILL after 10 s) and its supervisor starts it again. A plugin core does not run (`url:`) is only logged | Nothing; look into it if `livenessRestarts` keeps rising |
| A plugin is not ready (no config yet, a source down) | Its health answers `503`; status `unhealthy` with its conditions saying why | Its routes answer `503 plugin_unavailable`; core pushes its config again; nothing restarts | Read its conditions: they name the cause |
| A plugin fails requests | `kigumi_plugin_breaker_trips_total` rises; its breaker is `open` on the Status page | After 5 transport failures or `502`/`504` in a row, core answers its requests `503` at once for 5 s, doubling to 60 s, then lets one request through to try it | Fix what it depends on; it closes by itself |
| A plugin is slow or flooded | `503 plugin_busy`, `504 plugin_timeout` | At most 256 requests (and 2000 streams) in flight per plugin, so it cannot take core's connections from the others | Find what is slow; scale it when replicas are possible |
| A required provider is down (such as the catalog) | Plugins that require it show `degraded` | They keep serving what they can; their informers relist when it is back | Fix the provider |
| Events are lost or a watcher falls behind | `kigumi_events_gone_total`, `kigumi_events_watchers_dropped_total` rise | The watcher is told `410` and relists the owner's state; browsers reload what they show; everyone also resyncs on a timer | Nothing: events are hints. Raise `server.events.retention` if relists are frequent |
| Core restarts | Every plugin restarts with it; browsers reconnect | Events get a new epoch, so every watcher relists; plugins report their entity status again | Nothing |
| An entity status looks old | The panel says it may be out of date | The plugin reports again within 2 minutes, at once on a change | Check the plugin's own status if it stays |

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

The event window and publish rate are settings: [`server.events`](configuration.md).

## Metrics

`GET /_kigumi/metrics` serves Prometheus metrics. They name every plugin, event type and route, so keep them from anyone but the scraper: serve them on an address of their own with `server.metrics.listen` (as `/metrics` there), ask for a bearer token with `server.metrics.tokenFile`, or both. With neither they are open to anyone who reaches core, and core warns when it starts. A test in core fails when core registers a metric this table does not list.

```yaml
scrape_configs:
  - job_name: kigumi
    static_configs: [{targets: ["127.0.0.1:9100"]}]   # server.metrics.listen
    authorization: {credentials_file: /etc/prometheus/kigumi-token}   # server.metrics.tokenFile
```

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `kigumi_requests_total` | counter | `plugin`, `route`, `code` | Requests forwarded to plugins, by status code. `route` is the pattern the plugin named in `X-Kigumi-Route` (at most 64 a plugin, the rest `other`; `""` when it named none). Requests core refuses itself (401, 503 and so on) are not counted |
| `kigumi_request_duration_seconds` | histogram | `plugin`, `route` | How long forwarded requests take; streams, which stay open, are left out |
| `kigumi_http_requests_total` | counter | `route`, `code` | Every request core took, by core's own route pattern, such as `GET /_kigumi/me`, `/_kigumi/cap/` (capability calls) or `/` (plugin traffic), its own answers included |
| `kigumi_http_request_duration_seconds` | histogram | `route` | How long core took to answer, streams left out |
| `kigumi_cap_requests_total` | counter | `capability`, `caller`, `provider`, `code` | Capability calls that reached a provider: who called which capability of whom, the edges of the plugins' service graph. `caller` is a plugin or `browser` |
| `kigumi_rate_limited_total` | counter | `kind` (`user`, `anonymous`) | Requests refused over `server.rateLimit` |
| `kigumi_plugin_up` | gauge | `plugin` | 1 while the plugin is ready |
| `kigumi_plugin_breaker_trips_total` | counter | `plugin` | Times a plugin's circuit breaker opened |
| `kigumi_plugin_requests_refused_total` | counter | `plugin`, `reason` (`open`, `busy`) | Requests core answered `503` without calling the plugin |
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
| `kigumi_plugin_scrape_errors_total` | counter | `plugin` | Reads of a plugin's own metrics that failed or took over 2 s; its metrics are missing from that answer |
| `kigumi_plugin_scrape_duration_seconds` | histogram | `plugin` | How long reading a plugin's own metrics takes |
| `kigumi_plugin_scrape_dropped_total` | counter | `plugin`, `reason` | A plugin's series core left out, each scrape: `reserved` (a `kigumi_` name), `conflict` (a name an earlier plugin, by name, serves as another type), `invalid` (a series given twice or a bad label), `limit` (past 2,000 series) |

A plugin whose manifest says `metrics: true` serves its own at its `GET /_kigumi/metrics`; core reads every ready or degraded one's each time its own are read, at most 2 s each, and serves them with a `plugin` label added (a plugin's own `plugin` label becomes `exported_plugin`). A slow or failing plugin never fails core's answer: it is counted and left out. Each plugin's README lists its metrics. Go plugins use the SDK's `metrics` package, which names them `<plugin>_...`.

## Tracing

With [`telemetry.tracing`](configuration.md) core sends OpenTelemetry spans over OTLP/HTTP to a collector: a server span for each request it serves, named for its route (`GET /_kigumi/me`, `POST /_kigumi/cap/`), or for a plugin's traffic for the route the plugin names in `X-Kigumi-Route` (`workflows GET /workflows/{namespace}/{name}/gate`, with `kigumi.route`; else `GET /`), and under it a client span for each call it makes to a plugin while serving it, such as asking the auth plugin who the caller is and forwarding to the plugin. Spans carry `kigumi.plugin`, `kigumi.request_id` and, for capability calls, `kigumi.capability` and `kigumi.caller`; the path but never the query, which may hold codes and tokens, and nothing about the user. Calls core makes on its own, such as health checks, are not traced, nor are `/_kigumi/health` and `/_kigumi/metrics`, which load balancers and scrapers poll all the time. The latency histograms carry the trace of a sampled request as an exemplar (served in the OpenMetrics format, which Prometheus asks for), so a slow bucket on a dashboard opens a trace that fell in it.

The plugin is told of its span in `traceparent`, so a plugin that traces continues the trace, and its own capability calls, sent with its `traceparent`, continue it through core to the provider. Core trusts trace context only from plugins: a browser's or any other caller's `traceparent` is linked, not continued, so nobody outside picks core's trace ids or which of its traces are kept; behind a gateway that traces, set `trustIncoming`. `tracestate` from a caller is dropped and `baggage` is never passed on. With tracing off, a plugin's trace context still passes through core, and nobody else's.

Core's log lines written while serving a request carry `trace_id` and `span_id`, also with tracing off when a plugin's trace is continued. `sampleRatio` keeps a share of new traces; a trace a plugin started keeps the plugin's choice. A collector that does not answer loses spans, counted in `kigumi_tracing_spans_failed_total` and logged at most once a minute as `cannot send spans to the collector`; requests are never slowed by it. Core sends what is left when it stops.

## Suggested alerts

```yaml
groups:
  - name: kigumi
    rules:
      - alert: KigumiPluginDown
        expr: kigumi_plugin_up == 0
        for: 5m
        annotations: {summary: "kigumi plugin {{ $labels.plugin }} not ready for 5 minutes: kigumi status shows why"}
      - alert: KigumiPluginFlapping
        expr: increase(kigumi_plugin_breaker_trips_total[15m]) > 3
        annotations: {summary: "{{ $labels.plugin }} keeps failing requests; its breaker opened {{ $value }} times"}
      - alert: KigumiPluginBusy
        expr: rate(kigumi_plugin_requests_refused_total{reason="busy"}[5m]) > 0
        for: 10m
        annotations: {summary: "{{ $labels.plugin }} has too many requests in flight"}
      - alert: KigumiErrors
        expr: sum by (plugin) (rate(kigumi_requests_total{code=~"5.."}[5m])) / sum by (plugin) (rate(kigumi_requests_total[5m])) > 0.05
        for: 10m
        annotations: {summary: "over 5% of {{ $labels.plugin }}'s requests fail"}
      - alert: KigumiSlow
        expr: histogram_quantile(0.95, sum by (plugin, le) (rate(kigumi_request_duration_seconds_bucket[5m]))) > 2   # by (plugin, route, le) for the slow route
        for: 15m
        annotations: {summary: "{{ $labels.plugin }} p95 over 2 s"}
      - alert: KigumiEventsRelisting
        expr: increase(kigumi_events_gone_total[1h]) > 50 or increase(kigumi_events_watchers_dropped_total[1h]) > 10
        annotations: {summary: "watchers keep falling out of the event window: raise server.events.retention or look for a slow plugin"}
      - alert: KigumiCapabilityErrors
        expr: sum by (caller, capability, provider) (rate(kigumi_cap_requests_total{code=~"5.."}[5m])) > 0.1
        for: 10m
        annotations: {summary: "{{ $labels.caller }}'s calls to {{ $labels.capability }} at {{ $labels.provider }} keep failing"}
      - alert: KigumiTracingLost
        expr: increase(kigumi_tracing_spans_failed_total[15m]) > 0
        for: 15m
        annotations: {summary: "core cannot send spans to the collector"}
      - alert: KigumiPluginMetricsMissing
        expr: rate(kigumi_plugin_scrape_errors_total[10m]) > 0 or rate(kigumi_plugin_scrape_dropped_total[10m]) > 0
        for: 15m
        annotations: {summary: "{{ $labels.plugin }}'s own metrics cannot be read or are dropped ({{ $labels.reason }}): core's log says why"}
      - alert: KigumiContractViolations
        expr: increase(kigumi_contract_violations_total[1h]) > 0
        annotations: {summary: "{{ $labels.plugin }} answers outside its contract ({{ $labels.document }})"}
```

Tune the thresholds to your traffic. Also alert on `/_kigumi/health` from outside the host, which catches the host and core themselves.

## Single host and HA

Today every piece of shared state lives in core's memory or on its disk: sessions, rate limits, the event window, entity status in the catalog. That is right for one host, and core restarting is covered above: plugins come back, watchers relist, status is reported again.

Running several cores, for high availability, will need a Redis-compatible store (Valkey, Redis or Dragonfly) for what must be shared: sessions, rate limits, the event window (as a Redis Stream) and leases, so that a background job such as resuming a paused schedule runs on one replica only. Lasting data, such as API tokens, would go to a database rather than Redis. While that store is down, rate limits let requests through, background jobs wait and pages poll. It is not built yet.
