# Architecture

How kigumi fits together: the plugins and their contracts, how a request is routed and signed, how permissions are checked, and how core boots plugins.

## Platform map

```mermaid
flowchart LR
    user(["Browser / CLI"]) --> core

    subgraph core["kigumi core"]
        direction TB
        router["Routing · identity · plugin access"]
        proxy["Capability proxy"]
    end

    subgraph signin["Sign-in"]
        oidc["auth-oidc"]
        basic["auth-basic"]
        guest["auth-guest"]
    end

    subgraph catalogArea["Software catalog"]
        catalog["catalog"]
        srcgit["catalog-source-git"]
        srcfs["catalog-source-fs"]
        apidocs["catalog-api-docs"]
    end

    subgraph wf["Workflows"]
        workflows["workflows"]
        wfdagu["workflow-dagu"]
        catdagu["catalog-dagu"]
    end

    subgraph platform["Platform"]
        rbac["permission-rbac"]
        shell["ui-shell"]
        apiref["api-docs"]
    end

    subgraph external["External systems"]
        idp[("Identity provider")]
        git[("Git")]
        dagu[("Dagu")]
    end

    core -- "auth.v1" --> signin
    core -- "permission.v1" --> rbac
    core -- "ui.v1" --> shell
    catalog -- "catalog-source.v1" --> srcgit & srcfs
    catalog -- "catalog-entity-ui.v1" --> apidocs & catdagu & workflows
    workflows -- "workflow.v1" --> wfdagu
    oidc --> idp
    srcgit --> git
    wfdagu & catdagu --> dagu
```

Each arrow is a contract, labelled with its capability, pointing from the plugin that uses it to the ones that provide it. Every call between plugins goes through core, never directly. Not drawn, to keep the picture readable: most plugins also use `catalog.v1` (the catalog) and `permission.v1` (permission checks).

## Plugin model

Plugins integrate with kigumi in two ways, both over HTTP.

```mermaid
flowchart LR
    a["Plugin A<br/><small>requires catalog.v1</small>"]

    subgraph core["kigumi core"]
        host["Host APIs<br/><small>providers · jwks · permissions · me · nav</small>"]
        proxy["Capability proxy<br/><small>checks requires, re-signs identity</small>"]
    end

    b["Plugin B<br/><small>provides catalog.v1</small>"]

    a -- "1 host API call" --> host
    a -- "2 contract call<br/>/_kigumi/cap/catalog.v1/..." --> proxy
    proxy -- "forwarded" --> b
```

**Contracts (capabilities).** A capability is a named, versioned interface such as `catalog.v1`, defined as an OpenAPI file in [`spec/capabilities/`](../spec/capabilities). A plugin declares in its manifest what it `provides`, `requires` and can use when present (`optional`). Core checks the graph at startup, starts providers first, and routes each call to the provider. Callers don't know or care which plugin answers, so any provider can be swapped for another that honours the contract.

- **One provider** for most capabilities: `catalog.v1`, `permission.v1`, `ui.v1`.
- **Many providers** where it makes sense: `auth.v1`, `catalog-source.v1`, `catalog-entity-ui.v1`, `workflow.v1`. Callers list the providers and address each one by name.
- **Versioned names.** A breaking change is a new capability (`catalog.v2`), so old and new plugins can coexist.

**Host APIs.** Core also serves a small set of endpoints that plugins and UIs call directly:

| Endpoint | For |
|---|---|
| `/_kigumi/cap/<capability>/*` | Calling a contract, as the plugin or on behalf of the user |
| `/_kigumi/providers/<capability>` | Listing the providers of a many-provider capability |
| `/_kigumi/jwks` | Keys to verify the signed identity on each request |
| `/_kigumi/permissions` | Permissions every plugin declares |
| `/_kigumi/me`, `/_kigumi/nav` | The signed-in user, sign-in options and navigation, for UIs |
| `/_kigumi/apis` | API documents, for API docs |
| `/_kigumi/ui/*` | The shell's stylesheet, script and icons, for every page |

Host plugins add browser-side APIs of their own. [ui-shell](https://kigumi.sadman.xyz/kigumi-plugins) gives pages the `<kigumi-shell>` element (user, navigation, notifications, theme), and the catalog gives entity tabs and cards a `kigumi` object (fetch as the user, navigate, dialogs, confirmations, menu actions).

**Rules that keep it stable.** Host APIs stay small and only grow: new fields and endpoints are added, existing ones don't change. Plugins detect features instead of checking versions; an optional capability that isn't installed answers `404 capability_not_found`. SDKs, such as the Go [`authz`](https://kigumi.sadman.xyz/kigumi-plugins) package, only wrap these HTTP calls.

## Requests

```mermaid
flowchart LR
    B["Browser / CLI"] --> C

    subgraph C["kigumi core"]
        direction TB
        CFG["Config"]
        LC["Lifecycle"]
        AU["Auth + identity"]
        RT["Router"]
        CP["Capability proxy"]
        RG["Registry"]
    end

    C -- "unix socket" --> M1["Managed plugin"]
    C -- "unix socket" --> M2["Managed plugin"]
    C -- "HTTP + token" --> E1["Sidecar / remote plugin"]
```

Core has no feature logic of its own. A request comes in, core authenticates it (by asking the `auth.v1` plugin), finds the plugin that owns the path in its registry and reverse-proxies the request with a signed identity header. Managed plugins are child processes that listen on a unix socket in a private runtime directory. External plugins (sidecars or remote services) listen wherever they like and are reached over HTTP. The protocol is identical in both modes.

## Sign-in

```mermaid
sequenceDiagram
    participant B as Browser
    participant K as kigumi core
    participant A as Auth plugins
    participant C as catalog
    participant P as Plugin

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
    participant P as Plugin
    participant K as kigumi core
    participant R as permission-rbac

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
    participant K as kigumi core
    participant P as Plugins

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
    participant A as Plugin A
    participant K as kigumi core
    participant B as Provider B

    A->>K: GET /_kigumi/cap/catalog.v1/entities<br/>Bearer token of A, X-Kigumi-Identity
    Note over K: identify A by token, check A requires catalog.v1, verify identity
    K->>B: GET /_kigumi/cap/catalog.v1/entities<br/>Bearer token of B, identity re-signed for B, X-Kigumi-Caller: A
    B-->>K: response
    K-->>A: response
```

A plugin never talks to another plugin directly. Core authenticates the caller by its plugin token, checks that the capability is in the caller's `requires` or `optional`, and forwards the call to the provider with the identity re-signed for that provider and `X-Kigumi-Caller` set. A capability has one provider, except the few marked as many-provider (`auth.v1`, `catalog-source.v1`, `catalog-entity-ui.v1`), whose callers list the providers and address each one by name. This gives one place for auth, request IDs and error handling.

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
e2e/                    end-to-end test with the real binary
examples/               example kigumi.yml
SPEC.md                 design specification, including open questions
```
