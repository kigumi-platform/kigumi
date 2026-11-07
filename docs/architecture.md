# Architecture

How core routes requests, boots plugins and connects them through capabilities.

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
