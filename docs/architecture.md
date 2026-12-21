# Architecture

How kigumi fits together: the plugins and their contracts, how a request is routed and signed, how permissions are checked, how core boots plugins, how changes travel as events, and how kigumi heals itself. Running it in production is [operations.md](operations.md), and sending its traces, metrics and logs to a collector [observability.md](observability.md).

## Platform map

```mermaid
flowchart TB
    user(["Browser / CLI"]) --> core(["kigumi core<br/><small>routing · identity · capability proxy</small>"])

    subgraph signin["Sign-in"]
        direction LR
        oidc("auth-oidc")
        basic("auth-basic")
        guest("auth-guest")
    end

    subgraph platform["Platform"]
        direction LR
        rbac("permission-rbac")
        shell("ui-shell")
        apiref("api-docs")
    end

    subgraph catalogArea["Software catalog"]
        catalog("catalog")
        srcgit("catalog-source-git")
        srcfs("catalog-source-fs")
        apidocs("catalog-api-docs")
    end

    subgraph wf["Workflows"]
        workflows("workflows")
        wfdagu("workflow-dagu")
    end

    subgraph external["External systems"]
        direction LR
        idp[("Identity provider")]
        git[("Git")]
        dagu[("Dagu")]
    end

    core -- "auth.v1" --> signin
    core -- "permission.v1 · ui.v1" --> platform
    core --> catalog
    catalog -- "catalog-source.v1" --> srcgit & srcfs
    catalog -- "catalog-entity-ui.v1" --> apidocs & workflows
    workflows -- "workflow.v1" --> wfdagu
    oidc --> idp
    srcgit --> git
    wfdagu --> dagu

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#2563eb2e,stroke:#2563eb,stroke-width:2px
    classDef signin fill:#db27771f,stroke:#db2777,stroke-width:1.5px
    classDef catalog fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef workflow fill:#16a34a1f,stroke:#16a34a,stroke-width:1.5px
    classDef platform fill:#d977061f,stroke:#d97706,stroke-width:1.5px
    classDef ext fill:#64748b1a,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3
    linkStyle default stroke:#94a3b8,stroke-width:1.5px
    class user user
    class core core
    class oidc,basic,guest signin
    class catalog,srcgit,srcfs,apidocs catalog
    class workflows,wfdagu workflow
    class rbac,shell,apiref platform
    class idp,git,dagu ext
    style signin fill:#db27770a,stroke:#db277780,stroke-width:1px
    style platform fill:#d977060a,stroke:#d9770680,stroke-width:1px
    style catalogArea fill:#7c3aed0a,stroke:#7c3aed80,stroke-width:1px
    style wf fill:#16a34a0a,stroke:#16a34a80,stroke-width:1px
    style external fill:#64748b0a,stroke:#64748b80,stroke-width:1px
```

Each arrow is a contract, labelled with its capability, pointing from the plugin that uses it to the ones that provide it. Every call between plugins goes through core, never directly. Not drawn, to keep the picture readable: most plugins also use `catalog.v1` (the catalog) and `permission.v1` (permission checks).

## Plugin model

Plugins integrate with kigumi in two ways, both over HTTP.

```mermaid
flowchart LR
    a("Plugin A<br/><small>requires catalog.v1</small>")

    subgraph core["kigumi core"]
        host(["Host APIs<br/><small>providers · jwks · permissions · me · nav</small>"])
        proxy(["Capability proxy<br/><small>checks requires, re-signs identity</small>"])
    end

    b("Plugin B<br/><small>provides catalog.v1</small>")

    a -- "1 · host API call" --> host
    a -- "2 · contract call<br/>/_kigumi/cap/catalog.v1/..." --> proxy
    proxy -- "forwarded" --> b

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#2563eb2e,stroke:#2563eb,stroke-width:2px
    classDef signin fill:#db27771f,stroke:#db2777,stroke-width:1.5px
    classDef catalog fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef workflow fill:#16a34a1f,stroke:#16a34a,stroke-width:1.5px
    classDef platform fill:#d977061f,stroke:#d97706,stroke-width:1.5px
    classDef ext fill:#64748b1a,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3
    linkStyle default stroke:#94a3b8,stroke-width:1.5px
    class a,b catalog
    class host,proxy core
    style core fill:#2563eb0a,stroke:#2563eb80,stroke-width:1px
```

