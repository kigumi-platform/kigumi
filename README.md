# kigumi

A minimal, plugin-first internal developer platform.

*Kigumi* (木組み) is Japanese wood joinery: pieces that interlock by shape, with no nails or glue. That is the design goal here too. The core is a small Go binary that loads a YAML file, runs plugins, routes traffic to them and signs who the caller is. Everything else, including login and the software catalog, is a plugin that fits by contract. A plugin is any process that speaks HTTP, in any language.

Status: early development, core only. APIs will change.

## Features

- Single static Go binary. The only runtime dependencies are the plugins you configure.
- One YAML file (`kigumi.yml`), validated on load. Errors name the line and the YAML path. `${VAR}` expands from the environment.
- Language-agnostic plugins: any HTTP server that implements the plugin protocol (see [Writing a plugin](#writing-a-plugin)).
- Two run modes: managed (core starts and supervises the process on a unix socket) and external (core talks to a `url:`, with a bearer token).
- Capability wiring: plugins declare `provides` and `requires` (for example `catalog.v1`). Core resolves the graph, rejects unmet requirements and configures plugins providers-first.
- Mount-based routing: a plugin owns `<mount>/*` for its UI and `/api<mount>/*` for its API. Core forwards paths unchanged.
- Capability proxy: plugins call each other through core (`/_kigumi/cap/*`), and browsers call a capability rather than a specific plugin (`/api/_cap/*`).
- Authentication by delegation: plugins that provide `auth.v1` answer "who is this request?". Several can be installed at once (password, SSO, guest access, API tokens); core routes each request to the ones that can recognise it and signs the result.
- Signed identity forwarding: an EdDSA JWT in `X-Kigumi-Identity` with entity refs (`user:default/alice`), verifiable with the public key at `/_kigumi/jwks`.
- Authorization by delegation: a plugin that provides `permission.v1` answers "may this user do this?" for core and for other plugins; if it cannot answer, the answer is no.
- Optional catalog sign-in (`auth.users: catalog`): groups and profile come from the catalog's `User` entity.
- Plugin access check, on once a plugin provides `permission.v1` (everything is then denied unless its policies allow it): core asks the `permission.v1` provider whether the user may use each plugin, before proxying and when building the nav. Fails closed.
- Health polling, restart with exponential backoff, and `degraded` status for plugins whose provider is down.
- Per-plugin private data directory, passed as `KIGUMI_DATA_DIR`.
- Prometheus metrics at `/_kigumi/metrics`.
- `GET /_kigumi/me` reports the logged-in user, every way to log in (each auth plugin's `ui.entry`), where to send a user who is not logged in, and the logout URL of the plugin that logged the current user in, for UI shells. It never redirects; an anonymous caller gets `"user": null`.
- UI shell as a plugin: a plugin providing `ui.v1` serves the shell's stylesheet, script and icons; core exposes them publicly at `/_kigumi/ui/*` (no cookies forwarded, header allowlists both ways) and redirects `/` to the shell's mount.
- API docs: `GET /_kigumi/apis` lists core's OpenAPI document, the APIs of the plugins the caller may use (their own, from manifest `api.openapi`, and the catalog's at `/api/_cap/catalog.v1`) and the capability contracts, for an API docs plugin to render.
- CLI: `run`, `validate`, `plugins list`, `plugins health`, `version`.

## Why kigumi

| Project | What it is | Gap kigumi aims at |
|---|---|---|
| Backstage | Plugin-based portal (Node/React) | Heavy monolith. The catalog is core, frontend and backend are built and versioned together, and upgrades are painful. |
| OpenChoreo | Kubernetes-native, opinionated platform (Go) | Fixed opinions and runtime-first, with a thin portal side. |

Hosted portals (Port, Cortex, OpsLevel) are closed and not meant to be extended at the core. None of these is a tiny kernel where even the catalog is a swappable plugin. That is the niche: small, fast and composable. The trade-off is that a kernel is only useful once plugins exist, so the first-party plugins in [kigumi-plugins](https://kigumi.sadman.xyz/kigumi-plugins) matter as much as core. See [SPEC.md](SPEC.md) section 0 for the full comparison and the risks.

## Architecture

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

## Quick start

Prerequisites: Go 1.27 or newer, `make`, `curl`. All commands run from the repository root.

Build core and the echo test plugin (a tiny plugin that replies with a JSON description of every request it receives):

```sh
make build
go build -o bin/echo ./internal/testplugin/echo
```

Core refuses to start without an auth plugin. Real setups install one from kigumi-plugins (`auth-guest` lets everyone in as the guest identity); here a small wrapper turns the echo plugin into the same thing, an anonymous provider that answers `{"guest": true}`:

```sh
cat > bin/guest <<'EOF'
#!/bin/sh
export ECHO_MANIFEST='apiVersion: kigumi/v1
name: guest
version: 0.0.0
provides: [auth.v1]
auth:
  label: Continue as guest
  anonymous: true
'
export ECHO_AUTH_GUEST=1
exec "$(dirname "$0")/echo"
EOF
chmod +x bin/guest
```

Write a minimal config:

```sh
cat > kigumi.yml <<'EOF'
apiVersion: kigumi/v1
server:
  listen: 127.0.0.1:8080
plugins:
  - name: hello
    run: ./bin/echo
  - name: guest
    run: ./bin/guest
EOF
```

Validate it. `validate` never starts a process; it checks the dependency graph only for plugins that ship a `plugin.yml` next to the binary, and says so when it cannot:

```console
$ ./bin/kigumi validate
note: graph not checked, manifest unavailable for: hello, guest
ok
```

Run core (it logs JSON to stderr and stops cleanly on Ctrl-C or SIGTERM):

```sh
./bin/kigumi run
```

In another terminal:

```console
$ ./bin/kigumi plugins list
NAME   MOUNT   VERSION  STATUS  OPTIONAL
hello  /hello  0.0.0    ready   -
guest  /guest  0.0.0    ready   -

$ curl -s http://127.0.0.1:8080/_kigumi/health
{"status":"ok"}

$ curl -s http://127.0.0.1:8080/hello/world | grep -o '"X-Forwarded-Prefix":\[[^]]*\]'
"X-Forwarded-Prefix":["/hello"]
```

The full response from `/hello/world` also shows the headers core added: `Authorization` (the plugin's token), `X-Kigumi-Identity` (a signed JWT for `user:default/guest`, from the guest provider) and `X-Request-Id`. With no `mount:` in the config, a plugin mounts at `/<name>`. Core also created `data/hello/` next to `kigumi.yml` and passed it to the plugin as `KIGUMI_DATA_DIR`.

For a real setup, use the first-party plugins from [kigumi-plugins](https://kigumi.sadman.xyz/kigumi-plugins): `auth-basic` (username and password login; `auth-oidc` and `auth-guest` can sit next to it), `catalog` (the software catalog, provides `catalog.v1`) and `catalog-source-fs` (feeds it from YAML files). [`examples/kigumi.yml`](examples/kigumi.yml) wires them together with `auth.users: catalog`. Build the plugins, adjust the `run:` paths and run `kigumi validate -c examples/kigumi.yml`.

## Configuration

Core reads `kigumi.yml` from the current directory, or the file given with `-c`. Unknown keys are errors. Relative paths (`run`, `server.dataDir`) resolve against the config file's directory.

```yaml
apiVersion: kigumi/v1            # required, must be kigumi/v1

server:
  listen: :8080                  # host:port to serve on. Default ":8080"
  baseUrl: http://localhost:8080 # public URL, passed to managed plugins as KIGUMI_BASE_URL.
                                 # Default "http://localhost:<listen port>"
  dataDir: data                  # parent of per-plugin data dirs. Default "data"

auth:
  users: auth                    # "auth" (default) or "catalog"

permissions:
  pluginAccess: true             # default: on when a plugin provides permission.v1
  required: false                # true: refuse to start without a permission.v1 provider

plugins:                         # at least one
  - name: catalog                # required, ^[a-z][a-z0-9-]{0,62}$, unique, must equal the manifest's name
    run: ./plugins/catalog       # managed: path to the executable. Exactly one of run / url
    # url: http://catalog:8080   # external: http(s) URL
    # token: ${CATALOG_TOKEN}    # external only, required with url: bearer token core sends to the plugin
    mount: /catalog              # optional, default from the manifest, else "/<name>"
    requires: [permission.v1]    # optional, added to the manifest's requires
    sharedFs: false              # external only: allow a plugin whose manifest says runtime.localFs
    isolation: kit               # kit (default), frame or native: how other pages embed its UI extensions
    config:                      # optional, validated against the plugin's configSchema
      refresh: 30s
```

| Key | Default | Notes |
|---|---|---|
| `apiVersion` | none (required) | Must be `kigumi/v1`. |
| `server.listen` | `:8080` | Must be `host:port`. |
| `server.baseUrl` | `http://localhost:<port of listen>` | The public URL of core, for links and redirects. Given to managed plugins as `KIGUMI_BASE_URL`. Managed plugins reach core through `KIGUMI_CORE`, core's local address (the address its listener bound, a wildcard host mapped to loopback), never through this URL. |
| `server.dataDir` | `data` | Core creates `<dataDir>/<plugin name>/` (mode `0700`) for each managed plugin. |
| `auth.users` | `auth` | `catalog` takes groups and profile from the catalog `User` entity; boot fails if nothing provides `catalog.v1`. |
| `permissions.pluginAccess` | on when a plugin provides `permission.v1` | Core checks `plugin.access` with the `permission.v1` provider before proxying to a plugin and when building the nav. `false` turns it off; `true` without a provider fails boot (and `kigumi validate`). |
| `permissions.required` | `false` | `true` fails boot (and `kigumi validate`) when nothing provides `permission.v1`. |
| `plugins[].name` | required | Also the default mount (`/<name>`). |
| `plugins[].run` / `url` | exactly one | `run` starts a managed child; `url` registers an external plugin. |
| `plugins[].token` | none | Required with `url`, not allowed with `run`. Managed plugins get a random token per run. |
| `plugins[].mount` | manifest `mount`, else `/<name>` | Must start with `/`, must not end with `/`, must not be `/`, and must not be on or under `/api`, `/_kigumi` or `/_cap` (a mount under `/_cap` would put the plugin's API on `/api/_cap/*`, which is the browser capability route). Mounts must be unique. |
| `plugins[].requires` | none | Extra capabilities, added to the manifest's. Each must look like `name.v1`. |
| `plugins[].sharedFs` | `false` | External plugins whose manifest sets `runtime.localFs: true` are refused unless this is `true`. |
| `plugins[].isolation` | `kit` | How other plugins' pages embed this plugin's UI extensions (catalog entity tabs and cards). `kit` and `frame` run them sandboxed, able to call only the plugin's own API: `kit` has the page draw them with its UI kit, as part of itself, `frame` shows them in a frame of their own (and is used for extensions not made of the kit). `native` puts them in the page with the user's whole session; use it only for plugins you trust as much as core. |
| `plugins[].config` | `{}` | Checked against the manifest's JSON Schema, with the schema's defaults applied, before it is pushed. A plugin only ever receives its own section. |

Behaviours worth knowing:

- Every `${NAME}` in a string value is replaced from core's environment. An unset variable is a config error. The result is always a string, so `${VAR}` works in string fields only: in a boolean or number field (`permissions.pluginAccess`, a numeric `config` value) it is a type error.
- Core does not hot-reload the file. Restart to apply changes.
- `auth.users: catalog` looks up the `User` entity for the authenticated `sub` through `catalog.v1`. Groups come from its `memberOf` relations, `name` and `email` from `spec.profile`, and the auth plugin's own groups are ignored. A user without an entity is treated as not logged in (and no further auth plugin is asked). Catalog lookups are cached for 30 seconds per user.
- With the plugin access check on: a denied plugin answers `403 forbidden` (JSON for `/api/*`, a small HTML page for UI paths) and is left out of `/_kigumi/nav` and `/` (the plugin list `/` shows when no `ui.v1` shell is installed; with a shell, `/` redirects to it), which then also require an identity (anonymous `/_kigumi/nav` gets `401`). If the provider cannot answer, requests get `503 permission_unavailable` (never allowed). The auth plugins' mounts, `/_kigumi/*` and browser capability calls (`/api/_cap/*`) are not checked. Answers are cached for 10 seconds per user and plugin, so a policy change applies up to 10 seconds after the provider has reloaded it (the provider's own reload delay comes first).
- Authentication routing: for each request core asks the auth plugins whose session cookies (manifest `auth.cookies`) the request carries; if none of them recognises the caller and the request has an `Authorization` header, every other auth plugin; then the plugins marked `auth.anonymous`. Each group goes in `kigumi.yml` order and the first answer that is not `null` wins. A failing plugin that is asked fails the request with `503 auth_unavailable`.
- A request nobody recognises gets `302` to the login page for UI paths, `401 unauthenticated` for `/api/*`. The login page is the `ui.v1` shell's chooser (`<shell mount>/login`) when there are two or more auth plugins with a `ui.entry` and a shell is installed, otherwise the first auth plugin's `<mount><ui.entry>`; `next=<path>` is appended. With no login page at all it is `401`. Every auth plugin's mount and the chooser stay reachable without a login.
- An auth plugin answering `{"guest": true}` (like `auth-guest`) logs the request in as `user:default/guest` in `group:default/guest` with the claim `guest: true`. A guest is logged in: no redirect, and plugins decide what a guest may do.
- An auth plugin's session cookies reach only that plugin: core strips every cookie an auth plugin declares from requests to all other plugins.
- One sign-in per browser: when an auth plugin sets its session cookie, core expires the other auth plugins' cookies (signing in with a password ends a guest session); a `POST` to any auth plugin's `ui.logout` expires all of them.
- Request paths containing `.`, `..` or empty segments get `400 bad_path` before routing.

## Writing a plugin

A plugin is an HTTP server. The protocol, in brief:

| Endpoint | Purpose |
|---|---|
| `GET /_kigumi/manifest` | The plugin's manifest (YAML or JSON). |
| `GET /_kigumi/health` | `200` when ready for traffic, `503` otherwise. A plugin answers `503` until it has received its config. |
| `PUT /_kigumi/config` | Core delivers the validated config as JSON, defaults applied. The plugin applies it and becomes ready. |
| `<mount>/*` | The plugin's UI. Core forwards the full path (no prefix stripping). |
| `/api<mount>/*` | The plugin's API. |
| `/_kigumi/cap/ui.v1/<file>` | Only for a `ui.v1` provider: the shell's static files, which core serves at `/_kigumi/ui/<file>`. |
| `/_kigumi/cap/<capability>/*` | One subtree per capability the plugin provides (also for calls addressed as `<capability>@<plugin>`: core strips the suffix). |

Manifest example:

```yaml
apiVersion: kigumi/v1
name: hello                 # must equal the name in kigumi.yml
version: 0.1.0              # required
description: Says hello
provides: [greet.v1]        # capabilities this plugin implements (one provider each, except the many-provider ones)
requires: []                # capabilities it needs; providers boot first
optional: []                # capabilities used only when installed; never affects boot order
mount: /hello               # optional, default "/<name>"
runtime:
  localFs: false            # true: needs core's filesystem; external only with sharedFs: true
ui:
  entry: /                  # path under the mount that serves the UI
  nav:
    label: Hello            # shown on the root page and at /_kigumi/nav
    icon: smile
    order: 10
public: [/assets/]          # optional: paths under the mount served without a user (files sandboxed frames load)
configSchema:               # JSON Schema for the plugin's `config:` section
  type: object
  properties:
    greeting: { type: string, default: hello }
```

`public` paths (at most 8; one ending in `/` covers everything below it) are served to anyone on `GET`/`HEAD`: no login or plugin access check, no cookies or identity forwarded, only a few headers either way, and `Access-Control-Allow-Origin: *`. They are for static files, such as the modules of UI extensions that run in sandboxed frames.

An `auth.v1` provider must also have an `auth` section (and no other plugin may):

```yaml
ui:
  entry: /login             # its login page; without ui.entry it is no login option but still authenticates (e.g. API tokens)
  logout: /logout           # POST here signs out; /_kigumi/me offers it to users this plugin logged in
api:
  openapi: /openapi.json    # optional: its OpenAPI document, served at /api<mount>/openapi.json; paths relative to /api<mount>
auth:
  label: Sign in with Acme SSO   # 1 to 64 characters, shown on the login chooser
  cookies: [kigumi_oidc]         # 0 to 8 session cookie names it sets; it is asked about requests carrying them
  anonymous: false               # true: also asked about requests no other auth plugin recognised
```

A managed plugin may ship the same document as `plugin.yml` next to its binary, which lets `kigumi validate` check the whole graph without starting anything. The manifest `name` must equal the configured name, `provides`, `requires` and `optional` must not overlap, and capability names look like `catalog.v1`.

Environment for managed plugins. Plugins receive only an allowlisted part of core's environment (`PATH`, `HOME`, `USER`, `LANG`, `LC_*`, `TZ`, `TMPDIR`, `SSL_CERT_FILE`, `SSL_CERT_DIR`) plus the variables below; secrets go through `${VAR}` in that plugin's config.

| Variable | Value |
|---|---|
| `KIGUMI_PLUGIN_NAME` | The configured name. |
| `KIGUMI_LISTEN` | `unix:<absolute socket path>`. Listen there. |
| `KIGUMI_CORE` | Core's local address, for capability calls: the address core's listener bound, with a wildcard host (`0.0.0.0`, `::`) replaced by `127.0.0.1` (`::1`); a specific listen IP is used as it is. |
| `KIGUMI_BASE_URL` | Core's public URL (`server.baseUrl`), for links and redirects. |
| `KIGUMI_TOKEN` | The plugin's bearer token. |
| `KIGUMI_CONFIG` | The plugin's config as JSON, defaults applied (`{}` before the manifest is known). |
| `KIGUMI_DATA_DIR` | Absolute path of the plugin's private data directory. Keep durable state here. |

Request rules:

- Every request core sends to a plugin, control calls and forwarded traffic alike, carries `Authorization: Bearer <that plugin's token>`. Reject requests without it, so only core can reach the plugin. Core drops the client's own `Authorization` header.
- Core adds these headers to proxied requests, and deletes any `X-Kigumi-*` header sent by the client:

  | Header | Meaning |
  |---|---|
  | `X-Forwarded-Prefix` | The plugin's mount. Build all links from it. |
  | `X-Kigumi-Identity` | Signed JWT (EdDSA, valid 5 minutes, audience = plugin name). Claims: `sub` (`user:default/alice`), `groups` (`group:default/dev`), `guest`, `name`, `email`, `idp` (the auth plugin that logged the user in). Omitted on auth providers' mounts and the login chooser when nobody is logged in, and on a capability call whose caller forwarded none (see below). Verify it with the key at `GET /_kigumi/jwks`. |
  | `X-Request-Id` | Trace ID. Pass it on when you call other plugins. |
  | `X-Kigumi-Caller` | On capability calls only: the calling plugin's name. Core's own calls (catalog user lookups) use `kigumi`. |

- To call a capability, send the request to `{KIGUMI_CORE}/_kigumi/cap/<capability>/...` with your own bearer token, optionally forwarding the `X-Kigumi-Identity` you received (core rejects one issued for another plugin with `401 invalid_identity`). The capability must be in your `requires` or `optional`; for an optional one, expect `404 capability_not_found` when nothing provides it and `503 provider_unavailable` when the provider is not ready (including while it boots, so `404` always means not installed). `auth.v1` is reserved for core and cannot be called by plugins or browsers, and `permission.v1` is reserved for plugins and core, so browsers cannot call it (`403 capability_reserved`); a plugin UI that wants to hide controls asks its own backend, which calls `permission.v1`. A capability call without a forwarded identity is a system call made by the calling plugin on its own behalf: providers see only `X-Kigumi-Caller` and must treat it as that plugin, never as a user.
- A many-provider capability (`auth.v1`, `catalog-source.v1`, `catalog-entity-ui.v1`) may have any number of providers; requiring it needs at least one, and you are configured after all of them. List them with `GET {KIGUMI_CORE}/_kigumi/providers/<capability>` (your bearer token; the capability must be in your `requires` or `optional`), which answers `{"items":[{"name":"catalog-source-fs","status":"ready","mount":"/fs"}]}` in `kigumi.yml` order (`{"items":[]}` when there are none; `mount` only for plugins with one). Forward the user's `X-Kigumi-Identity` to list only the providers that user may access (`plugin.access`), then call each one at `{KIGUMI_CORE}/_kigumi/cap/<capability>@<plugin>/...`. The provider receives the path without `@<plugin>`. Without `@<plugin>` the call is `400 provider_required`; a plugin that does not provide the capability is `404 capability_not_found`. `@<plugin>` naming the provider of a single-provider capability also works. Browsers cannot call many-provider capabilities (`403 capability_reserved`).
- To provide `auth.v1`, add the `auth` manifest section and implement `POST /_kigumi/cap/auth.v1/authenticate`. Core sends `{"method","path","host","headers":{"Cookie":[...],"Authorization":[...]}}`, with only the cookies your manifest declares, and expects `200 {"identity":{"sub":"alice","groups":["dev"]}}`, `200 {"identity":null}` when you do not recognise the caller, or `200 {"guest":true}` to let the caller in as the guest identity. Anything else (including `guest` together with an identity), or no answer within 2 seconds, becomes `503 auth_unavailable` (fail closed). A plain `alice` is normalized to `user:default/alice`.
- Contracts for the shared capabilities are OpenAPI files: [`spec/capabilities/auth.v1/openapi.yml`](spec/capabilities/auth.v1/openapi.yml), [`spec/capabilities/catalog.v1/openapi.yml`](spec/capabilities/catalog.v1/openapi.yml), [`spec/capabilities/catalog-source.v1/openapi.yml`](spec/capabilities/catalog-source.v1/openapi.yml), [`spec/capabilities/catalog-entity-ui.v1/openapi.yml`](spec/capabilities/catalog-entity-ui.v1/openapi.yml), [`spec/capabilities/permission.v1/openapi.yml`](spec/capabilities/permission.v1/openapi.yml) and [`spec/capabilities/ui.v1/openapi.yml`](spec/capabilities/ui.v1/openapi.yml).

Errors generated by core always have this shape, with a snake_case code:

```json
{"error":{"code":"plugin_unavailable","message":"plugin hello is not available"}}
```

Codes you may see include `bad_path`, `bad_capability` and `provider_required` (400), `unauthenticated` (401), `forbidden`, `capability_reserved` and `capability_not_required` (403), `not_found` and `capability_not_found` (404), `auth_unavailable`, `permission_unavailable`, `plugin_unavailable` and `provider_unavailable` (503), and `plugin_unreachable` and `provider_unreachable` (502).

Core serves a few endpoints of its own under `/_kigumi/`, described in [`spec/core/openapi.yml`](spec/core/openapi.yml): `health` (200 when every plugin is `ready`, else 503 with per-plugin status), `plugins` (JSON list with name, mount, version and status; no error details, as they contain socket paths and URLs), `nav`, `apis` and `openapi/<name>.yml` (API documents), `providers/<capability>` (for plugins, see above), `jwks` and `metrics` (Prometheus: `kigumi_requests_total`, `kigumi_request_duration_seconds`, `kigumi_plugin_up`). `health` and `jwks` also answer `HEAD`. The request counters cover requests forwarded to a plugin; requests core rejects itself (401, 503 and so on) are not counted. While core boots, a request to the mount of a plugin that is not registered yet gets `503 starting`. Core logs each proxied request at `INFO`, except capability calls a plugin makes without a forwarded identity (system calls), which are logged at `DEBUG` unless they fail. Plugin statuses are `starting`, `ready`, `degraded` (healthy, but a required provider, or any provider of a required many-provider capability, is not ready), `unhealthy` and `stopped`.

[`internal/testplugin/echo`](internal/testplugin/echo/main.go) is a minimal reference implementation in about 200 lines of Go. Its behaviour is set through the environment: `ECHO_MANIFEST` replaces the manifest, `ECHO_AUTH_SUB` and `ECHO_AUTH_GROUPS` (or `ECHO_AUTH_GUEST=1` for `{"guest": true}`) make it answer `auth.v1`, only for requests carrying the cookie `ECHO_AUTH_COOKIE` or the bearer token `ECHO_AUTH_BEARER` when those are set, and `ECHO_CATALOG_USERS` makes it answer `catalog.v1` user lookups; `ECHO_RELAY=1` makes it replay requests under `/relay/` to core with its own token, so a test can call capabilities as that plugin. The end-to-end test in [`e2e/`](e2e/e2e_test.go) shows them in use. The first-party plugins in [kigumi-plugins](https://kigumi.sadman.xyz/kigumi-plugins) are real examples.

## CLI

| Command | What it does |
|---|---|
| `kigumi run [-c kigumi.yml]` | Boot core and serve until SIGINT or SIGTERM, then stop plugins in reverse dependency order (SIGTERM, SIGKILL after 10 s each, and after 60 s in total). Logs are JSON on stderr; plugin output is logged at `INFO` with a `plugin` attribute; a stderr line that is a JSON object with a `level` field (`debug`, `info`, `warn` or `error`) is logged at that level. |
| `kigumi validate [-c kigumi.yml]` | Check the config. Where a managed plugin has a `plugin.yml` next to its binary, also check the manifest, the plugin's config against its schema, the dependency graph and the auth rules. Never starts a process. Exits 1 on any error. |
| `kigumi plugins list [--addr URL] [-c file]` | Table of name, mount, version, status and optional capabilities from a running core. |
| `kigumi plugins health [--addr URL] [-c file]` | One line per plugin; exits 1 if any plugin is not `ready`. |
| `kigumi version` | Print the version. |

The core address for `plugins` is `--addr`, else derived from `server.listen` in the config given with `-c`, else `http://127.0.0.1:8080`.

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

## Roadmap

- Entity UI extensions: plugins add tabs and cards to the catalog pages of matching entities.
- Workflows and actions (scaffolding is one use of them).
- TechDocs and API docs plugins.
- SDKs for plugin authors in Go, Python and TypeScript.
- Web-component UI integration in addition to page-per-plugin.

Details, open questions and the full design are in [SPEC.md](SPEC.md).

## Contributing

Issues and pull requests are welcome. Run `make test` (and `make vet`) before opening a PR; `go test -short ./...` skips the end-to-end test. Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/), for example `feat(config): add server.dataDir`.

## License

License: TBD
