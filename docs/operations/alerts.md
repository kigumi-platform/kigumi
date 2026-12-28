# Alerts

What each alert means and what to do. The alerts are in [`kigumi-rules.yml`](../../monitoring/prometheus/kigumi-rules.yml); [Setting up monitoring](monitoring.md#alerts-and-slos) shows how to load them.

Most alerts start with one of these:

```sh
kigumi plugins status            # every plugin, and core's own problems
kigumi plugins status catalog    # one plugin in full: conditions, last restart
kigumi plugins status core       # core's conditions, such as the audit log's
```

A plugin's log is part of core's log, on the lines with `plugin=<name>`. An external plugin's log is where it runs.

## Find an alert

**These can page you:**

- Users are affected: [KigumiDatabaseDown](#kigumidatabasedown), [KigumiPluginDown](#kigumiplugindown), [KigumiAvailabilityBudgetBurn](#kigumiavailabilitybudgetburn), [KigumiLatencyBudgetBurn](#kigumilatencybudgetburn), [KigumiPluginAvailabilityBudgetBurn](#kigumipluginavailabilitybudgetburn), [KigumiPluginLatencyBudgetBurn](#kigumipluginlatencybudgetburn), [KigumiNotificationsStuck](#kiguminotificationsstuck)
- The audit log can't record: [KigumiAuditNotRecording](#kigumiauditnotrecording), [KigumiAuditActionsRefused](#kigumiauditactionsrefused)
- Someone may be attacking: [KigumiAuditChainBroken](#kigumiauditchainbroken), [KigumiPasswordGuessing](#kigumipasswordguessing), [KigumiTokenExchangeAbuse](#kigumitokenexchangeabuse)

**These open a ticket:**

- Plugins: [KigumiPluginConditionFalse](#kigumipluginconditionfalse), [KigumiPluginRestarting](#kigumipluginrestarting), [KigumiPluginMemory](#kigumipluginmemory), [KigumiPluginFlapping](#kigumipluginflapping), [KigumiPluginBreakerOpen](#kigumipluginbreakeropen), [KigumiPluginBusy](#kigumipluginbusy), [KigumiPluginMetricsMissing](#kigumipluginmetricsmissing), [KigumiContractViolations](#kigumicontractviolations), [KigumiCapabilityErrors](#kigumicapabilityerrors)
- Plugins built with the Go SDK: [KigumiPluginUpstreamErrors](#kigumipluginupstreamerrors), [KigumiPluginCacheStale](#kigumiplugincachestale), [KigumiPluginReconcileErrors](#kigumipluginreconcileerrors)
- Core and its replicas: [KigumiCoreConditionFalse](#kigumicoreconditionfalse), [KigumiJobWithoutReplica](#kigumijobwithoutreplica), [KigumiSignInsFailing](#kigumisigninsfailing), [KigumiFileDescriptors](#kigumifiledescriptors), [KigumiEventsRelisting](#kigumieventsrelisting)
- Telemetry: [KigumiTracingLost](#kigumitracinglost), [KigumiTelemetryLost](#kigumitelemetrylost), [KigumiBrowserTelemetryDropped](#kigumibrowsertelemetrydropped)
- Pages in the browser: [KigumiBrowserSlowInteraction](#kigumibrowserslowinteraction), [KigumiBrowserErrors](#kigumibrowsererrors), [KigumiBrowserLoadBudgetBurn](#kigumibrowserloadbudgetburn)
- Catalog, workflows, policies: [KigumiCatalogSourceDown](#kigumicatalogsourcedown), [KigumiGitSourceStale](#kigumigitsourcestale), [KigumiWorkflowRunsFailing](#kigumiworkflowrunsfailing), [KigumiPolicyReloadRejected](#kigumipolicyreloadrejected), [KigumiTokenIssuerUnavailable](#kigumitokenissuerunavailable), [KigumiDiagramsSaturated](#kigumidiagramssaturated)
- Audit log: [KigumiAuditLogFilling](#kigumiauditlogfilling), [KigumiAuditSinkBehind](#kigumiauditsinkbehind), [KigumiAuditUnsigned](#kigumiauditunsigned), [KigumiAuditPruneBlocked](#kigumiauditpruneblocked)

## Users are affected

### KigumiDatabaseDown

**Severity:** page

A core has not reached its [database](../configuration/database.md) for 2 minutes. Nobody can sign in, and within minutes requests are refused too.

1. Check that the PostgreSQL server runs and takes connections. After a failover, check that the address in `database.url` leads to the new primary.
2. If only one replica of core has the alert, look at the network between it and the server.
3. Look for `too many connections` in PostgreSQL's log. [How many kigumi opens](high-availability.md#connections) shows what it needs.

You don't have to restart anything: kigumi goes on by itself once the database is back.

### KigumiPluginDown

**Severity:** page

A plugin has not been ready for 5 minutes. Its pages and the capabilities it provides fail.

1. Run `kigumi plugins status <plugin>`, or open the Status page, for its status, conditions and last restart.
2. Read its log to see why it ended or isn't ready. For an external plugin, look at its own host.

[Failures and recovery](failures.md#what-went-wrong) explains each status.

### KigumiAvailabilityBudgetBurn

**Severity:** page and ticket

Core answers too many `5xx`. At this rate, the 30-day budget of 0.1% runs out early. [Which windows page](monitoring.md#when-the-budget-alerts-fire) and which open a ticket depends on how fast it burns.

1. Find the plugin: look for `KigumiPluginAvailabilityBudgetBurn`, or the dashboard's 5xx ratio.
2. Follow that plugin's own alerts.

### KigumiLatencyBudgetBurn

**Severity:** page and ticket

Too many of core's answers take over 1 second, which burns the 1% budget.

1. Find the slow plugin: `p95` by plugin on the dashboard.
2. Open its traces to see where the time goes.

### KigumiPluginAvailabilityBudgetBurn

**Severity:** page and ticket

One plugin's requests end in too many `5xx`, which burns its own 0.1% budget.

1. Check the plugin's other alerts and its log.
2. Tell its owners.

### KigumiPluginLatencyBudgetBurn

**Severity:** page and ticket

Too many of one plugin's answers take over 1 second, which burns its own 1% budget.

1. Find its slow routes: `kigumi_request_duration_seconds` by `route`.
2. Open their traces.

### KigumiNotificationsStuck

**Severity:** page

A notification has waited over 30 minutes, because its channel is down or refuses it. It pages because notifications can carry security warnings, such as a leaked token.

Check the channel plugin's status and log, then what it sends to: notify-email's mail server, or notify-webhook's receiver.

## The audit log can't record

### KigumiAuditNotRecording

**Severity:** page

Core's audit log can't write. The disk failed or is full, or the log reached `audit.maxSize`. With `audit.onFailure: refuse`, the default, core refuses every action it should record. With `continue`, those actions go unrecorded.

1. Run `kigumi plugins status core` for the reason and message.
2. Check the disk under `audit.dir`, and core's log for `audit events not written`.
3. Free space, or raise `audit.maxSize`.

After a failed write, core tries again every second, so the log heals by itself.

### KigumiAuditActionsRefused

**Severity:** page

Core refuses actions with `503 audit_unavailable`, because the audit log can't take their events. People can't do what they came to do.

Run `kigumi plugins status core` and look for the condition that is `False`:

- **`AuditRecording`:** the log can't write. Follow [KigumiAuditNotRecording](#kigumiauditnotrecording).
- **`AuditSinksCurrent`:** a sink is past its `maxDelay`. Follow [KigumiAuditSinkBehind](#kigumiauditsinkbehind).

## Someone may be attacking

### KigumiAuditChainBroken

**Severity:** page

The audit plugin found events that don't link to the one before, or a checkpoint that doesn't verify. Events were changed, removed or forged, on the way or in core's log. **Treat it as a security incident.**

1. Open the Audit page. Its status names the first bad event.
2. Check core's own log, on its host:

   ```sh
   kigumi audit verify -c kigumi.yml --key audit-key.pub   # your own copy of the public key
   ```

3. Place a [legal hold](audit.md#legal-holds), and keep copies of the log and the sinks.
4. Find out who could write to them.

It also fires after a log is [restored from a backup under its old name](backup.md#if-you-restored-under-the-old-name).

### KigumiPasswordGuessing

**Severity:** page

Many sign-ins at auth-basic fail, or it locked out an address. Someone may be guessing passwords.

1. Find the addresses and users in auth-basic's log.
2. Block the addresses in front of kigumi.
3. Later, move people to single sign-on.

### KigumiTokenExchangeAbuse

**Severity:** page

Someone may hold a stolen CI token, or be probing. A CI job never does either of these by mistake:

- **`replay`:** a CI platform's token was exchanged a second time.
- **`issuer_claims`:** a token lacked the claims its issuer is locked to, such as one from another organisation.

What to do:

1. Find `token exchange refused` in auth-token's log. It names the issuer, and the token's subject and claims.
2. Open the service account's page. **CI jobs** shows what was exchanged.
3. Revoke the account's CI tokens there.
4. Tighten its trust rule: pin ids and a protected environment, as auth-token's README describes.

## Plugins

### KigumiPluginConditionFalse

**Severity:** ticket

A condition the plugin reports has been `False` for 15 minutes. A condition names what should be well, such as `Synced` or `Configured`, so `False` is the problem. Conditions of severity `Info` don't alert.

1. Run `kigumi plugins status <plugin>` for the reason and message.
2. The plugin's README explains each of its conditions.
3. For `Dependencies` with `ProviderNotInstalled`, add a plugin that provides the capability, or remove this one.
4. For `StoreReady`, the plugin can't use its database. [When the database is down](../configuration/database.md#when-the-database-is-down) explains what still works. `kigumi db status` shows every plugin's.

### KigumiPluginRestarting

**Severity:** ticket

A plugin keeps ending. `reason` shows how:

- **`Exited`:** it ended by itself. Read its log from before each restart.
- **`LivenessFailed`:** core ended it, because it didn't answer its health checks. Find out whether it is stuck or short of CPU (`kigumi_plugin_cpu_seconds_total`).

### KigumiPluginMemory

**Severity:** ticket

A plugin uses over 1 GB of memory. Check whether it grows without end, which is a leak, or grows with its data. [How much CPU and memory kigumi needs](sizing.md) has what to expect.

### KigumiPluginFlapping

**Severity:** ticket

A plugin's circuit breaker keeps opening. The plugin fails several requests in a row, recovers, and fails again.

Check its log, and its `5xx` answers in `kigumi_requests_total`. Often the cause is something it calls: look for [KigumiPluginUpstreamErrors](#kigumipluginupstreamerrors).

### KigumiPluginBreakerOpen

**Severity:** ticket

Core has stopped calling a plugin after several failures in a row, and answers `503` for it. It tries again by itself, and closes the breaker once a call works.

Find out why the plugin fails, as for [KigumiPluginFlapping](#kigumipluginflapping).

### KigumiPluginBusy

**Severity:** ticket

Core refuses requests to a plugin, because 256 are already open. Check on the dashboard whether the plugin is slow (`p95` by plugin) or gets too many requests (its request rate).

### KigumiPluginMetricsMissing

**Severity:** ticket

Core can't read a plugin's metrics, or drops some of them. Core's log names the plugin and the first name it dropped. When metrics are dropped, `reason` shows why:

- **`foreign` or `reserved`:** the plugin may not serve these names.
- **`limit`:** the plugin has too many series.
- **`conflict`:** another plugin serves the name as another type.
- **`invalid`:** a series appears twice or has a bad label.

[Metrics and traces](../plugins/telemetry.md#metrics) lists the names a plugin may serve.

### KigumiContractViolations

**Severity:** ticket

A plugin's answers don't match its contract, named in `document`. Core's log has the call and what didn't match. Fix the plugin, or give its contract a version that allows the answer.

### KigumiCapabilityErrors

**Severity:** ticket

One plugin's calls to a capability of another plugin keep failing. Check the provider's log and status. Meanwhile the caller uses what it last had, or refuses, as its README describes.

### KigumiPluginUpstreamErrors

**Severity:** ticket

Over 10% of a plugin's calls to a host fail. Check that host, named in `server_address`. The plugin's README lists what it calls, and what it does without it.

### KigumiPluginCacheStale

**Severity:** ticket

A plugin's cache isn't watching core's events, or hasn't been listed afresh for an hour. The plugin works with what it last saw.

Check core's events and the plugin's log. The plugin lists again by itself once it reaches core.

### KigumiPluginReconcileErrors

**Severity:** ticket

A plugin's controller keeps failing. The plugin's log names the object and the error. The object's **Status** panel may show more.

## Core

### KigumiCoreConditionFalse

**Severity:** ticket

Core has had a problem of its own for 15 minutes. Run `kigumi plugins status core` for the condition and its message. [Core's conditions](monitoring.md#cores-conditions) explains each.

With several replicas it is often `ReplicasCurrent`:

- **`ReplicaMissing`:** a replica stopped without shutting down, and none came back under its name. Read its last log lines, then start it again. If you removed it on purpose, the alert ends within an hour.
- **`VersionsDiffer`** or **`ConfigsDiffer`:** an upgrade or a new `kigumi.yml` didn't reach every replica. Finish it, or go back on the others.

### KigumiJobWithoutReplica

**Severity:** ticket

Some jobs of a plugin run on one replica at a time, such as sending notifications. For 5 minutes no replica has done this one, so its work waits. Nothing is lost.

1. Run `kigumi plugins status <plugin>`. If its database is down, the job starts again once it is back.
2. Otherwise search the plugin's log for `lease`, and restart the plugin.

### KigumiSignInsFailing

**Severity:** ticket

Most sign-ins through one provider fail.

1. Find the sign-ins in core's log.
2. For OIDC, check that the provider is up and that its client secret is still valid. `auth_oidc_callbacks_total` by `result` shows where sign-ins fail.

### KigumiFileDescriptors

**Severity:** ticket

Core uses over 80% of its file descriptors. Raise `LimitNOFILE` in core's systemd unit, and look for a plugin that holds streams open.

### KigumiEventsRelisting

**Severity:** ticket

Watchers keep falling too far behind, and have to list everything again. Raise `server.events.retention`, or find the slow plugin. `kigumi_events_watcher_lag_max` shows how far behind the slowest watcher is, and the **Events** page shows which it is.

## Telemetry

### KigumiTracingLost

**Severity:** ticket

Core can't send traces to the collector. Check that the collector is up, and `telemetry.tracing.endpoint`.

### KigumiTelemetryLost

**Severity:** ticket

Core can't send its logs or metrics to the collector. Check the collector and `telemetry.endpoint`. For logs, `reason` shows whether the queue was full or the sending failed.

### KigumiBrowserTelemetryDropped

**Severity:** ticket

Core can't pass on the telemetry that pages send. Its queue is full, or the collector refuses it: see `reason` on `kigumi_browser_dropped_total`. Core's metrics are complete, but the collector's copy isn't.

1. Find `could not send browser telemetry to the collector` in core's log.
2. Check the collector, and `telemetry.browser.endpoint`.

## Pages in the browser

### KigumiBrowserSlowInteraction

**Severity:** ticket

A plugin's pages react slowly to clicks and keys. One interaction in four takes over 500 ms to show its result (INP p75, Google's "poor").

1. Look at the Browser row of the dashboard.
2. Open sampled traces of that plugin's pages: `service.name: kigumi-browser`, with its `kigumi.plugin`.
3. Look for long tasks in the page, or slow calls to the plugin.

### KigumiBrowserErrors

**Severity:** ticket

A plugin's pages have more than one script error for every ten page loads. Often a new version of the plugin causes it.

Find the `browser.error` records of `kigumi-browser` in your log backend, by `kigumi.plugin`. Each has the message and stack, and a sampled one opens its trace.

### KigumiBrowserLoadBudgetBurn

**Severity:** ticket

Too many of a plugin's page loads take over 2.5 seconds to draw their largest content (LCP), which burns the 10% budget.

1. Look at LCP p75 by plugin on the dashboard.
2. Open sampled traces of page loads. Look for slow calls the page waits on, a bigger bundle, or a slow network for some users (`browser.*` on the resource).

## Catalog, workflows and policies

### KigumiCatalogSourceDown

**Severity:** ticket

A catalog source hasn't answered well for 15 minutes. The catalog keeps showing its last good documents.

Check the source plugin's log and status, then what it reads, such as a repository or a feed.

### KigumiGitSourceStale

**Severity:** ticket

catalog-source-git hasn't fetched its repository for an hour, so the catalog shows an old commit. Its log shows whether the remote, its credentials or the network is the cause.

### KigumiWorkflowRunsFailing

**Severity:** ticket

Over 20% of the runs a workflow engine finished have failed. Look at the failed runs on the Workflows page and in the engine (Dagu). Often it is one Workflow.

### KigumiPolicyReloadRejected

**Severity:** ticket

permission-rbac rejected a policy change. The policies from before stay in force.

permission-rbac's log lists the problems. `permission_rbac_last_reload_success_timestamp_seconds` shows when the policies in force were loaded.

### KigumiTokenIssuerUnavailable

**Severity:** ticket

auth-token can't read a CI platform's discovery document or keys, so its jobs can't get tokens.

Find the fetch error in auth-token's log. Then check:

- whether the platform is down
- whether the network or a proxy blocks it
- whether its certificate still chains to a CA kigumi trusts (`caFile`)

### KigumiDiagramsSaturated

**Severity:** ticket

Diagrams are refused as busy, or time out. Check whether one diagram is too big, or whether many are asked for at once. diagram-d2 draws half as many at a time as there are CPUs.

## Audit log

### KigumiAuditLogFilling

**Severity:** ticket

The audit log has used 80% of `audit.maxSize`. When it is full, it takes no more events.

1. Compare `kigumi_audit_log_bytes` with `kigumi_audit_log_max_bytes`.
2. See whether something keeps old files: `kigumi_audit_prune_blocked` shows a hold or a sink.
3. Raise `audit.maxSize`, or let files go: release holds no longer needed, fix the sink, or lower `audit.retentionDays`.

### KigumiAuditSinkBehind

**Severity:** ticket

An audit sink has not been taking events for some time. Until it catches up, the log keeps every file the sink still needs. Past the sink's `maxDelay`, core takes no more events and refuses actions.

1. Run `kigumi plugins status core`. It names the sink and its last error.
2. Check the sink plugin's status and log.
3. Check what it sends to: the bucket, the syslog server or the endpoint.

### KigumiAuditUnsigned

**Severity:** ticket

Events have waited too long for a checkpoint to sign them. Until then, `kigumi audit verify` can't prove that they are unchanged.

Look for `audit checkpoint not written` in core's log, and check the signing key (`audit.signingKeyFile`).

### KigumiAuditPruneBlocked

**Severity:** ticket

Files past `audit.retentionDays` have been kept for a day. A legal hold doesn't cause this alert. `kigumi_audit_prune_blocked` shows the reason:

- **`holds_unknown`:** core can't read the legal holds. They are in its database, so look at the `DatabaseReady` condition.
- **`sink_behind`:** follow [KigumiAuditSinkBehind](#kigumiauditsinkbehind).
- **`unsigned`:** follow [KigumiAuditUnsigned](#kigumiauditunsigned).
