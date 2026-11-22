# Architecture

How kigumi fits together: the plugins and their contracts, how a request is routed and signed, how permissions are checked, and how core boots plugins.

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
- **Many providers** where it makes sense: `auth.v1`, `catalog-source.v1`, `catalog-entity-ui.v1`, `workflow.v1`, `docs-source.v1`, `picker.v1`, `diagram.v1`, `signin-observer.v1`, `notify-channel.v1`, `entity-validator.v1`, `entity-defaults.v1`, `calendar-source.v1`. Callers list the providers and address each one by name.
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

A plugin never talks to another plugin directly. Core authenticates the caller by its plugin token, checks that the capability is in the caller's `requires` or `optional`, and forwards the call to the provider with the identity re-signed for that provider and `X-Kigumi-Caller` set. A capability has one provider, except the few marked as many-provider (`auth.v1`, `catalog-source.v1`, `catalog-entity-ui.v1`, `workflow.v1`, `docs-source.v1`, `picker.v1`, `diagram.v1`, `signin-observer.v1`, `notify-channel.v1`, `entity-validator.v1`, `entity-defaults.v1`, `calendar-source.v1`), whose callers list the providers and address each one by name. This gives one place for auth, request IDs and error handling.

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
- **The caller is named.** A provider sees `X-Kigumi-Caller` on every capability call. A call without a forwarded identity is the calling plugin acting for itself, never a user, and providers treat it so.
- **Least privilege by contract.** Capabilities reserved for core (`auth.v1`) or for plugins (`permission.v1`) cannot be called by anyone else. Browsers reach only capabilities whose contract is for them, and only the operations it lists; the few operations a core contract marks anonymous (`x-kigumi-anonymous`), such as those a command-line tool signs in with, go through as nobody's, with no identity, cookie or caller's credential, limited by address. A user reaches a provider of a many-provider capability only when `plugin.access` allows it, and a scoped credential, such as an API token, only what its scopes and permissions allow, whichever plugin checks.
- **Call chains are followed.** A plugin may provide a many-provider capability and use its other providers, but core follows each user's chain of capability calls by the `jti` of the identities it signs, and refuses a call to a capability already in the chain (`508 capability_loop`) or one more than 8 calls deep (`508 call_too_deep`), so no plugin, faulty or hostile, can make others call each other without end. A plugin calling itself is refused (`400 self_call`).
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
