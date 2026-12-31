# Architecture

kigumi is a small core and a set of plugins. Core signs people in, routes requests, and connects plugins to each other. Everything people see, such as the catalog and workflows, comes from plugins.

This page explains how the parts work together. To do something, go to:

- [Operations](operations.md): run kigumi in production
- [Observability](observability.md): send its traces, metrics and logs to a collector
- [Plugin development](plugin-development.md): write a plugin

## Platform map

```mermaid
flowchart TB
    user(["Browser, CLI"]):::user --> core(["<b>kigumi core</b><br/>routing, identity,<br/>calls between plugins"]):::core

    core -- "auth.v1" --> signin("<b>Sign-in</b><br/>auth-oidc<br/>auth-basic<br/>auth-guest"):::signin
    core -- "permission.v1<br/>ui.v1" --> platform("<b>Platform</b><br/>permission-rbac<br/>ui-shell<br/>api-docs"):::platform
    core -- "catalog.v1" --> catalog("<b>Catalog</b><br/>catalog<br/>catalog-api-docs"):::plugin

    catalog -- "catalog-<br/>source.v1" --> sources("<b>Sources</b><br/>catalog-source-git<br/>catalog-source-fs"):::plugin
    catalog -- "catalog-<br/>entity-ui.v1" --> workflows("<b>Workflows</b><br/>workflows"):::workflow
    workflows -- "workflow.v1" --> engine("<b>Engines</b><br/>workflow-dagu"):::workflow

    signin --> idp[("Identity<br/>provider")]:::ext
    sources --> git[("Git")]:::ext
    engine --> dagu[("Dagu")]:::ext

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef signin fill:#db27771f,stroke:#db2777,stroke-width:1.5px
    classDef platform fill:#d977061f,stroke:#d97706,stroke-width:1.5px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef workflow fill:#16a34a1f,stroke:#16a34a,stroke-width:1.5px
    classDef ext fill:#64748b14,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3
```

An arrow with a name is a **contract**: it goes from what uses it to the plugins that provide it. Every call between plugins goes through core, never directly.

To keep the picture readable, two contracts are left out. Most plugins also use `catalog.v1` for the catalog and `permission.v1` for permission checks.

## Plugin model

Plugins work with kigumi in two ways, both over HTTP: they call core, and through core they call each other.

```mermaid
flowchart TB
    a("<b>Plugin A</b><br/>requires catalog.v1"):::plugin
    a -- "calls core" --> host(["<b>Host APIs</b><br/>providers, keys,<br/>permissions, menu"]):::core
    a -- "calls a contract" --> proxy(["<b>Capability proxy</b><br/>checks requires,<br/>signs the identity again"]):::core
    proxy -- "forwards the call" --> b("<b>Plugin B</b><br/>provides catalog.v1"):::plugin

    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
```

### Contracts

A **capability** is a named, versioned interface, such as `catalog.v1`. Its contract is an OpenAPI file in [`spec/capabilities/`](../spec/capabilities). [Contracts](plugins/contracts.md) lists them all.

A plugin's manifest names the capabilities it `provides`, those it `requires`, and those it uses when present (`optional`). Core checks at startup that they fit, starts providers first, and passes each call to the provider.

Callers don't depend on which plugin answers. You can swap a provider for any other that keeps the contract.

- **One provider**: most capabilities, such as `catalog.v1`, `entity-status.v1`, `permission.v1`, `ui.v1` and `cli-login.v1`.
- **Many providers**: `auth.v1`, `catalog-source.v1`, `catalog-entity-ui.v1`, `workflow.v1`, `docs-source.v1`, `picker.v1`, `diagram.v1`, `signin-observer.v1`, `audit-sink.v1`, `notify-channel.v1`, `entity-validator.v1`, `entity-defaults.v1`, `calendar-source.v1`, `deployment-source.v1`, `badge.v1`, `secret-store.v1`, `fact-source.v1`, `software-source.v1`, `security-source.v1`. Callers list the providers and call each by name.

### Host APIs

Core serves a few endpoints that plugins and pages call directly:

| Endpoint | For |
|---|---|
| `/_kigumi/cap/<capability>/*` | Calling a contract, as the plugin or for a user |
| `/_kigumi/providers/<capability>` | Listing the providers of a capability |
| `/_kigumi/jwks` | The keys to verify the signed identity on each request |
| `/_kigumi/permissions` | The permissions that plugins declare |
| `/_kigumi/users/activity` | When users were last active, and when their API tokens stop unless they are active again |
| `/_kigumi/me`, `/_kigumi/nav` | The signed-in user, sign-in options and navigation, for pages |
| `/_kigumi/apis` | API documents, for the API docs |
| `/_kigumi/ui/*` | The shell's stylesheet, script and icons, for every page |

