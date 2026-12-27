# Health

Core asks every plugin for `GET /_kigumi/health` every 2 seconds, as Kubernetes probes a container. Your answer decides whether you get traffic, and tells admins what is wrong.

## Ready or not

| Your answer | What core does |
|---|---|
| `200` | Sends you traffic. |
| Anything else, such as `503` | Stops sending traffic and answers `503 plugin_unavailable` for you. Sends your config again, unless you report [`Configured`](#say-that-you-have-your-config). Doesn't restart you. |
| No answer at all | Restarts you: you are stuck. |

Core waits for three missed answers in a row before a restart, or 30 (a minute) while you are still starting. It never restarts an external plugin; it only logs the problem.

So answer health quickly, and never let it wait on a lock your other work holds.

**Answer `503` only for what you can't serve without,** such as the policies of a permission plugin. If a service is down but you can still serve, stay ready and report a condition.

A plugin that serves a list, such as a catalog source, is ready once its first load has ended, even with problems. Before that, others would take it as empty.

## Say that you have your config

While you answer `503`, core sends your config again every 2 seconds, in case you lost it. If a config starts long work, such as a first clone, that would start it over each time. So add this condition as soon as you have taken the config, even while you are still loading:

```json
{"type": "Configured", "status": "True"}
```

Core then waits for you to finish. After a restart it sends the config once more, whatever you answer.

**Expect the same config more than once.** Every [replica of core](../configuration.md#with-several-replicas) sends it. If nothing changed, answer `204` and keep what you loaded. In Go, the SDK's `health.TakeConfig` does this for you.

## Say what is wrong

Add conditions to the answer. Admins see them on the Status page:

```json
{"status": "ok", "conditions": [
  {"type": "RepositorySynced", "status": "False", "reason": "FetchFailed",
   "message": "git.example.com refused the connection", "lastTransitionTime": "2026-01-02T15:04:05Z"}]}
```

- **`type`:** what should be well, such as `Synced`. Never the problem, such as `SyncFailed`: `True` must be the good answer.
- **`status`:** `True`, `False` or `Unknown`.
- **`reason`:** one word in CamelCase, as `type` is.
- **`message`:** what an admin needs to fix it. Never a secret.
- **`severity`:** how bad `False` is: `Error` (the default), `Warning` or `Info`.

Core keeps at most 16 and drops malformed ones.

Each condition is also a metric, `kigumi_plugin_condition`. The alert `KigumiPluginConditionFalse` fires after 15 minutes of `False`. Alerts and [health notifications](../operations/monitoring.md#health-notifications) leave out `Info`, so use it for what is no problem, such as an optional provider that is away.

### Which conditions to report

- **`Configured`, always:** `True` once you have your config, else `False` with the reason `WaitingForConfig`.
- **One for each thing outside your plugin** that you fetch, load or call. Examples are `RepositorySynced`, `PoliciesLoaded` and `MailServerReachable`. Set it from the latest try, and use `Unknown` before the first.
- **None for other plugins.** They report their own health. Report what you made of their answers, such as whether all of them answered.

In Go, the SDK's `health` package sets these for you.

## Say which replica you are

A plugin that runs elsewhere can have [several replicas](../configuration/plugins.md#several-replicas). Core asks each for its health. Add `replica` to the answer so that admins can tell them apart:

```json
{"status": "ok", "replica": {"id": "K3QX7M", "name": "docs-6d9f7c-x2x9q", "started": "2026-01-02T15:04:05Z"}}
```

- **`id`:** random, and new each time you start. Core sends your config again when it changes.
- **`name`:** what admins know the replica by, such as its pod's name.
- **`ownRecords`:** `true` if you keep records where other replicas can't see them, such as in a SQLite file. Core then uses only the oldest replica.

In Go, the SDK's `health` and `store` packages set these for you.

## When a plugin fails

Core keeps one bad plugin from slowing the others:

- **Circuit breaker:** after 5 failed requests in a row, core answers `503 plugin_unavailable` at once. After 5 seconds it lets one request through. If that works, traffic resumes. If not, it waits twice as long, up to a minute.
- **Limit on open requests:** 256 at once, plus 2,000 event streams, for each ready replica. Past that, core answers `503 plugin_busy`.
- **Timeout:** a request you don't answer in time gets `504 plugin_timeout`.

A failed request is one that got no answer, or `502` or `504`. Your own `503` never counts. Core's two `503` answers carry `Retry-After`.

**Never answer `502` or `504` yourself.** When a tool, the catalog or another plugin is down, answer `503` with a code that says what. This also goes for an answer you pass on from another plugin. Otherwise core takes the outage for yours, and stops calling you for things that still work. The [contract tests](testing.md) fail on both.

## See it

`kigumi plugins status` shows each plugin's status:

| Status | Meaning |
|---|---|
| `starting` | Not ready yet. |
| `ready` | Gets traffic. |
| `degraded` | Healthy, but nobody serves a capability it requires. |
| `unhealthy` | Its health answer is not `200`. |
| `stopped` | Not running. |

With a plugin's name, it also shows the conditions, restarts and circuit breaker. The same is at `GET /_kigumi/status`, where `livenessRestarts` counts the restarts core made because the plugin was stuck.

When a status changes, core publishes `kigumi.plugin.status.changed.v1`, with the subject `plugin:<name>` and the data `{plugin, from, to}`.

To follow a capability instead, subscribe to `kigumi.capability.changed.v1`. Core publishes it when a provider is added, removed, goes down or recovers. The subject is `capability:<name>`, and the data is `{capability, providers}` with the plugins that serve it now. The list is empty while nobody does. Use it to drop what you cached, or to try again at once.

Core counts breaker trips and refused requests in `kigumi_plugin_breaker_trips_total` and `kigumi_plugin_requests_refused_total`. [Operations](../operations.md) covers what each failure looks like, and the alerts to set.