**Contracts (capabilities).** A capability is a named, versioned interface such as `catalog.v1`, defined as an OpenAPI file in [`spec/capabilities/`](../spec/capabilities). A plugin declares in its manifest what it `provides`, `requires` and can use when present (`optional`). Core checks the graph at startup, starts providers first, and routes each call to the provider. Callers don't know or care which plugin answers, so any provider can be swapped for another that honours the contract.

- **One provider** for most capabilities: `catalog.v1`, `entity-status.v1`, `permission.v1`, `ui.v1`, `cli-login.v1`.
- **Many providers** where it makes sense: `auth.v1`, `catalog-source.v1`, `catalog-entity-ui.v1`, `workflow.v1`, `docs-source.v1`, `picker.v1`, `diagram.v1`, `signin-observer.v1`, `audit-sink.v1`, `notify-channel.v1`, `entity-validator.v1`, `entity-defaults.v1`, `calendar-source.v1`, `deployment-source.v1`, `badge.v1`. Callers list the providers and address each one by name.
- **Versioned names.** A breaking change is a new capability (`catalog.v2`), so old and new plugins can coexist.

**Host APIs.** Core also serves a small set of endpoints that plugins and UIs call directly:

| Endpoint | For |
|---|---|
| `/_kigumi/cap/<capability>/*` | Calling a contract, as the plugin or on behalf of the user |
| `/_kigumi/providers/<capability>` | Listing the providers of a many-provider capability |
| `/_kigumi/jwks` | Keys to verify the signed identity on each request |
| `/_kigumi/permissions` | Permissions every plugin declares |
| `/_kigumi/users/activity` | When users were last active, and when their API tokens stop unless they are active again |
| `/_kigumi/me`, `/_kigumi/nav` | The signed-in user, sign-in options and navigation, for UIs |
| `/_kigumi/apis` | API documents, for API docs |
| `/_kigumi/ui/*` | The shell's stylesheet, script and icons, for every page |

