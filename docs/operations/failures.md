# Failures and recovery

One plugin that is down takes its own pages and capabilities with it, never core or the other plugins. Most failures heal without you.

## What went wrong

Find what you see, then read its section.

| You see | Meaning |
|---|---|
| `plugin cannot run; the others go on` in the log, or a `Started` condition | [A plugin can't start](#a-plugin-cant-start) |
| `plugin exited, restarting` in the log | [A plugin crashed](#a-plugin-crashes) |
| `plugin stopped answering its health checks; restarting it` | [A plugin hangs](#a-plugin-hangs) |
| Status `unhealthy`, `503 plugin_unavailable` | [A plugin is not ready](#a-plugin-is-not-ready), or its circuit breaker is open |
| Breaker `open` on the Status page | [A plugin fails requests](#a-plugin-fails-requests) |
| `503 plugin_busy` or `504 plugin_timeout` | [A plugin is slow or flooded](#a-plugin-is-slow-or-flooded) |
| Status `degraded` | [A provider it requires is down](#a-required-provider-is-down) |
| `plugin restart requested` in the log | Someone [restarted a plugin](#restart-a-plugin) |
| `kigumi reload` fails, or the `ConfigCurrent` condition is `False` | [A change in kigumi.yml didn't apply](#a-change-in-kigumiyml-didnt-apply) |
| `another replica of core did not do what it was asked` in the log | [A replica didn't reload or restart](#a-replica-didnt-reload-or-restart) |
| An entity's Status panel may be out of date | [An entity status looks old](#an-entity-status-looks-old) |
| `503 audit_unavailable` | [The audit log can't record](audit.md#when-the-log-cannot-write) |

### A change in kigumi.yml didn't apply

Run `kigumi plugin status core` and look at `ConfigCurrent`:

- **`Rejected`:** the last reload found a problem in the file. Core goes on with the settings it had. `kigumi reload` lists the problems again, and so does `kigumi validate`. Fix them and reload. Do it before core restarts, because core doesn't start with a file it can't read.
- **`RestartNeeded`:** core took the rest of the file. The settings in the message wait until you restart core.

### A replica didn't reload or restart

`kigumi reload` and `kigumi plugin restart` reach every [replica of core](../configuration.md#with-several-replicas) and name those that didn't do it:

| State | What to do |
|---|---|
| `rejected` | Its own `kigumi.yml` has the problems listed. Fix that file and reload. |
| `failed` | Read the message. Often a plugin isn't ready again: [look at the plugin](#a-plugin-is-not-ready) on that replica. |
| `timeout` | It stopped or hangs. Check that it runs, then run the command again. |
| `skipped` | It wasn't asked, because of the replica in the message. Fix that one and run the command again. |

A restart begins with the replicas where the plugin isn't ready, so a ready one keeps serving until they are back. To leave the ready ones alone, use `kigumi plugin restart --not-ready PLUGIN`, or keep the option ticked when you restart it on the **Status** page.

If the database is unavailable, only the replica you called does it, and the command says so. Run it again once the database is back. A replica that starts later reads the file as it is then.

### A plugin can't start

Core starts without it and runs the others. Its status is `unhealthy`, and its `Started` condition gives the reason:

| Reason | What to do |
|---|---|
| `StartFailed` | Its program is missing or can't be run. Check `run:` and the file's permissions. |
| `ProgramExits` | Its program stops soon after it starts. Read its last log lines. |
| `ManifestUnavailable` | It doesn't answer. Read its log, or check `url:`. |
| `ManifestInvalid` | Its manifest has a mistake. Core's log says which. |
| `Refused` | kigumi.yml doesn't allow it. The message says why, such as a missing `trustRoot: true`. |
| `Conflict` | An earlier plugin in kigumi.yml has the same path or capability. The first one runs. |
| `ConfigInvalid` | Its `config:` doesn't match its schema. `kigumi validate` shows where. |
| `ConfigNotTaken` | It refused its config, or stopped while it got it. Read its log. |

Core tries again by itself, at first after half a second and then up to every 30 seconds. When you fix the plugin, it joins without a restart of core. After a change in kigumi.yml, run `kigumi reload`.

**While a sign-in, permission or catalog plugin can't start,** core answers `503` for what it does. It never acts as if permissions were off.

**You do:** run `kigumi plugin status <plugin>`, then fix what it names.

### A plugin crashes

Its routes answer `503 plugin_unavailable` for a moment. Core starts it again after 0.5 seconds. The wait doubles up to 30 seconds while it keeps crashing, and resets once the plugin has run for 60 seconds.

**You do:** nothing after one crash. If it keeps crashing, read its log lines from before the crash.

### A plugin hangs

A deadlock or a stuck call leaves its health checks unanswered. Core checks every 2 seconds, and ends the process after 3 unanswered checks, or 30 while the plugin is still starting. Then it starts it again. `livenessRestarts` on the Status page goes up.

Core sends SIGTERM, then SIGKILL after 10 seconds. It sends SIGCONT with the SIGTERM, so that a stopped process acts on it at once.

Core can't restart an external plugin (`url:`). It only logs `plugin stopped answering its health checks; restart it`.

**You do:** nothing, unless `livenessRestarts` keeps rising. Restart an external plugin where it runs.

### A plugin is not ready

It answers its health check with `503`, for example because it has no config yet or a source is down. Its status is `unhealthy`, and its routes answer `503 plugin_unavailable`. Core sends it its config again if it has none, and doesn't restart it.

**You do:** read its conditions with `kigumi plugin status <plugin>`. They name the cause.

### A plugin fails requests

After 5 failures in a row, core opens the plugin's circuit breaker and answers `503` for it at once. A failure is no answer, or a `502` or `504`. After 5 seconds, core lets one request through. If that fails too, it waits twice as long, up to 60 seconds.

`kigumi_plugin_breaker_trips_total` counts how often this happens.

**You do:** fix what the plugin depends on. The breaker closes by itself.

### A plugin is slow or flooded

Core allows 256 open requests per plugin, and 2,000 event streams. More get `503 plugin_busy`. This keeps one plugin from taking core's connections from the others.

**You do:** find what is slow, starting from its [traces](telemetry.md#tracing). If it simply has too much to do, run it with [several replicas](../configuration/plugins.md#several-replicas).

### A required provider is down

Plugins that require it, such as those that need the catalog, show `degraded`. Their `Dependencies` condition names the provider and its state. Only the provider alerts, not the plugins that wait for it. A plugin alerts by itself when nothing provides what it requires (`ProviderNotInstalled`). When several plugins provide a capability, one that works is enough. They keep serving what they can, and list everything again when the provider is back.

**You do:** fix the provider.

### Events are lost, or a watcher falls behind

`kigumi_events_gone_total` and `kigumi_events_watchers_dropped_total` rise. Core answers the watcher `410`, and the watcher lists the owner's state again. Browsers reload what they show. Every watcher also lists again on a timer, so a lost event does no lasting harm.

**You do:** nothing. If it happens often, raise [`server.events.retention`](../configuration/server.md#events).

### Core restarts

Every plugin restarts with it, and browsers reconnect. Watchers list everything again, and plugins report their entity status again.

**You do:** nothing.

### Core is killed

This happens when the system runs out of memory, or after `kill -9`. Core has no time to stop its plugins, but they stop by themselves. Then core can start again.

On macOS, a plugin does this only if it is made with the Go SDK or [watches its standard input](../plugins/running.md#stop-with-core).

**You do:** start core again, if nothing does it for you. If a plugin can't open its records after that, look for one that is still running from before, and end it.

### An entity status looks old

The panel shows that it may be out of date. The plugin reports again within 2 minutes, and at once when something changes.

**You do:** check the plugin's own status if the message stays.

## Restart a plugin

```sh
kigumi auth login --scope core:write
kigumi plugin restart catalog
```

Or use **Restart** on the Status page. The process ends gracefully and starts again at once.

- **Permission:** you need `core.plugins.restart`, in the browser and on the command line. Seeing the status needs only `core.status.read`.
- **Token:** `kigumi auth login` gives a read-only token unless you ask for `core:write`. A token with its own list of permissions needs `core.plugins.restart` in it.
- **Which plugins:** only those core runs (`run:`). The Status page shows the button only for these, and only to people who may use it.
- **Several [replicas](../configuration.md#with-several-replicas) of core:** each restarts it in turn, once it is ready on the one before. If it isn't ready within a minute, the rest keep running the old process.
- **Traces of it:** the log has `plugin restart requested`, with `audit` and who asked (`by`), then `plugin restarting, as asked`. The restart counts as `Requested`, which `KigumiPluginRestarting` ignores.

## What core logs

- `plugin status changed`, with `from` and `to`
- `plugin exited, restarting`
- `plugin start failed`
- `plugin stopped answering its health checks; restarting it`
- `plugin ignored SIGTERM, killing`
- `plugin unreachable`

## What users see

API clients and scripts get JSON with one of these errors:

| Answer | Why |
|---|---|
| `503 plugin_unavailable` | The plugin is not ready, or its breaker is open. Carries `Retry-After`. |
| `503 plugin_busy` | Too many requests are open. |
| `502 plugin_unreachable` | Core couldn't reach the plugin. |
| `504 plugin_timeout` | The plugin didn't answer in time. The message names the slow one, also when another plugin called it. |

Someone who opens one of the plugin's pages in a browser gets a notice in its place, such as "Docs is not available right now. Try again in a moment…". The top bar, sidebar and user menu stay. If the UI shell (the `ui.v1` provider) is down too, the notice is a plain page.

- The status code is the same as for an API client.
- A page counts as one when the request is a `GET` outside `/api` that accepts HTML.
- A page the user may not open (`plugin.access`) shows its `403` the same way.
- The notice doesn't show the cause. That is on the Status page, for people with `core.status.read`.

## Fixed limits

You can't change these today.

| Limit | Value |
|---|---|
| Health check | Every 2 s, with a 5 s timeout |
| Restart after unanswered health checks | 3 checks once ready, 30 while starting |
| Wait before a crashed plugin starts again | 0.5 s, doubling to 30 s; reset after 60 s up |
| Time for a plugin to stop before SIGKILL | 10 s |
| Circuit breaker | Opens after 5 failures in a row, for 5 s, doubling to 60 s; then one trial request |
| Open requests per plugin | 256, and 2,000 streams |
| Connecting to a plugin | 5 s to connect, 60 s for its answer to start |
| Event watchers | 10 per caller, 10,000 in all |
| Event stream | A heartbeat every 25 s |
| A browser's event stream | Ends after 10 minutes, so that core checks its user again |
| A slow watcher | Dropped when more than 256 events behind; it then lists everything again |
| Event data | 16 KiB an event, 500 events a publish |
| Conditions in a health answer | 16 |

The event window and the publish rate are settings: [`server.events`](../configuration/server.md#events).

### Stopping kigumi

On SIGTERM or Ctrl-C:

1. If other [replicas of core](high-availability.md) run, `/_kigumi/health` answers `503` for 5 seconds, so that the load balancer sends requests to them. This one still answers everything else.
2. Event streams end. Their watchers reconnect to the next core.
3. Other requests get 10 seconds to finish.
4. The plugins then get 60 seconds to stop. [Audit sinks](audit-sinks.md#when-core-stops) stop last.