[Requests](plugins/requests.md#cores-own-endpoints) lists more of them.

Two plugins add APIs for pages in the browser:

- **[ui-shell](https://kigumi.sadman.xyz/kigumi-plugins)** gives pages the `<kigumi-shell>` element, with the user, navigation, notifications and theme.
- **The catalog** gives entity tabs and cards a `kigumi` object. With it they fetch as the user, navigate, open dialogs, ask for confirmation and add menu actions.

### Keeping it stable

- **Contracts are tested at both ends.** Go plugins test against them with `spec/plugintest`. Core can check every answer a plugin gives, in any language (`server.contractCheck`). In CI this is set to `enforce`, so a plugin that breaks its contract fails the build.
- **Host APIs stay small and only grow.** New fields and endpoints are added. Existing ones don't change.
- **A breaking change is a new capability,** such as `catalog.v2`. Old and new plugins can then run side by side.
- **Plugins detect features, not versions.** An optional capability that isn't installed answers `404 capability_not_found`.
- **SDKs only wrap these HTTP calls,** such as the Go [`authz`](https://kigumi.sadman.xyz/kigumi-plugins) package.

## Requests

```mermaid
flowchart TB
    B(["Browser, CLI"]):::user --> C(["<b>kigumi core</b><br/>config, lifecycle, sign-in,<br/>router, capability proxy, registry"]):::core
    C -- "Unix socket" --> M1("<b>Managed plugin</b><br/>core runs it"):::plugin
    C -- "Unix socket" --> M2("<b>Managed plugin</b><br/>core runs it"):::plugin
    C -- "HTTP and token" --> E1("<b>External plugin</b><br/>sidecar or remote"):::ext

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef ext fill:#64748b14,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3
```

Core has no features of its own. For each request, it:

1. finds out who is asking, through the `auth.v1` plugins
2. finds the plugin that owns the path
3. forwards the request to it, with a signed identity header

Plugins run in one of two ways, and the protocol is the same for both:

- **Managed plugins** are child processes of core. They listen on a unix socket in a private directory.
- **External plugins** are sidecars or remote services. They listen where they like, and core reaches them over HTTP.

## Sign-in

```mermaid
sequenceDiagram
    autonumber
    box rgba(14,165,233,0.1)
        participant B as Browser
    end
    box rgba(59,130,246,0.1)
        participant K as core
    end
    box rgba(219,39,119,0.1)
        participant A as Sign-in
    end
    box rgba(124,58,237,0.1)
        participant P as Plugin
    end

    B->>K: GET /catalog
    K->>A: who is this?
    A-->>K: alice, guest<br/>or nobody
    alt recognised
        K->>P: request, signed identity
        P-->>B: page
    else nobody
        K-->>B: go to sign-in
    end
```

Core asks the sign-in plugins in the order of `kigumi.yml` and takes the first answer. Plugins whose cookie the request carries come first.

With `auth.users: catalog`, core then reads the person's `User` entity from the catalog, for their groups and profile.

It signs the result as a short-lived JWT for the plugin that gets the request. The plugin verifies it with `/_kigumi/jwks`.

When nobody recognises an API call, the answer is `401` instead of a redirect.

## Permission checks

```mermaid
sequenceDiagram
    autonumber
    box rgba(124,58,237,0.1)
        participant P as Any plugin
    end
    box rgba(59,130,246,0.1)
        participant K as core
    end
    box rgba(217,119,6,0.1)
        participant R as permission-rbac
    end

    P->>K: authorize: who,<br/>and which checks
    K->>R: the same, with the<br/>identity signed again
    R-->>K: allow or deny,<br/>with a reason
    K-->>P: results
    Note over P,R: No provider (404): permissions are off.<br/>Any other failure: deny.
```

Core makes the same kind of check itself, for the permission `plugin.access`. It does so before it forwards a request to a plugin, and when it builds the navigation.

## Boot

```mermaid
sequenceDiagram
    autonumber
    box rgba(59,130,246,0.1)
        participant K as core
    end
    box rgba(124,58,237,0.1)
        participant P as Plugin
    end

    Note over K: serves HTTP
    par each plugin on its own
        K->>P: start its process, if core runs it
        K->>P: GET /_kigumi/manifest
        P-->>K: manifest
        Note over K: check it, give it its<br/>path and capabilities
        K->>P: PUT /_kigumi/config
        K->>P: GET /_kigumi/health until 200
    end
    Note over K: ready once each plugin<br/>had its first try
```

**Plugins start side by side, in no order.** A plugin may be up before one it needs. Its calls then get `503` until the other is there. Two plugins may need each other.

**A plugin that can't run stops no other.** Core shows the reason as its `Started` condition and tries again. That covers a missing program, a wrong config, and a plugin that never answers.

**When two plugins want the same path or capability,** the first in kigumi.yml gets it.

**Unknown is not the same as absent.** While a plugin with `trustRoot: true` has not started, calls for sign-in, permissions and the catalog get `503`. Otherwise plugins would take a missing permission plugin as "permissions are off".

Core itself stops only when it can't work at all, such as with an unreadable kigumi.yml. `kigumi validate` is strict, so CI finds these problems before you deploy.

**After boot,** core checks each plugin's health every 2 seconds, and restarts a managed plugin that exits. It sends a plugin its config again after a restart, and while it answers that it isn't ready. A plugin whose `Configured` condition is `True` has its config, so core leaves it to finish its work.

Before it sends the config, core reads the plugin's manifest again. So an upgraded plugin never gets defaults or keys from its old schema. Core also takes the new version, UI, API document and sign-in label from it.

## Capability calls

```mermaid
sequenceDiagram
    autonumber
    box rgba(124,58,237,0.1)
        participant A as Plugin A
    end
    box rgba(59,130,246,0.1)
        participant K as core
    end
    box rgba(124,58,237,0.1)
        participant B as Provider B
    end

    A->>K: GET catalog.v1/entities<br/>token of A, identity
    Note over K: A is known by its token<br/>and requires catalog.v1
    K->>B: GET catalog.v1/entities<br/>token of B, identity for B
    B-->>K: answer
    K-->>A: answer
```

Core does this for each call:

1. It identifies the calling plugin by its token.
2. It checks that the capability is in the caller's `requires` or `optional`.
3. It signs the identity again, for the provider.
4. It forwards the call, with the caller's name in `X-Kigumi-Caller`.

Authentication, request IDs and errors are then handled in one place. For a capability with [many providers](#contracts), the caller names the one it wants. [Calling capabilities](plugins/capabilities.md) has the details.

## Events

The owner of a thing keeps its state, and tells others when it changes. Core's event hub passes these events on. Kubernetes works the same way.

```mermaid
sequenceDiagram
    autonumber
    box rgba(124,58,237,0.1)
        participant O as Owner
    end
    box rgba(59,130,246,0.1)
        participant K as core
    end
    box rgba(14,165,233,0.1)
        participant W as Watcher
        participant B as Browser
    end

    Note over O: saves<br/>the change
    O->>K: group:default/<br/>dev changed
    K-->>W: event and version
    K-->>B: event, without data
    W->>O: read the current state, as itself
    B->>O: read the current state, as the user
    Note over K,W: Missed too many?<br/>410: list again, watch on.
```

- **An event is a hint.** It is neither the state nor a command. It says that something changed at version N, with little or no data. Whoever hears it asks the owner for the current state, and the usual permission checks apply.
- **Lost, repeated and late events do no harm.** They cost a request at most. Something that must happen once is a call that ignores repeats, such as `notify.v1` with a `dedupeKey`.
- **Watchers act on the current state,** not on what the event said. They also list everything again from time to time, so they end up right whatever the hub did.
- **Event types are declared.** A manifest lists the types a plugin publishes and those it subscribes to. Core refuses others.
- **Browsers** hear only events addressed to the user or their groups, without data. One tab holds the stream and shares it with the browser's other tabs. Pages still poll slowly, in case an event is missed.
- **Events are not an audit trail.** The hub forgets them. [Audit events](plugins/audit.md) have a durable path of their own.

### The window

Core keeps recent events: 15 minutes and 50,000 events by default. Each has a `resourceVersion` that only rises, so a watcher continues where it was.

A watcher that was away too long gets `410` and lists everything again.

Without a [database](configuration/database.md), the window is in core's memory, and a restart of core empties it. With one, all [replicas of core](operations/high-availability.md) share the window, so a watcher can continue at any of them.

### Who publishes

| Publisher | Examples | Used for |
|---|---|---|
| The catalog | `catalog.entity.changed.v1` | Permissions, notifications, docs, validation and workflow-dagu watch it instead of polling |
| Notifications | `notifications.inbox.changed.v1` | The bell |
| workflow-dagu | `workflow-dagu.run.changed.v1`, `workflow-dagu.trigger.changed.v1` | Live run pages |
| Core | `kigumi.plugin.status.changed.v1` | Changes of a plugin's status |
| Core | `kigumi.capability.changed.v1` | A capability got or lost a provider |

Contracts have event types too, such as `workflow.run.changed.v1`. `kigumi event types` lists every type. [Events](plugins/events.md) shows how to publish and watch, and how the SDK's informer and controller do it for you.

## Health and self-healing

Nothing should need healing by hand. Each layer recovers on its own and reports what it is doing.

```mermaid
flowchart TB
    probe("<b>Health check</b><br/>every 2 seconds"):::core
    probe -- "503" --> unready("<b>Unhealthy</b><br/>gets no traffic,<br/>gets its config again"):::warn
    probe -- "no answer,<br/>3 times" --> kill("<b>Core ends it</b><br/>TERM, then KILL"):::bad
    kill --> sup("<b>Core starts it again</b><br/>after 0.5 to 30 seconds"):::ok
    unready & sup --> probe

    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef ok fill:#16a34a2e,stroke:#16a34a,stroke-width:1.5px
    classDef warn fill:#d977062e,stroke:#d97706,stroke-width:1.5px
    classDef bad fill:#dc26262e,stroke:#dc2626,stroke-width:1.5px
```

Core also guards every request it sends to a plugin:

```mermaid
flowchart TB
    request(["Request to a plugin"]):::user --> bulkhead{"Over 256<br/>open?"}:::core
    bulkhead -- "yes" --> busy("<b>503</b><br/>plugin_busy"):::bad
    bulkhead -- "no" --> breaker{"Breaker<br/>open?"}:::core
    breaker -- "no" --> plugin("<b>Plugin</b><br/>5 failures in a row<br/>open the breaker"):::ok
    breaker -- "yes" --> open("<b>503 at once</b><br/>one request tries again<br/>after 5 to 60 seconds"):::warn

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef ok fill:#16a34a2e,stroke:#16a34a,stroke-width:1.5px
    classDef warn fill:#d977062e,stroke:#d97706,stroke-width:1.5px
    classDef bad fill:#dc26262e,stroke:#dc2626,stroke-width:1.5px
```

| Layer | How it recovers |
|---|---|
| Process | Core restarts a managed plugin that exits, and waits longer each time. |
| Readiness | A plugin that answers its health check with `503` gets no traffic. Core sends it its config again, unless its `Configured` condition is `True`. It doesn't restart it. |
| Liveness | Core ends and restarts a managed plugin that doesn't answer at all, such as one in a deadlock. It waits for 3 missed answers, or 30 while the plugin starts. |
| Core's proxy | Each plugin has a circuit breaker and a limit on open requests. Core waits 5 seconds to connect and 60 seconds for an answer to start, calls to other plugins included. One bad plugin then can't slow the others. |
| Plugins | They list again and retry with growing waits. What they could not do, they report as conditions instead of failing silently. |
| Browsers | They reconnect their event stream. When the tab that holds it closes, another takes over. |

A **condition** says how one thing is, such as `Ready` or `Synced`, and gives a reason. Plugins send them with their health answer, and core shows them with the plugin's status.

You can see all of this in:

- the admin's Status page, `kigumi plugin status` and `/_kigumi/status`: each plugin's status, conditions, restarts and breaker
- `/_kigumi/metrics`: the counts
- the events `kigumi.plugin.status.changed.v1` and `kigumi.capability.changed.v1`

The smoke test proves it. It crashes a plugin (SIGKILL), freezes another and Dagu (SIGSTOP), and checks that kigumi reports it and recovers.

[Health](plugins/health.md) has the rules for plugins, and [Failures and recovery](operations/failures.md) what to do as an operator.

## Entity status

An entity is what people declared. Its **status** is what plugins found when they acted on it, like `status` of a Kubernetes object. It shows on the entity's page.

```mermaid
flowchart TB
    entity("<b>receipts-backup</b><br/>Workflow, declared in Git"):::data
    entity --> dagu("<b>workflow-dagu</b><br/>runs it"):::workflow
    entity --> gate("<b>workflows</b><br/>may it run?"):::workflow
    dagu -- "Ready, Scheduled,<br/>LastRun" --> catalog("<b>catalog</b><br/>keeps status per plugin"):::plugin
    gate -- "Admitted" --> catalog
    catalog --> page(["Status on the entity's page"]):::user

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef workflow fill:#16a34a1f,stroke:#16a34a,stroke-width:1.5px
    classDef data fill:#64748b1f,stroke:#64748b,stroke-width:1.5px
```

- **Each plugin reports its own conditions** through `entity-status.v1`. The catalog keeps them apart by plugin. Everyone who may read the entity can read them.
- **`Ready` means the same for all.** Every plugin that acts on an entity reports whether it could. Other conditions are the plugin's own, such as `Scheduled` and `Suspend` of workflow-dagu, or `Admitted` of the run gate.
- **A condition has a severity.** `Info` never raises an alarm.
- **Old statuses are marked.** When the entity changed after the report, the page shows that the status may be out of date, until the plugin reports again.
- **Statuses outlive a restart with a [database](configuration/database.md),** and every replica of the catalog has the same ones. Without one, the catalog keeps them in memory. Plugins report at once on a change, and again every 2 minutes, so they return soon after a restart.

[Entity status](plugins/providing.md#entity-status) shows how to report one.

## Security model

Core trusts no request, from outside or inside. A plugin must prove who it is on each call, and it trusts only what core signs. No place in the network gives access.

```mermaid
sequenceDiagram
    autonumber
    box rgba(14,165,233,0.1)
        participant U as Browser
    end
    box rgba(59,130,246,0.1)
        participant K as core
    end
    box rgba(124,58,237,0.1)
        participant A as Plugin A
        participant B as Provider B
    end

    U->>K: GET /a/page,<br/>session cookie
    Note over U,K: signs the user in,<br/>drops X-Kigumi-*<br/>and other cookies
    K->>A: token of A,<br/>identity for A
    Note over A: checks both
    A->>K: call x.v1,<br/>with both
    Note over K,A: A is known by its token,<br/>declares x.v1,<br/>and isn't in a loop.
    K->>B: token of B,<br/>identity for B,<br/>caller A
    B-->>K: answer
    K-->>A: answer
    A-->>K: page
    K-->>U: page
```

### Plugins and core

- **Every plugin has its own token.** Core makes a random 256-bit one at each start and hands it over in `KIGUMI_TOKEN`. It compares tokens in constant time.
- **The token works both ways.** Core sends a plugin its token on every request, so the plugin answers only core. The plugin sends it on its calls, so core knows which plugin is calling.
- **Plugins never reach each other.** Managed plugins listen on unix sockets in a private directory (mode `0700`). Core checks every call between plugins before it forwards it.
- **Plugins keep their own state.** Each has a private data directory (mode `0700`), and core points no other plugin at it.
- **The operating system limits the process, not kigumi.** A managed plugin runs as core's user and can read the other plugins' files. If you don't trust a plugin as much as core, [run it as an external one](operations/trusting-plugins.md), in its own container.

### Identity

- **Signed and short-lived.** Core signs each request's identity as an EdDSA JWT, valid for 5 minutes. Plugins check it with the key at `/_kigumi/jwks`.
- **Made for one plugin.** The receiving plugin is its audience, and each has its own `jti`. A plugin can forward it only to core, which takes it only from the plugin it was signed for. Core then signs a new one for the provider. An identity stolen from one plugin is worthless at any other.
- **Nothing from the client is believed.** Core drops every `X-Kigumi-*` header a client sends, and the cookies of other plugins' sign-ins. It replaces `Authorization` with the plugin's token.
- **Core sets the trusted headers itself:** `X-Kigumi-Identity`, `X-Kigumi-Caller`, `X-Request-Id` and `X-Forwarded-For`. The last one counts only trusted proxies.
- **The caller is named.** A provider gets `X-Kigumi-Caller` on every capability call.

### What a plugin may do

**For itself,** a plugin has only the access that policies give it, like anyone else. Core makes its call as:

1. the service account that kigumi.yml binds to it, or else
2. the plugin itself, `plugin:default/<name>`, an identity only core can sign

A stolen plugin token then reaches only what that identity may, and the logs name the plugin. Without a permission provider, nothing is limited.

**For a person,** a plugin gets the rights that both have: the person, and the plugin's `delegation` in its manifest. kigumi.yml can narrow the delegation. Core denies every check of another permission on that call, and on the calls that follow from it. OAuth scopes work the same way. See [Delegation](plugins/permissions.md#delegation).

**The trust root is the exception.** Policies rest on the providers of `auth.v1`, `permission.v1` and `catalog.v1`: the permission provider reads its policies from the catalog. Their own calls carry no identity, and providers don't limit them.

- kigumi.yml confirms each of them with `trustRoot: true`, so no plugin joins unannounced.
- `GET /_kigumi/status` lists them.

Operations that a contract marks `x-kigumi-system` carry no identity either. A plugin writes to `entity-status.v1` this way, under its own name, the `secrets.v1` provider calls `secret-store.v1`, and the `scorecard.v1` provider `fact-source.v1`.

### Who can call what

- **Some capabilities are reserved.** Only core can call `auth.v1`, and only plugins `permission.v1`. A contract can name its callers with `x-kigumi-callers`: only the `secrets.v1` provider can call `secret-store.v1`, and only the `scorecard.v1` provider `fact-source.v1`.
- **Browsers** reach only capabilities whose contract is for them, and only the operations it lists.
- **Providers of a many-provider capability** are open to a user only when `plugin.access` allows it.
- **A scoped credential,** such as an API token, reaches only what its scopes and permissions allow, whichever plugin checks.
- **Calls without sign-in** are possible for the few operations a core contract marks `x-kigumi-anonymous`. Examples are a command-line sign-in and a git host's webhooks. They carry no identity, cookie or credential of the caller, and are limited by address.

### Policies judge the catalog's facts

A permission check names a catalog entity by its ref. The permission provider then reads the entity in full from the catalog. So a plugin outside the trust root can't shape the facts a policy judges. If the provider gets something shaped like an entity and can't replace it with the real one, it refuses the check.

The rest of a check is what the asking plugin tells of its own action. The plugin that owns a permission is where it is enforced.

### Loops are refused

Core follows each chain of capability calls by the `jti` of the identities it signs. So no plugin, faulty or hostile, can make others call each other forever.

| Answer | When |
|---|---|
| `508 capability_loop` | The capability is already in the chain. |
| `508 call_too_deep` | The chain is more than 8 calls deep. |
| `400 self_call` | A plugin calls itself. |

A plugin can still provide a many-provider capability and use the other providers of it.

### Machines hold no long-lived secrets

A CI job doesn't need to keep an API token. Its platform signs a token for it, such as a GitHub Actions ID token. The job exchanges that for a service account's token that lasts an hour by default (`token-exchange.v1`). This is called workload identity federation.

Two people decide who can do this, and both changes are reviewed:

- **The operator** lists the accepted platforms, locked to the organisation.
- **The account's team** lists the repositories and branches that may act as it, in the account's [`spec.federation`](catalog-entities.md#serviceaccount-federation). The catalog flags a rule that would accept nothing.

The provider checks the platform's signature, audience, times and claims, and takes each platform token once. A refused caller learns nothing about the rules.

## Project layout

```
cmd/kigumi/             the CLI, and kigumi run
internal/core/          boot sequence, tying the packages below together
internal/config/        kigumi.yml loading and validation
internal/manifest/      plugin manifest and config schema checks
internal/graph/         who provides and requires what, and which plugins conflict
internal/plugin/        managed process supervision and the plugin HTTP client
internal/registry/      live plugin state, mounts, capability providers, health monitor
internal/server/        HTTP routing, reverse proxy, capability proxy, auth, events, metrics
internal/identity/      identity JWT signing, JWKS, plugin tokens
internal/session/       the sign-in sessions core keeps
internal/audit/         the audit log on disk
internal/contractcheck/ checks of plugins' answers against their contracts
internal/logging/       core's and the plugins' logs
internal/tracing/       traces
internal/otlpexport/    logs and metrics to a collector
internal/browser/       telemetry from pages in the browser
internal/entityref/     entity ref parsing (user:default/alice)
internal/naming/        naming rules that config and manifests share
internal/testplugin/    echo plugin used as a test fixture
spec/                   OpenAPI documents: core's endpoints and the shared capability contracts
spec/catalog/           the entity contract: JSON Schemas of catalog entities, each built-in kind's spec
monitoring/             dashboards and alerts
docs/                   these docs
tools/                  checks that make test runs
e2e/                    end-to-end test with the real binary
examples/               example kigumi.yml
```