Host plugins add browser-side APIs of their own. [ui-shell](https://kigumi.sadman.xyz/kigumi-plugins) gives pages the `<kigumi-shell>` element (user, navigation, notifications, theme), and the catalog gives entity tabs and cards a `kigumi` object (fetch as the user, navigate, dialogs, confirmations, menu actions).

**Contracts are enforced.** Every contract and plugin API is an OpenAPI document, and both ends test against them: Go plugins in their own tests (`spec/plugintest`), and core at its boundary, where `server.contractCheck` checks every answer a plugin gives, from any language. In CI it runs in `enforce`, so a plugin that drifts from its contract fails the build.

**Rules that keep it stable.** Host APIs stay small and only grow: new fields and endpoints are added, existing ones don't change. Plugins detect features instead of checking versions; an optional capability that isn't installed answers `404 capability_not_found`. SDKs, such as the Go [`authz`](https://kigumi.sadman.xyz/kigumi-plugins) package, only wrap these HTTP calls.

## Requests

```mermaid
flowchart LR
    B(["Browser / CLI"]) --> C

    subgraph C["kigumi core"]
        direction TB
        CFG("Config")
        LC("Lifecycle")
        AU("Auth + identity")
        RT("Router")
        CP("Capability proxy")
        RG("Registry")
    end

    C -- "unix socket" --> M1("Managed plugin")
    C -- "unix socket" --> M2("Managed plugin")
    C -- "HTTP + token" --> E1("Sidecar / remote plugin")

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#2563eb2e,stroke:#2563eb,stroke-width:2px
    classDef signin fill:#db27771f,stroke:#db2777,stroke-width:1.5px
    classDef catalog fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef workflow fill:#16a34a1f,stroke:#16a34a,stroke-width:1.5px
    classDef platform fill:#d977061f,stroke:#d97706,stroke-width:1.5px
    classDef ext fill:#64748b1a,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3
    linkStyle default stroke:#94a3b8,stroke-width:1.5px
    class B user
    class CFG,LC,AU,RT,CP,RG core
    class M1,M2 catalog
    class E1 ext
    style C fill:#2563eb0a,stroke:#2563eb80,stroke-width:1px
```

Core has no feature logic of its own. A request comes in, core authenticates it (by asking the `auth.v1` plugin), finds the plugin that owns the path in its registry and reverse-proxies the request with a signed identity header. Managed plugins are child processes that listen on a unix socket in a private runtime directory. External plugins (sidecars or remote services) listen wherever they like and are reached over HTTP. The protocol is identical in both modes.

## Sign-in

```mermaid
sequenceDiagram
    autonumber
    box rgba(14,165,233,0.08) Client
        participant B as Browser
    end
    box rgba(37,99,235,0.08) kigumi core
        participant K as core
    end
    box rgba(219,39,119,0.08) Sign-in
        participant A as Auth plugins
    end
    box rgba(124,58,237,0.08) Plugins
        participant C as catalog
        participant P as Target plugin
    end

    B->>K: GET /catalog (session cookie)
    K->>A: who is this? (plugins whose cookie it carries first)
    A-->>K: user alice, or nobody, or guest
    opt auth.users: catalog
        K->>C: User entity alice
        C-->>K: groups and profile
    end
    alt recognised
        K->>P: request + X-Kigumi-Identity (signed JWT)
        P-->>B: page
    else nobody
        K-->>B: redirect to sign-in (chooser when there are several)
    end
```

Core asks the sign-in plugins in `kigumi.yml` order and takes the first answer. It signs the result as a short-lived JWT for the plugin it forwards to, and plugins verify it with `/_kigumi/jwks`. API calls that nobody recognises get `401` instead of a redirect.

## Permission checks

```mermaid
sequenceDiagram
    autonumber
    box rgba(124,58,237,0.08) Plugin
        participant P as Any plugin
    end
    box rgba(37,99,235,0.08) kigumi core
        participant K as core
    end
    box rgba(217,119,6,0.08) Permissions
        participant R as permission-rbac
    end

    P->>K: POST /_kigumi/cap/permission.v1/authorize<br/>user identity + checks
    K->>R: forwarded, identity re-signed
    R-->>K: allow / deny + reason, per check
    K-->>P: results
    Note over P: no provider (404): permissions off<br/>any other failure: deny
```

Core makes the same check itself (`plugin.access`) before forwarding a request to a plugin and when building the navigation.

## Boot

```mermaid
sequenceDiagram
    autonumber
    box rgba(37,99,235,0.08) kigumi core
        participant K as core
    end
    box rgba(124,58,237,0.08) Plugins
        participant P as Plugins
    end

    K->>P: start managed processes
    K->>P: GET /_kigumi/manifest (retry up to 10 s)
    P-->>K: manifests
    Note over K: validate config, resolve provides/requires, compute order
    loop providers first
        K->>P: PUT /_kigumi/config
        K->>P: GET /_kigumi/health until 200
    end
    Note over K: register mounts and capabilities, start the health monitor
    K->>K: serve HTTP
```

Boot is fail-fast: a missing provider, a mount collision, a config that does not match a plugin's schema or a plugin that never becomes healthy aborts startup and stops everything already started. After boot, core polls each plugin's health every 2 seconds. A managed plugin that exits is restarted with backoff, and core pushes its config again when its health check fails or after a restart, resolved against the manifest the plugin answers then (its version, UI, API document and sign-in label are taken from it too), so an upgraded binary never gets defaults or keys from its old schema.

## Capability calls

```mermaid
sequenceDiagram
    autonumber
    box rgba(124,58,237,0.08) Caller
        participant A as Plugin A
    end
    box rgba(37,99,235,0.08) kigumi core
        participant K as core
    end
    box rgba(124,58,237,0.08) Provider
        participant B as Provider B
    end

    A->>K: GET /_kigumi/cap/catalog.v1/entities<br/>Bearer token of A, X-Kigumi-Identity
    Note over K: identify A by token, check A requires catalog.v1, verify identity
    K->>B: GET /_kigumi/cap/catalog.v1/entities<br/>Bearer token of B, identity re-signed for B, X-Kigumi-Caller: A
    B-->>K: response
    K-->>A: response
```

A plugin never talks to another plugin directly. Core authenticates the caller by its plugin token, checks that the capability is in the caller's `requires` or `optional`, and forwards the call to the provider with the identity re-signed for that provider and `X-Kigumi-Caller` set. A capability has one provider, except the few marked as many-provider (`auth.v1`, `catalog-source.v1`, `catalog-entity-ui.v1`, `workflow.v1`, `docs-source.v1`, `picker.v1`, `diagram.v1`, `signin-observer.v1`, `audit-sink.v1`, `notify-channel.v1`, `entity-validator.v1`, `entity-defaults.v1`, `calendar-source.v1`, `deployment-source.v1`, `badge.v1`), whose callers list the providers and address each one by name. This gives one place for auth, request IDs and error handling.

## Events

kigumi works as Kubernetes does: whoever owns a thing keeps its state and answers for it, and tells others when it changed. Core's event hub carries those tells.

```mermaid
sequenceDiagram
    autonumber
    participant O as Owner (catalog)
    participant K as core hub
    participant W as Watcher (rbac)
    participant B as Browser tab

    O->>O: save the change
    O->>K: POST /_kigumi/events<br/>catalog.entity.changed.v1, subject group:default/dev
    K-->>W: SSE: the event, with a resourceVersion
    K-->>B: SSE: browser-visible events addressed to the user, no data
    W->>O: list or read the current state, as itself
    B->>O: ask again, as the user
    Note over W,K: missed some? the version left the window: 410, list again, watch on
```

- **An event is a hint, never the state and never a command.** It says "this changed at version N", with little or no data; whoever hears it asks the owner for the current state through the usual API and its permission checks. A lost, repeated or late event costs one request, never correctness. Side effects that must happen once are explicit calls that ignore repeats (`notify.v1` with a `dedupeKey`), not events.
- **Level-triggered.** Consumers reconcile to what the owner says now, not to what the event said, and still resync now and then, so they converge whatever the hub did. The SDK's informer and controller (`sdk/go/events`, `sdk/go/controller`) do this for plugins: list, watch, relist on `410`, a work queue that merges keys, backoff and resync.
- **Declared.** A plugin's manifest lists the event types it publishes (with a JSON Schema of their data, and whether browsers see them) and those it subscribes to; core refuses others. `/_kigumi/event-types` lists them all.
- **One window, in core's memory.** Core keeps the last events (15 minutes, 50,000 by default) with a rising `resourceVersion` that holds core's start, so a watcher resumes from where it was; one that fell out of the window, or whose core restarted, is told `410` and relists. Several cores would share the window through a Redis-compatible store; today there is one core.
- **Browsers** hear only events addressed to the user or their groups, without data, through one stream per browser that one tab holds and shares with the others; pages keep a slow poll as the safety net.
- **Not an audit trail**: the window forgets. Audit has its own durable path.

What publishes today: the catalog (`catalog.entity.changed.v1`, which rbac, notifications, notify-webhook, docs, validation and workflow-dagu watch instead of polling), notifications (`inbox.changed.v1`, for the bell), workflow-dagu (`run.changed.v1` and `trigger.changed.v1`, for live run pages) and core (`kigumi.plugin.status.changed.v1`).

## Health and self-healing

Nothing should need healing by hand. Each layer recovers on its own and says what it is doing:

```mermaid
flowchart LR
    probe["core polls /_kigumi/health<br/>every 2 s"] -->|503| unready["unhealthy: core answers its routes<br/>503 plugin_unavailable, pushes config again"]
    probe -->|no answer 3 times| kill["core ends it (TERM, then KILL)"]
    kill --> sup["supervisor starts it again<br/>backoff 0.5 s to 30 s"]
    sup --> probe
    proxy["every forwarded request"] --> breaker{"breaker"}
    breaker -->|5 failures in a row| open["open: 503 at once, Retry-After<br/>5 s, doubling to 60 s"]
    open -->|one probe request| breaker
    proxy --> bulkhead{"256 in flight"} -->|over| busy["503 plugin_busy"]
```

- **Process.** Core starts managed plugins and starts them again when they exit, with backoff.
- **Readiness and liveness**, as a kubelet's probes. A plugin that answers its health `503` is not ready: core stops sending it traffic and pushes its config again, and nothing restarts. A managed plugin that does not answer at all, as when it deadlocks, is ended and started again (after 3 polls once it was ready, after 30 while it starts).
- **Conditions.** A plugin's health answer carries Kubernetes-style conditions (`Ready`, `Synced`, ...) with reasons; core's status shows them.
- **Core's proxy** keeps one sick plugin from sinking the rest: a circuit breaker per plugin, a cap on its requests in flight, and timeouts (5 s to dial, 60 s for an answer to start).
- **Plugins** are controllers: their informers relist and resync, their work queues retry with backoff, and they report what they could not do as conditions rather than failing silently.
- **Browsers** reconnect their stream, another tab takes it over when its tab closes, and pages poll slowly underneath.

Core publishes each plugin's status change as `kigumi.plugin.status.changed.v1`, serves every plugin's status, conditions, restarts and breaker at `/_kigumi/status` (`kigumi plugins status`, the admin's Status page), and counts all of it in `/_kigumi/metrics`. The smoke test proves it: it crashes a plugin (SIGKILL) and freezes one and Dagu (SIGSTOP), and checks that kigumi says so and recovers.

## Entity status

What a plugin found when it acted on an entity shows on the entity's page, as Kubernetes shows an object's `status`. The entity is what people declared; its status is what the plugins observed:

```mermaid
flowchart LR
    entity["Workflow receipts-backup<br/>(declared, in git)"] --> dagu["workflow-dagu<br/>(controller)"]
    dagu -->|"PUT entity-status.v1<br/>Ready, Scheduled, LastRun"| catalog["catalog<br/>(keeps status per plugin)"]
    workflows["workflows<br/>(run gate)"] -->|"Admitted"| catalog
    catalog --> page["Status panel on the entity page"]
```

- Each plugin reports its own conditions for an entity through `entity-status.v1` (the SDK's `StatusReporter` merges by type, retries and resends), and the catalog keeps them per plugin, readable by who may read the entity.
- `Ready` is the one shared type: every plugin that acts on an entity says whether it could. Others are the plugin's own, such as workflow-dagu's `Scheduled` and `Suspend` or the run gate's `Admitted`. A condition has a severity, so an `Info` one never alarms.
- A status reported before the entity last changed is marked as possibly out of date until the plugin reports again.
- Status lives in the catalog's memory: plugins report again after a restart (every 2 minutes, and at once on a change).

## Security model

Core treats every request as untrusted, from inside as much as from outside: a plugin is trusted with nothing it does not prove on each call, and a plugin trusts only what core signs. There is no network position that grants access.

```mermaid
sequenceDiagram
    autonumber
    box rgba(14,165,233,0.08) Outside
        participant U as Browser
    end
    box rgba(37,99,235,0.08) kigumi core
        participant K as core
    end
    box rgba(124,58,237,0.08) Plugins
        participant A as Plugin A
        participant B as Provider B
    end

    U->>K: GET /a/page, session cookie, any X-Kigumi-* headers
    Note over K: authenticate (auth.v1), drop client X-Kigumi-*,<br/>drop other plugins' cookies
    K->>A: Bearer token of A, identity signed for A (jti 1)
    Note over A: accept only core's token,<br/>verify identity with /_kigumi/jwks
    A->>K: GET /_kigumi/cap/x.v1@B, Bearer token of A, identity (jti 1)
    Note over K: caller = A by its token, A declares x.v1,<br/>identity is for A, x.v1 not yet in chain of jti 1
    K->>B: Bearer token of B, identity re-signed for B (jti 2),<br/>X-Kigumi-Caller: A, chain [x.v1]
    B-->>K: answer (a call to x.v1 from B now is 508 capability_loop)
    K-->>A: answer
    A-->>K: page
    K-->>U: page
```

- **Every plugin has its own credential.** Core makes a random 256-bit token for each plugin at start, hands it over in `KIGUMI_TOKEN` and compares tokens in constant time. Core sends a plugin its own token on every request, so a plugin answers only core; a plugin's calls to core carry its token, so core always knows which plugin is calling.
- **Plugins never reach each other.** Managed plugins listen on unix sockets in a private runtime directory (mode `0700`); every call between plugins goes through core's capability proxy, which checks the caller's token and that the capability is in its `requires` or `optional` before anything is forwarded.
- **Identity is signed, short-lived and addressed.** Core signs each request's identity as an EdDSA JWT valid for 5 minutes, with the receiving plugin as its audience and a `jti` of its own. Plugins check it with the key at `/_kigumi/jwks`. A plugin may forward an identity only to core, which takes it only when it was signed for that plugin, then signs it afresh for the provider: an identity taken from one plugin is worthless at any other.
- **Nothing from the client is believed.** Core drops any `X-Kigumi-*` header a client sends, replaces `Authorization` with the plugin's token, removes cookies belonging to other plugins' sign-ins, and sets `X-Kigumi-Identity`, `X-Kigumi-Caller`, `X-Forwarded-For` (past trusted proxies only) and `X-Request-Id` itself.
- **The caller is named.** A provider sees `X-Kigumi-Caller` on every capability call.
- **Plugins are scoped like anyone.** A call a plugin makes for no user, forwarding no identity, is made as the service account kigumi.yml binds to it, or else as the plugin itself, `plugin:default/<name>`, an identity core alone signs, as a Kubernetes pod runs as a default service account when it names none. Providers check it as any caller, so policies say what each plugin may read and do, a stolen plugin token reaches only that, and the logs name the plugin. The exception is the trust root, the providers of `auth.v1`, `permission.v1` and `catalog.v1`, on which policies rest (the permission provider reads its policies from the catalog): their calls stay plain system calls, which providers do not scope, as do the operations a contract marks `x-kigumi-system` (`entity-status.v1`'s writes, which a plugin makes under its own name). kigumi.yml confirms each with `trustRoot: true`, so no plugin joins it unannounced, and `GET /_kigumi/status` lists them. Without a permission provider nothing is scoped.
- **What a plugin's process may do on the host is the platform's to limit.** A managed plugin runs as core's user and can read the other plugins' files; run a plugin you do not trust as much as core as an external one, in its own container ([operations.md](operations.md#trusting-plugins)).
- **A plugin acting for a person gets only what it declared.** When a plugin calls a capability with a person's identity, core withholds the contract's permissions the plugin's manifest `delegation` (narrowed by kigumi.yml) does not take, and denies every check of them on that call and on what follows from it: the person's rights, intersected with the plugin's declared ones, as an OAuth client's scopes. Which capabilities it may call at all is already its manifest's `requires` and `optional`.
- **Policies judge the catalog's facts.** A permission check names a catalog entity by ref; the permission provider reads it in full, so a plugin outside the trust root cannot shape the facts a policy judges, and an entity-shaped value it cannot swap is refused. The rest of a check is the asking plugin's account of its own action: the plugin that owns a permission is where it is enforced.
- **Least privilege by contract.** Capabilities reserved for core (`auth.v1`) or for plugins (`permission.v1`) cannot be called by anyone else. Browsers reach only capabilities whose contract is for them, and only the operations it lists; the few operations a core contract marks anonymous (`x-kigumi-anonymous`), such as those a command-line tool signs in with and a git host's webhooks, go through as nobody's, with no identity, cookie or caller's credential, limited by address. A user reaches a provider of a many-provider capability only when `plugin.access` allows it, and a scoped credential, such as an API token, only what its scopes and permissions allow, whichever plugin checks.
- **Call chains are followed.** A plugin may provide a many-provider capability and use its other providers, but core follows each caller's chain of capability calls by the `jti` of the identities it signs, and refuses a call to a capability already in the chain (`508 capability_loop`) or one more than 8 calls deep (`508 call_too_deep`), so no plugin, faulty or hostile, can make others call each other without end. A plugin calling itself is refused (`400 self_call`).
- **Machines hold no long-lived secrets.** A CI job need not keep an API token: it exchanges the token its own platform signs, such as a GitHub Actions ID token, for a service account's token that lasts an hour (`token-exchange.v1`, workload identity federation). The operator lists the platforms accepted, locked to the organisation; the account's team lists, in its `spec.federation`, which repositories and branches may act as it; both are reviewed changes, and the catalog flags a rule that would accept nothing. The provider checks the platform's signature, audience, times and claims and takes each platform token once, and tells a refused caller nothing of the rules.
- **Plugins keep their own state.** Each plugin has a private data directory (mode `0700`) that no other plugin is pointed at.

## Project layout

```
cmd/kigumi/             CLI entry point
internal/config/        kigumi.yml loading and validation
internal/manifest/      plugin manifest and config schema checks
internal/graph/         provides/requires resolution and boot order
internal/plugin/        managed process supervision and the plugin HTTP client
internal/registry/      live plugin state, mounts, capability providers, health monitor
internal/identity/      identity JWT signing, JWKS, plugin tokens
internal/entityref/     entity ref parsing (user:default/alice)
internal/server/        HTTP routing, reverse proxy, capability proxy, auth, metrics
internal/core/          boot sequence tying the above together
internal/testplugin/    echo plugin used as a test fixture
spec/                   OpenAPI documents: core's endpoints and the shared capability contracts
spec/catalog/           the entity contract: JSON Schemas of catalog entities, each built-in kind's spec
e2e/                    end-to-end test with the real binary
examples/               example kigumi.yml
```
