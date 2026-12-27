# Setting up monitoring

You can hear of problems in two ways, and use both:

- **Prometheus and Alertmanager,** with kigumi's [alerts](#alerts-and-slos). For a team with a pager.
- **kigumi's own notifications,** with the [notifications plugin](#health-notifications). For a kigumi without Prometheus, or for the teams that own a plugin.

Both use the same facts: core's view of each plugin, the conditions each plugin reports, and [core's own conditions](#cores-conditions).

Also check `/_kigumi/health` from outside the host. That catches a host or a core that is down.

## Alerts and SLOs

1. [Scrape core's metrics](metrics.md).
2. Load [`kigumi-rules.yml`](../../monitoring/prometheus/kigumi-rules.yml) into Prometheus as it is, under `rule_files:`.
3. Route on the `severity` label:
   - `page` wakes someone, as when users are affected.
   - `ticket` waits for working hours, as when a cause shows before users feel it.
4. Prefix the `runbook` annotation with the address where you publish these docs. It then links each alert to its [runbook](alerts.md).
5. Import the [`kigumi.json`](../../monitoring/grafana/kigumi.json) dashboard into Grafana and pick your Prometheus.

Tune the thresholds to your traffic. Tests check every rule and panel against the metrics that core and the plugins serve, and against a running kigumi.

### The objectives

| Objective | Over 30 days | Measured for |
|---|---|---|
| Availability | 99.9% of answers are not a `5xx` | Core as a whole (`job`), and each plugin's traffic (`plugin`) |
| Latency | 99% of answers within 1 s | The same |
| Page load, with [browser telemetry](telemetry.md#browser-telemetry) | 90% of page loads draw their largest content (LCP) within 2.5 s, Google's "good" | Each plugin's pages |

- A `5xx` that core answers itself counts against core. Core does this when a plugin is not ready or its breaker is open.
- Streams count for availability, but not for latency.

**To change an objective,** edit its budget in the rules file: `0.001` for availability, `0.01` for latency and `0.1` for page loads.

### When the budget alerts fire

An alert fires when kigumi uses up its error budget too fast. Each one checks a long window, to be sure, and a short one, to stop soon after the problem ends. This is the method of Google's SRE workbook.

| Budget used | Rate | Short window | Severity |
|---|---|---|---|
| 2% in 1 hour | 14.4 times | 5 minutes | `page` |
| 5% in 6 hours | 6 times | 30 minutes | `page` |
| 10% in 1 day | 3 times | 2 hours | `ticket` |
| 10% in 3 days | 1 time | 6 hours | `ticket` |

Page loads start at the 6-hour row, because a 10% budget can't burn 14.4 times too fast. They only open tickets: nobody is woken for a slow page.

The labels `long_window` and `short_window` show which row fired, and keep the rows apart in Alertmanager. Recording rules hold the ratios for each window, such as:

- `job:kigumi_http_requests_errors:ratio_rate1h`
- `plugin:kigumi_requests_slow:ratio_rate6h`
- `plugin:kigumi_browser_lcp_slow:ratio_rate6h`

## Health notifications

The [notifications plugin](https://kigumi.sadman.xyz/kigumi-plugins) can tell groups when a plugin or core has a problem. Choose who hears what with its `platformHealth.routes`; its administration guide has the settings.

By default, it reads `/_kigumi/status` and notifies:

- when a problem has lasted two minutes
- again while it lasts
- when it is over

## Replicas

With [several replicas of core](../configuration.md#with-several-replicas), each shares what it sees. The Status page, `kigumi status` and the notifications then cover all of them, whichever one answers:

- **Core's replicas** are listed with their state, version, config and when they were last seen. One that stops without shutting down shows as missing after 30 seconds. It leaves the list after an hour, or when it starts again under the same name.
- **A plugin** is ready when every replica of core has it. When only some do, it is degraded, and its condition `ReplicasReady` names the others. For a plugin that runs elsewhere, that condition is `Reachable`.
- **Core's conditions** show the worst of any replica, and name it.

What the other replicas see can be up to 10 seconds old. While the database is away, the status is only that of the replica that answers.

## Core's conditions

Core reports conditions of its own, as plugins do. They are on the Status page and in `kigumi plugins status core`.

| Condition | Reason when `False` | Meaning | Severity |
|---|---|---|---|
| `PluginsComplete` | `ProviderMissing` | kigumi.yml counts on something no plugin provides, such as sign-in | Error |
| `ConfigCurrent` | `Rejected` | The last `kigumi reload` found a problem, so core goes on with the settings it had | Warning |
| | `RestartNeeded` | Some changed settings wait for a restart of core | Info |
| `ReplicasCurrent` | `ReplicaMissing` | A [replica](#replicas) of core stopped responding without shutting down | Warning |
| | `VersionsDiffer`, `ConfigsDiffer` | Replicas run different versions or configs. For the first 10 minutes, as during an upgrade, it is `Info` | Warning |
| `DatabaseReady` | `Unavailable` | Core can't use its database, so [nobody can sign in](../configuration/database.md#when-the-database-is-down). Only with `database` | Error |
| | `SchemaPending` | Core waits for [`kigumi db migrate`](../configuration/database.md#change-schemas-yourself) | Error |
| `DatabaseSetUp` | `SetupFailed` | Core couldn't make a [place in the database](../configuration/database.md#make-the-schemas-and-logins). Only with `database.adminUrlFile` | Error |
| `AuditRecording` | `WriteFailed` | The audit log can't write | Error |
| | `Full` | The log has reached `audit.maxSize` | Error |
| | `NearlyFull` | The log is at 80% of `audit.maxSize` or more | Warning |
| `AuditSinksCurrent` | `Behind` | A sink has taken no events for 5 minutes, or for half its `maxDelay` when it has one | Warning |
| | `PastMaxDelay` | A sink is past its `maxDelay`, so core takes no events | Error |
| `AuditSigned` | `CheckpointLate` | Events have waited for a checkpoint for twice `audit.checkpoint.interval`, and at least 5 minutes | Warning |
| `AuditPruning` | `Held` | A legal hold keeps files past `audit.retentionDays` | Info |
| | `HoldsUnknown` | Core can't read the legal holds, so it deletes nothing | Warning |
| | `SinkBehind` | A sink that is behind keeps them | Warning |
| | `Unsigned` | They wait for a checkpoint | Warning |

The severity is how bad `False` is: `Error`, `Warning`, or `Info` for what is no problem. Alerts and notifications leave out `Info`.
