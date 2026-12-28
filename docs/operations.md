# Operations

Got an alert? Go to [Alerts](operations/alerts.md) and find it by name.

| You want to | Read |
|---|---|
| Run it from container images | [Running in containers](containers.md) |
| Run it on Kubernetes with Helm | [kigumi on Kubernetes](kubernetes.md) |
| Decide how much CPU and memory to give it | [How much CPU and memory kigumi needs](operations/sizing.md) |
| Run it so that no single failure stops it | [High availability](operations/high-availability.md) |
| Back up kigumi, or bring it back | [Backup and restore](operations/backup.md) |
| Decide how to run a plugin you don't fully trust | [Trusting plugins](operations/trusting-plugins.md) |
| See how kigumi recovers from a failure, and its fixed limits | [Failures and recovery](operations/failures.md) |

**Monitoring**

| You want to | Read |
|---|---|
| Set up alerts, SLOs and health notifications | [Setting up monitoring](operations/monitoring.md) |
| Find out what an alert means, and fix it | [Alerts](operations/alerts.md) |
| Scrape metrics, or look one up | [Metrics](operations/metrics.md) |
| Collect logs, or look up a field | [Logs](operations/logs.md) |
| Send logs, metrics and traces to a collector, and measure pages in browsers | [Telemetry](operations/telemetry.md) |
| Set up a complete collector and Grafana | [Observability](observability.md) |

**Audit and compliance**

| You want to | Read |
|---|---|
| Record who did what, and keep that record safe | [Audit log](operations/audit.md) |
| Copy the audit log to S3, syslog or a SIEM | [Audit sinks](operations/audit-sinks.md) |
| Answer a request about someone's personal data | [Privacy](operations/privacy.md) |
| See which SOC 2 and ISO 27001 controls kigumi supports | [Compliance](compliance.md) |

Related pages: [Configuration](configuration.md) lists every setting, and [Architecture](architecture.md#health-and-self-healing) explains how kigumi works.

These pages are for any number of replicas of core. [One replica or several](#one-replica-or-several) says what differs.

## Where to look

Start with these two commands:

```sh
kigumi status                    # is it healthy, and which plugins are not ready
kigumi plugins status catalog    # one plugin in full: conditions, restarts, circuit breaker
```

| What | Where | Who may see it |
|---|---|---|
| Can kigumi take traffic? | `GET /_kigumi/health` | Anyone |
| Status of each plugin, and of core | The **Status** page (user menu, help), `kigumi plugins status`, `GET /_kigumi/status` | `core.status.read` |
| Live events, and which watchers are behind | The **Events** page, `kigumi events watch --all`, `/_kigumi/events/watchers` | `core.events.watch` |
| What a plugin found on an entity | The entity's **Status** panel in the catalog (`entity-status.v1`) | Whoever may read the entity |
| Numbers over time | [`GET /_kigumi/metrics`](operations/metrics.md) | Your scraper |
| What happened | [Core's log](operations/logs.md), which includes every plugin's output | Whoever can read the host's logs |
| Who called what | The [access log](operations/logs.md#access-log) | Whoever can read the host's logs |
| Where a request went, and what was slow | Its [trace](operations/telemetry.md#tracing), by the `trace_id` on its log lines | Users of your tracing backend |

- **`GET /_kigumi/health`** answers `503` while sign-in, permissions or the catalog is down, and `200` otherwise. Another broken plugin doesn't change that: the `status` in the answer is then `degraded`, with each plugin's status. Use it for load balancers and uptime checks.
- **`kigumi plugins status`** exits 1 when a plugin is not ready or core reports a problem.

## Let more people see the status

`core.status.read` only reads. You can grant it to an on-call or support group, or to everyone, so that users can check for themselves whether a tool is down.

It isn't granted to everyone by default, because the conditions' messages name hosts, repositories and services.

With permission-rbac:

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

This doesn't let them restart plugins. That needs a [permission of its own](operations/failures.md#restart-a-plugin).

## One replica or several

Without a [`database`](configuration/database.md), all shared state lives in core's memory or on its disk: sessions, rate limits, recent events, and entity status in the catalog. That is right for one host. When core restarts, plugins come back, watchers list everything again, and plugins report their status again.

With a database, several replicas of core share all of it. See [High availability](operations/high-availability.md).

Two cores never share a data directory. The second one refuses to start.
