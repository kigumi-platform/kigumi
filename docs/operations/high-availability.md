# High availability

Run two or more replicas of core on one PostgreSQL database. Any of them can then stop or be replaced: people stay signed in, and their next request goes to another one.

A **replica** is one running copy of core, or of a plugin. There is no main one: all of them serve requests. Setting [`database`](../configuration/database.md) is what makes it possible. There is no other switch.

## How it fits together

```mermaid
flowchart TB
    people(["Browsers, CLI, API clients"]):::user --> lb("Load balancer"):::ext
    lb --> core0(["<b>kigumi-0</b><br/>core, sign-in,<br/>permissions, catalog"]):::core
    lb --> core1(["<b>kigumi-1</b><br/>core, sign-in,<br/>permissions, catalog"]):::core
    core0 & core1 --> apart("<b>Plugins that run apart</b><br/>two or more replicas of each"):::plugin
    core0 & core1 --> pg[("<b>PostgreSQL</b><br/>primary and standby")]:::data
    apart --> pg

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef data fill:#64748b1f,stroke:#64748b,stroke-width:1.5px
    classDef ext fill:#64748b14,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3
```

- **Spread the replicas** over machines or zones, so one failure stops only one of each.
- **Core and its trust root run together.** Each replica of core starts its own sign-in, permission and catalog plugins, with `run:`.
- **Other plugins run apart,** each with as many replicas as you want, with [`url:`](../configuration/plugins.md#several-replicas). You can also let core run them. Then each replica of core has one.
- **Replicas don't talk to each other.** They share what they know through the database: sessions, rate limits, events, entity statuses and legal holds.
- **The audit log is on a disk of its own** for each replica of core, so it can record while the database is down.

Some jobs must not be done twice, such as sending a notification. For each, one replica holds a lease in the database. It renews the lease every 5 seconds. If it dies, another one takes over within 30 seconds.

## Set it up

You need a PostgreSQL server that itself survives a failure, such as a managed one or an operator with a standby. Two replicas of core on one database server only move the weak spot.

1. **Set up the [database](../configuration/database.md)** in `kigumi.yml`.
2. **Give every replica the same `kigumi.yml` and the same secrets:**

    | Secret | Setting |
    |---|---|
    | The database key | `database.keyFile` |
    | The key that signs the audit log | [`audit.signingKeyFile`](../configuration/audit.md#signing) |
    | The keys of your sign-in and token plugins | Such as `keyFile` of auth-oidc and auth-token |
    | The token of each plugin that runs apart | `plugins[].tokenFile` |

3. **Give each replica of core a name and a disk.** The name must stay the same after a restart. In Kubernetes, use a StatefulSet and its pod name:

    ```yaml
    env:
      - name: KIGUMI__AUDIT__INSTANCE
        valueFrom: {fieldRef: {fieldPath: metadata.name}}   # kigumi-0, kigumi-1
    ```

4. **Put a [load balancer](#the-load-balancer) in front.**
5. **Check it:** `kigumi status` lists the replicas, and so does the Status page.

    ```text
    replicas: 2 of 2 ready
    ```

To try it on your own machine first, use [`examples/ha`](https://kigumi.sadman.xyz/kigumi-plugins) in kigumi-plugins. It starts all of this with Compose.

### The load balancer

| Setting | Value |
|---|---|
| Health check | `GET /_kigumi/health`, every 1 or 2 seconds, out after 2 failures |
| Connect timeout | 1 second or less. Plugins that run apart wait 2 seconds for core |
| Idle timeout | 60 seconds or more: event streams can be quiet for 25 |
| Sticky sessions | Not needed. Any replica takes any request |
| Retries | On another replica when it can't connect. After that, only `GET` and `HEAD` |
| Client address | `X-Forwarded-For`, with the load balancer in [`server.trustedProxies`](../configuration/server.md#behind-a-proxy) |

In Kubernetes, a Service with the [readiness probe](../containers.md#health-checks) does this. Point `KIGUMI_CORE` of plugins that run apart at the same Service.

### On Kubernetes

The [Helm chart](../kubernetes.md#high-availability) does this for you. In manifests of your own:

- **Spread the replicas** over nodes and zones, with `topologySpreadConstraints`.
- **Keep one running** while nodes are drained, with a PodDisruptionBudget of `maxUnavailable: 1`.
- **Give core time to stop:** `terminationGracePeriodSeconds: 90`.
- **Name plugins that run apart with a [headless Service](../configuration/plugins.md#several-replicas),** so core finds each replica.

### Who may connect to whom

| From | To | Why |
|---|---|---|
| Load balancer | Core, port 8080 | Everything people and tools do |
| Core | Plugins that run apart | Their pages, APIs, config and health |
| Plugins that run apart | Core | Permission checks, events, other plugins |
| Core and plugins with records | PostgreSQL | Their own schemas |
| Prometheus | Each replica of core | [Metrics](monitoring.md) |

Replicas don't need to reach each other. Nobody but core needs to reach a plugin.

## When something fails

```mermaid
sequenceDiagram
    box rgba(14,165,233,0.1)
        participant B as Browser
    end
    box rgba(59,130,246,0.1)
        participant A as kigumi-0
        participant C as kigumi-1
    end
    box rgba(100,116,139,0.1)
        participant D as Database
    end

    B->>A: open a page
    Note over A: dies
    Note over B,C: load balancer switches to kigumi-1
    B->>C: try again
    C->>D: who is this?
    D-->>C: alice
    C-->>B: the page, still signed in
    B->>C: events after my last one
    C->>D: what's new?
    C-->>B: nothing missed
```

| What fails | What people notice | What kigumi does |
|---|---|---|
| A replica of core stops, as in an upgrade | Nothing | It fails its health check for 5 seconds while it still answers, then stops |
| A replica of core dies | Requests to it fail for up to 5 seconds, until the load balancer notices | The others go on. The Status page shows it as missing after 30 seconds |
| A replica of a plugin dies | Nothing, or one failed change | Core sends requests to the others, and repeats reads |
| The replica that does a job dies | A notification can be up to 35 seconds late | Another one takes the job. Nothing is lost |
| The database restarts or fails over | Pages answer `503` until it is back. People active in the last minutes can go on for a while | Everything connects again by itself. Nobody is signed out |
| The database is down for longer | Nobody can use kigumi | [What still works](../configuration/database.md#when-the-database-is-down) |
| A replica can't reach the database, but others can | Requests to it can fail | Its [alert](alerts.md#kigumidatabasedown) fires. Stop it, or fix its network |
| A machine's clock is wrong | Nothing for sessions, limits and leases, which use the database's clock | Tokens between core and plugins allow 30 seconds. Keep NTP running |
| A replica gets another `kigumi.yml` | It can behave differently | The status [warns](monitoring.md#replicas) after 10 minutes |

A message can be sent twice when a replica dies in the second after sending it. It then has the same `webhook-id`, so the receiver can drop the second one.

## Upgrade

Old and new versions work side by side on the same database, so you replace one replica at a time.

```mermaid
flowchart TB
    read("Read the release notes"):::user --> back("Back up the database"):::data --> core("<b>Core</b><br/>one replica at a time"):::core --> plugins("<b>Plugins that run apart</b><br/>one replica at a time"):::plugin --> check(["Check that all have one version"]):::ok

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef data fill:#64748b1f,stroke:#64748b,stroke-width:1.5px
    classDef ok fill:#16a34a2e,stroke:#16a34a,stroke-width:1.5px
```

1. Read the release notes. They name the rare change that needs every old replica stopped first.
2. Back up the database.
3. Replace one replica of core. Wait until `kigumi status` shows it ready, then do the next. A StatefulSet's rolling update does this for you.
4. Do the same for each plugin that runs apart.
5. Run `kigumi status`. All replicas have one version again.

The first new replica [changes the schemas](../configuration/database.md#change-schemas-yourself). To see the change before it happens, set `database.migrate: manual`.

**To go back,** put the old version back in the same way. It works on the new schemas, unless the release notes say otherwise.

**For a new `kigumi.yml`,** put the file on every replica, then run [`kigumi reload`](../configuration.md#with-several-replicas) once.

## PostgreSQL

### Failover

Use a URL that always leads to the primary, such as the one of your managed database or operator. With a list of servers, let PostgreSQL's own client find it:

```yaml
database:
  url: postgres://db-0.example.com,db-1.example.com:5432/kigumi?target_session_attrs=read-write
```

Use synchronous replication if you can't lose a write. With asynchronous replication, a failover can lose the last ones, such as a sign-in or a notification somebody just read.

### Connections

Each of these opens up to [`database.maxConnections`](../configuration/database.md), 10 by default:

- each replica of core, plus one more to hear of changes
- each replica of a plugin that keeps records

For 2 replicas of core that each run 4 plugins with records, that is at most 2 × (11 + 4 × 10) = 102. PostgreSQL allows 100 by default, so raise its `max_connections` or lower kigumi's. Most stay unused.

A connection pooler such as PgBouncer works in **session mode**. Don't use transaction mode: schema changes and `kigumi db import` aren't safe with it. Run the `kigumi db` commands against the server itself, with its URL in `KIGUMI__DATABASE__URL`. Through a pooler, they take its idle connections for running replicas.

## How many replicas

Two survive the loss of one. Take three when you want that also during an upgrade.

Each replica of core holds the whole catalog in memory, so each needs [the memory for it](sizing.md). More replicas serve more requests, but don't hold a larger catalog.

## Back up and restore

- **Database:** your usual PostgreSQL backups, with point-in-time recovery. It has the sessions and every plugin's records.
- **Keys:** keep them in your secret store. Without the database key, set up new logins with a new one. Without a token plugin's key, its tokens are lost.
- **Audit logs:** one per replica. Send them to a [sink](audit-sinks.md), or [back up](backup.md) each disk.

To restore, stop every replica, restore the database, then start them. Never start one on an old database while others run on the new one.

## Another region

Run one region at a time. Several at once aren't supported, because each request needs the database close by.

1. Replicate PostgreSQL to the second region.
2. Keep `kigumi.yml`, the secrets and the images there, with no replicas running.
3. To switch, stop kigumi in the first region, promote the database in the second, start kigumi there, and move the DNS name.

Give the replicas there other names, such as `kigumi-b-0`, so that each audit log stays one chain. Practise the switch before you need it.

## Watch it

- `kigumi_replicas` counts core's replicas by state, and `kigumi_plugin_replicas` those of plugins that run apart.
- [KigumiDatabaseDown](alerts.md#kigumidatabasedown), [KigumiCoreConditionFalse](alerts.md#kigumicoreconditionfalse) and [KigumiJobWithoutReplica](alerts.md#kigumijobwithoutreplica) are the alerts for it.
- **Scrape each replica of core,** not the load balancer.
