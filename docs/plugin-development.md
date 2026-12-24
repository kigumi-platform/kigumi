# Writing a plugin

A plugin is an HTTP server that speaks the kigumi plugin protocol. This page covers the endpoints, the manifest, the environment, request rules and errors. The protocol itself is [spec/plugin/openapi.yml](../spec/plugin/openapi.yml).

## Try it with the echo plugin

The echo plugin is a tiny test plugin that replies with a JSON description of every request it gets, so you can see what core sends a plugin.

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

Run core (it logs JSON to stderr, `--log-level debug` for more, and stops cleanly on Ctrl-C or SIGTERM):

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

## Endpoints

| Endpoint | Purpose |
|---|---|
| `GET /_kigumi/manifest` | The plugin's manifest (YAML or JSON). |
| `GET /_kigumi/health` | `200` when ready for traffic, `503` otherwise. A plugin answers `503` until it has received its config. The body is `{"status": "..."}`, optionally with `conditions` (see [Health and self-healing](#health-and-self-healing)). |
| `PUT /_kigumi/config` | Core delivers the validated config as JSON, defaults applied. The plugin applies it and becomes ready. |
| `GET /_kigumi/metrics` | Only with `telemetry.metrics` in the manifest: the plugin's Prometheus metrics, in the text format or, when it can, the delimited protobuf core asks for first (see [Metrics](#metrics)). |
| `<mount>/*` | The plugin's UI. Core forwards the full path (no prefix stripping). |
| `/api<mount>/*` | The plugin's API. |
| `/_kigumi/cap/ui.v1/<file>` | Only for a `ui.v1` provider: the shell's static files, which core serves at `/_kigumi/ui/<file>`. |
| `/_kigumi/cap/<capability>/*` | One subtree per capability the plugin provides (also for calls addressed as `<capability>@<plugin>`: core strips the suffix). |

## Manifest

```yaml
apiVersion: kigumi/v1
name: hello                 # must equal the name in kigumi.yml
version: 0.1.0              # required
description: Says hello
title: Hello                # optional, at most 40 characters: the plugin's name for people where it has no nav label, such as in API docs and token forms
provides: [greet.v1]        # capabilities this plugin implements (one provider each, except the many-provider ones)
requires: []                # capabilities it needs; providers boot first
optional: []                # capabilities used only when installed; never affects boot order
mount: /hello               # optional, default "/<name>"
permissions:                # optional, at most 64: the plugin's own permission.v1 permissions (see Permissions)
  - name: hello.greetings.read     # <plugin>.<resource>.<verb>: named for the plugin; verbs: read, discover, create, update, delete, manage, start, stop, use
    description: See the greetings
  - name: hello.greetings.manage
    description: Change the greetings everyone sees
    implies: [hello.greetings.read]  # optional: others of its own, on the same resource, that holding it grants too
    # resource: catalog-entity     # optional: the resource type it is checked on; none for a global permission
delegation:                 # optional: by capability it requires or uses, the contract permissions it takes for a person (see Delegation)
  catalog.v1: [catalog.entity.read]
runtime:
  localFs: false            # true: needs core's filesystem; external only with sharedFs: true
ui:
  entry: /                  # path under the mount that serves the UI
  nav:
    label: Hello            # shown on the root page and at /_kigumi/nav
    icon: smile
    order: 10
  menu:                     # optional, at most 8: links in the user menu
    - label: Hello settings # 1 to 40 characters
      path: /settings       # under the mount
      section: account      # account (default): a section of the person's Settings; admin or help: in the user menu; guests see help only
      icon: settings        # optional, one of the shell's icons
      order: 10             # optional, within the section; ties by label
      permission: hello.greetings.manage # optional: a global permission listed in permissions, or core's core.sessions.manage, core.events.watch, core.status.read or core.plugins.restart; shown only to holders (nobody without permission.v1)
      # anyPermission: [hello.reports.read, hello.users.read] # instead of permission: shown to holders of any (1 to 8)
  header:                   # optional, at most 2: icons in the shell's top bar
    - id: inbox             # the item's name, for the shell's config
      label: Notifications  # its tooltip
      path: /               # under the mount
      icon: bell            # required, one of the shell's icons
      panel: inbox.v1       # optional: a capability you provide that the shell may draw as a dropdown; core gives it no meaning
public: [/assets/]          # optional: paths under the mount served without a user (files sandboxed frames load)
notifications:              # optional: topics you send notifications on (notify.v1)
  - id: report-ready        # lower-case; named <plugin>.<id> elsewhere
    title: Report ready     # up to 60 characters, shown in users' preferences
    description: A report you asked for is ready
    required: false         # true: users cannot turn it off (such as a credential leak)
events:                     # optional: event types you publish and watch (see Events)
  publishes:                # at most 32
    - type: hello.greeting.changed.v1  # <name>.<words>.v<N>; a breaking change is a new version, the old kept until watchers move
      description: A greeting changed
      visibility: plugins   # plugins (default) or browser: the users and groups each event names hear it in their browsers, without data
      schema:               # optional JSON Schema of the data; without one events carry none
        type: object
        properties: { id: { type: string } }
  subscribes: [catalog.*]   # at most 32: types, or prefixes ending in .*, you may watch
telemetry:                  # optional: what the plugin tells core of itself
  metrics:                  # it serves Prometheus metrics at GET /_kigumi/metrics (see Metrics)
    prefix: hello           # optional: what its own metrics' names start, before _; default the name, with - as _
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
  openapi: /openapi.json    # its OpenAPI document, served at /api<mount>/openapi.json; paths relative to /api<mount>. Set it if users or tools call your API: API docs list it, and the API token form offers your plugin as its own choice; without it a token reaches your API only with access to every plugin
auth:
  label: Sign in with Acme SSO   # 1 to 64 characters, shown on the login chooser
  cookies: [kigumi_oidc]         # 0 to 8 session cookie names it sets; it is asked about requests carrying them
  anonymous: false               # true: also asked about requests no other auth plugin recognised
  sessions: core                 # optional: hand each sign-in to core, which keeps the session (needs ui.entry)
  revalidate: 1m                 # optional, with sessions: core: how often core asks whether a session still stands
  logout: true                   # optional, with sessions: core: hear of sign-outs, to end them at the identity provider too
  lookup: true                   # optional: answer who a user is now (auth.v1 user), for API tokens and other delegated credentials
  login: false                   # optional: ui.entry is no sign-in page, only pages for signed-in users (e.g. managing API tokens)
  serviceAccounts: true          # optional: hand over service accounts (serviceaccount: subs); one plugin at most, not with sessions: core
```

With `sessions: core` the plugin only signs users in; core keeps the session, so the operator's `auth.sessions` policy, sign-out and session ends apply the same whatever plugin signed a user in:

1. `/_kigumi/me` lists the plugin's login as `/_kigumi/login?provider=<name>`. Core gives the browser a login cookie and sends it to `ui.entry` with `?login=<id>`.
2. Once the plugin has signed the user in, it calls `POST {KIGUMI_CORE}/_kigumi/login/tickets` with its bearer token and `{"login":"<id>","identity":{"sub":"alice","groups":["dev"]}}`, plus optionally `externalId` (its own name for the sign-in, such as an OIDC `sid`) and `notAfter` (when the session must end at the latest). The identity is checked as an `authenticate` answer is. With `idpGroups`, core answers `503 catalog_unavailable` while it cannot tell yet which groups they map to (the catalog cannot be asked or has not read every source, and has not answered completely since core started): show the user an error and let them sign in again shortly.
3. It redirects the browser to the `redirect` it gets back (`/_kigumi/login/complete?ticket=…`). Core checks the ticket against the login cookie, so a sign-in finishes only in the browser that started it, sets its session cookie (which never reaches plugins) and sends the user on.

Core signs users out at `POST /_kigumi/logout`. Such a plugin still answers `authenticate`, for requests with an `Authorization` header.

With `revalidate`, core asks the plugin at `POST /_kigumi/cap/auth.v1/session` with `{"sub","externalId"}`, at most that often per session, whether the session still stands: `200 {"identity":{...}}` with the user's current groups and profile (never another `sub`), or `200 {"identity":null}` to end it. That is how a removed user or a changed password signs out within the interval. If the plugin cannot answer, the session keeps working for up to twice the interval since its last answer, then gets `503 auth_unavailable` until the plugin answers again.

With `logout: true`, core tells the plugin when a user signs out, after ending the session: `POST /_kigumi/cap/auth.v1/logout` with `{"sub","externalId"}`. The plugin answers `200 {"redirect":null}`, or a URL to send the browser to instead of `/`, such as its identity provider's end-session endpoint: an absolute `https` URL (`http` on a loopback host) or a path on this site. Core waits up to 2 s; the user is signed out whatever the plugin answers.

With `lookup: true`, the plugin answers `POST /_kigumi/cap/auth.v1/user` with `{"sub"}`: `200 {"identity":{...}}` with the user's current groups and profile (never another `sub`), `200 {"identity":null}` when it no longer knows them, or `200 {"unknown":true}` when it cannot tell for this user (such as for want of a refresh token). Delegated credentials, such as API tokens, act as their owner as core knows them: from the owner's latest signed-in request, or this answer. Core asks the plugin that last signed the owner in once that is older than `auth.credentials.ownerRefresh`; a user the plugin no longer knows has their credentials refused until they sign in again, and an `unknown` answer or no answer leaves what core knew in force up to `auth.credentials.ownerMaxIdle`; whatever the answer, core asks again only after another `ownerRefresh`. Implement it when the plugin can say whether a user still exists, such as from a user list or by asking its identity provider; without it, credentials stop `ownerMaxIdle` after their owner was last seen signed in.

When a sign-in ends at the identity provider instead, such as through OIDC back-channel logout, the plugin calls `POST {KIGUMI_CORE}/_kigumi/sessions/end` with its bearer token and `{"externalId":"<id>"}`, which ends the sessions it started with that `externalId` and answers `{"ended":<n>}`.

A managed plugin should ship the same document as `plugin.yml` next to its binary, which lets `kigumi validate` check the plugin's `config` against its `configSchema`, its mount and the whole graph without starting anything, as CI does before a deploy. The usual way: a `--manifest` flag that prints the manifest as JSON (a YAML document too) without needing a token, config or core, and a build step that writes it, `bin/<name> --manifest > bin/plugin.yml` (every plugin in kigumi-plugins does this). The file's `name` is the plugin's default; `validate` uses the configured name, as core does with `KIGUMI_PLUGIN_NAME`. An external plugin has no binary next to the config, so publish the `--manifest` output with every release: operators keep it with their config as `plugins[].manifest`, and core warns when the running plugin's manifest no longer matches it. In a manifest, `provides`, `requires` and `optional` must not overlap, and capability names look like `catalog.v1`.

## Environment

Plugins receive only an allowlisted part of core's environment (`PATH`, `HOME`, `USER`, `LANG`, `LC_*`, `TZ`, `TMPDIR`, `SSL_CERT_FILE`, `SSL_CERT_DIR`) plus the variables below; secrets go through `${VAR}` in that plugin's config.

| Variable | Value |
|---|---|
| `KIGUMI_PLUGIN_NAME` | The configured name. Report it as the manifest `name`. |
| `KIGUMI_LISTEN` | `unix:<absolute socket path>`: a socket of the plugin's own, in a folder core makes for its plugins alone (mode `0700`), removed when core stops. Listen there, readable by the plugin only (`0600`). |
| `KIGUMI_CORE` | Core's local address, for capability calls: the address core's listener bound, with a wildcard host (`0.0.0.0`, `::`) replaced by `127.0.0.1` (`::1`); a specific listen IP is used as it is. |
| `KIGUMI_BASE_URL` | Core's public URL (`server.baseUrl`), for links and redirects. |
| `KIGUMI_TIMEZONE` | The IANA zone (`timezone`, default `UTC`) for times the plugin writes as text for people when no person's or group's zone applies. The Go SDK's `timezone` package reads it; see [Time zones](time-zones.md). |
| `KIGUMI_TOKEN` | The plugin's bearer token. |
| `KIGUMI_CONFIG` | The plugin's config as JSON, defaults applied (`{}` before the manifest is known). |
| `KIGUMI_DATA_DIR` | Absolute path of the plugin's private data directory. Keep durable state here. |
| `KIGUMI_LOG_LEVEL` | `debug`, `info`, `warn` or `error`: the level to log at (`telemetry.log.level`, or the plugin's `plugins[].telemetry.log.level`). |

A plugin has a default name, but reports `KIGUMI_PLUGIN_NAME` when it is set, and uses it wherever it names itself, such as `/_kigumi/login?provider=<name>`. Then one binary runs as several plugins, such as two `auth-oidc` instances for two identity providers, each with its own `mount`.

A plugin never chooses its own address: one fixed in its code is one another plugin may have fixed too. Core gives a managed plugin its socket in `KIGUMI_LISTEN`, so managed plugins use no ports at all and cannot collide. An external plugin (`plugins[].url`) serves where whoever deploys it says, with `-listen` or `KIGUMI_LISTEN`, such as a Kubernetes Service's port; the Go SDK's `listener` reads it, and a plugin given no address exits with code 2 and says so. Use `-listen 127.0.0.1:0` for any free port; the plugin logs the one it took.

An external plugin gets the variables above from whoever deploys it, not from core. Two more make it easy to run in a container:

- **`KIGUMI_TOKEN_FILE`:** a file holding the token, read when `KIGUMI_TOKEN` is not set, so the token can come from a mounted secret instead of the environment, where `docker inspect` and `/proc` show it. The Go SDK's `envfile` reads it.
- **`-probe`:** the plugin's binary, run with `-probe`, asks the plugin serving on its address for `/_kigumi/health` with its own token, and exits `0` when it is ready. A container's health check runs it, so neither curl nor the token is in the probe's spec. The Go SDK's `listener.Probe` does it.

Every plugin in kigumi-plugins has both, and a test there fails a plugin that does not. See [Running in containers](containers.md).

## Developing a plugin

Run the plugin you work on as a managed plugin of a kigumi on your machine, as every other: give `plugins[].run` the path you build it to, and core gives it its socket, token and config. After each change, build it again and restart it alone, without restarting core or the other plugins:

```sh
go build -o bin/hello ./hello && kigumi plugins restart hello
```

`kigumi plugins restart` (`POST /_kigumi/plugins/<name>/restart`, for users with `core.plugins.restart`) ends the plugin's process gracefully and starts it again at once, from its executable as it is now, then pushes its config again once it answers; it waits until the plugin is ready and says so (`--wait=false` not to). Its restart counts with reason `Requested`, never as a crash, so it does not back off. A new config schema, version, UI or API in the rebuilt plugin is taken at once; what it provides, requires or mounts, or its auth routing, was fixed when core started, so core logs that it changed and it takes a restart of core. To rebuild on every save, run that command from any file watcher, such as `watchexec -e go -- 'go build -o bin/hello ./hello && kigumi plugins restart hello'`. `kigumi plugins status hello` shows the plugin in full: its status, each condition with its message, and its last restart with why.

## Logging

Write logs to stderr, one JSON object per line, at the level in `KIGUMI_LOG_LEVEL`. Core reads each line as a record: its `level` (`DEBUG`, `INFO`, `WARN`, `ERROR`), its `msg` and its other fields, and logs it in core's format (`telemetry.log.format`) with the plugin's name as `plugin`. Core stamps the time itself, so `time` is dropped, and a field of your own named `plugin` becomes `plugin_field`. Any other line, and anything on stdout, is logged as text at `INFO`. Go's `slog.NewJSONHandler(os.Stderr, …)` writes exactly this.

Put `request_id`, from the `X-Request-Id` core sends with each request, on the logs of a request, so it can be followed from core's log line into yours. Never log tokens, cookies, `X-Kigumi-Identity` or secrets from your config.

## Metrics

A plugin with `telemetry.metrics` in its manifest serves Prometheus metrics at `GET /_kigumi/metrics`, in the text format, which every Prometheus library writes. Core asks first for Prometheus's delimited protobuf (`Accept: application/vnd.google.protobuf; proto=io.prometheus.client.MetricFamily; encoding=delimited`), which keeps exemplars: a histogram observed with its trace's `trace_id` as an exemplar then leads from a slow bucket on a dashboard to the trace, as core's own do. Prometheus's client libraries answer that `Accept` by themselves; the Go SDK's `metrics` package adds the exemplars. Only core reaches a plugin's `/_kigumi/` paths, so they are never served to users. Each time core's own `/_kigumi/metrics` is read, core reads those of every ready or degraded plugin that declares them, all at once and at most 2 seconds each, and serves them with a `plugin` label added; a plugin's own `plugin` label becomes `exported_plugin`. A plugin that is slow or fails is left out of that answer and counted, never failing core's. So answer quickly, with what is already counted, never by doing the work then.

Name metrics after the plugin, `<prefix>_<what>_<unit>`, such as `workflows_gate_answers_total`. The prefix is the manifest's `telemetry.metrics.prefix`, else the plugin's name with `-` as `_`; say it when the plugin may run under another name, so its names stay the same. A plugin also serves the shared families, named the same in every plugin so one query covers them all: `controller_`, `http_client_`, `informer_`, `notify_channel_`, `tracing_`, `workflow_run_`, `workflow_runs_` and `workqueue_`, from the Go SDK's packages and the contracts that define them; serve them only as their document or the SDK's README says. A prefix that could be one of them, or of the reserved families `kigumi_` (core's), `go_`, `process_`, `promhttp_` and `scrape_`, is refused, as `workflow` is. Core drops, and counts in `kigumi_plugin_scrape_dropped_total`, a name of a reserved family (`reserved`) or neither the plugin's nor shared (`foreign`), so no plugin serves another's names; a name an earlier plugin by name serves as another type, a series given twice or with a bad label, and everything past 2,000 series a plugin (a histogram counts once). Keep labels bounded: a reason or a kind, never a user, an entity or a run. List every metric in the plugin's README. Go plugins use the SDK's `metrics` package, which does all of this. See [operations.md](operations.md#metrics).

## Requests and capability calls

- Every request core sends to a plugin, control calls and forwarded traffic alike, carries `Authorization: Bearer <that plugin's token>`. Reject requests without it, so only core can reach the plugin. Core drops the client's own `Authorization` header.
- Core adds these headers to proxied requests, and deletes any `X-Kigumi-*` header sent by the client:

  | Header | Meaning |
  |---|---|
  | `X-Forwarded-Prefix` | The plugin's mount. Build all links from it. |
  | `X-Forwarded-For` | The client's address, one address: core's peer, or behind a proxy listed in `server.trustedProxies`, the address it names. Core sets it, whatever the client sent, so a plugin may count failed sign-ins by it. Not on public asset fetches. |
  | `X-Kigumi-Identity` | Signed JWT (EdDSA, valid 5 minutes, audience = plugin name). Claims: `jti` (new for each token core signs), `sub` (`user:default/alice`), `groups` (`group:default/dev`), `guest`, `name`, `email`, `idp` (the auth plugin that logged the user in), `scopes` and `permissions` (what a scoped credential, such as an API token, is limited to; core already enforces both, see auth.v1), `withheld` (contract permissions no check allows on this call, as the plugin that called for the user did not take them: see Delegation; core enforces it). `auth_time` (when the user last proved who they are, for a browser session) and `recentSignIn` (it is within `auth.sessions.recentSignIn`): an action that can hurt most when a session is stolen, such as making a credential, answers `403` with code `recent_sign_in_required` without `recentSignIn`, and its page sends the browser to `/_kigumi/reauth?next=<the page>`. API tokens never have it. Omitted on auth providers' mounts and the login chooser when nobody is logged in, and on a capability call whose caller forwarded none (see below). Verify it with the key at `GET /_kigumi/jwks`. |
  | `X-Request-Id` | The request's id, in core's log lines and error answers. Send it on with your calls to core made for the request. |
  | `traceparent`, `tracestate` | With tracing on (`telemetry.tracing`), the W3C Trace Context of core's span for this call. Send `traceparent` on with your calls to core made for the request: core then continues the trace through them, so one trace shows the whole request across plugins. Core trusts a plugin's trace context, never a browser's. Put its trace id on your log lines as `trace_id`. |
  | `X-Kigumi-Caller` | On capability calls only: the calling plugin's name. Core's own calls (catalog user lookups) use `kigumi`. |
  | `X-Kigumi-Trust-Root` | `true` on a call from the trust root: core, or a provider of `auth.v1`, `permission.v1` or `catalog.v1`. Core sets it and drops any a caller sends; take what such a caller says as true, such as the entity the catalog sends with a permission check, and read it yourself from any other. |

- To send your own spans, read OpenTelemetry's standard environment, which core sets for a managed plugin while tracing is on ([plugins' own spans](operations.md#plugins-own-spans)): `OTEL_EXPORTER_OTLP_ENDPOINT` (OTLP/HTTP), `OTEL_SERVICE_NAME` (your plugin's name), `OTEL_RESOURCE_ATTRIBUTES` and `OTEL_TRACES_SAMPLER`, which is parent based, so a trace core started keeps core's choice. Any OpenTelemetry SDK reads them on its own; without an endpoint send nothing. Continue core's `traceparent` with a server span named `<method> <route>`, as in `X-Kigumi-Route`, and send your span's `traceparent` with the calls you make for the request. Never put a query, a token or a person's details on a span. In Go, `sdk/go/tracing`'s `Setup(ctx, tracing.Options{Version, Metrics})` in `main` does all of it through `logs` and `controller`; call the function it returns when the plugin stops, so the spans it holds are sent.
- In Go, the SDK's `logs` package does both: `logs.Middleware` keeps the request's `X-Request-Id` and `traceparent` and logs them as `request_id`, `trace_id` and `span_id`, and a client with `logs.Transport` (after `logs.Propagate(KIGUMI_CORE)` in `main`) sends them on with every call to core made with the request's context, and nothing anywhere else. Events take the trace too: an event published for a request (`events.Publisher.PublishContext`) carries its `traceparent`, which its watchers receive and continue (`Received.Context`, `controller.EnqueueTraced`).
- Answer with `X-Kigumi-Route: <the route pattern that answered>`, such as `GET /api/things/{id}` (Go's `r.Pattern`), so core's request metrics count your requests by route rather than by raw path. It is a `net/http` pattern, never a path holding ids. Core counts at most 64 routes of a plugin apart, and the rest, and anything that is not a pattern, as `other`; it removes the header before the client sees it. Without it your requests are counted under `route=""`.

- To call a capability, send the request to `{KIGUMI_CORE}/_kigumi/cap/<capability>/...` with your own bearer token, optionally forwarding the `X-Kigumi-Identity` you received (core rejects one issued for another plugin with `401 invalid_identity`). The capability must be in your `requires` or `optional`; for an optional one, expect `404 capability_not_found` when nothing provides it and `503 provider_unavailable` when the provider is not ready (including while it boots, so `404` always means not installed). `auth.v1` is reserved for core and cannot be called by plugins or browsers, and `permission.v1` is reserved for plugins and core, so browsers cannot call it (`403 capability_reserved`); a plugin UI that wants to hide controls asks its own backend, which calls `permission.v1`. Browsers call a capability at `/api/_cap/<capability>/...` only when its contract is marked for browsers (`x-kigumi-browser: true`: `catalog.v1`, `inbox.v1`, `cli-login.v1`, `token-exchange.v1`, `scm.v1`, `registry.v1`, `cdevents.v1` and, for their providers called by name, `picker.v1` and `badge.v1`), and only the operations that contract lists: another path is `404 operation_not_found`, another method `405 method_not_allowed` (with `Allow`; `HEAD` goes with `GET`), and any other capability `403 capability_reserved`, including your own. A credential limited to reading a plugin (an API token's `read` scope) may call its `GET` and `HEAD` operations and those the contract marks `x-kigumi-read: true`, which change nothing whatever their method, such as `catalog.v1`'s `POST check` and `POST repositories/lookup`; only a core contract can mark one. An operation the contract marks `x-kigumi-anonymous: true` is for callers that hold no credential yet, such as `cli-login.v1`'s, which a command-line tool calls to sign in, `token-exchange.v1`'s, which a CI job calls to exchange its platform's token, and the webhooks of `scm.v1`, `registry.v1` and `cdevents.v1`, which git hosts, registries and other tools call: core forwards it without authenticating anyone, whoever calls, even a signed-in user. The provider gets no `X-Kigumi-Identity`, no `X-Kigumi-Caller`, none of the browser's cookies and only its own token in `Authorization`, but does get `X-Forwarded-For`, and, for an operation also marked `x-kigumi-webhook: true`, the sender's own `Authorization` as `X-Kigumi-Webhook-Authorization`, for checking a shared secret a sender such as a registry can put nowhere else; no scope applies, and the caller is rate-limited as an anonymous one, by address (`429 rate_limited`), or, for an operation also marked `x-kigumi-webhook: true`, by `server.rateLimit.webhook`. Any `Set-Cookie` in the answer is dropped. The browser document says `security: []` for it. Only a core contract can mark one, and only on an operation of a browser contract; the contract's other operations need a signed-in caller as before. A page reaches its plugin's other APIs at `/api<mount>/...`. A capability call without a forwarded identity is the calling plugin acting for itself: core sends it as the service account kigumi.yml binds to the plugin (`plugins[].serviceAccount`), else as the plugin, `X-Kigumi-Identity` for `plugin:default/<name>` (no groups), so providers check it as any caller and policies grant each plugin what it needs; read the catalog and other providers knowing that a plugin sees only what it is granted. A permission check names a catalog entity by ref, as its resource or as `{"ref": ...}` anywhere in its context (to four levels): the permission provider reads it in full itself and takes the entities a caller sends only from the trust root (`X-Kigumi-Trust-Root: true`, which core sets), so you need no read of an entity to ask about it. To read one in full for your own use, use `catalog.v1`'s `full=true`: the catalog answers it whole or refuses (`403 incomplete`) when you may not read something it refers to, where a plain read would leave that out. The providers of `auth.v1`, `permission.v1` and `catalog.v1` are the trust root, which policies rest on: their calls carry no identity, as system calls, and so do operations a contract marks `x-kigumi-system: true`, which a plugin makes under its own name, such as `entity-status.v1`'s writes; and providers must treat such a call as that plugin, never as a user, and not scope it. A plugin identity is never a person: auth providers cannot hand one over.
- A many-provider capability (`auth.v1`, `catalog-source.v1`, `catalog-entity-ui.v1`, `workflow.v1`, `docs-source.v1`, `picker.v1`, `diagram.v1`, `signin-observer.v1`, `audit-sink.v1`, `notify-channel.v1`, `entity-validator.v1`, `entity-defaults.v1`, `calendar-source.v1`, `deployment-source.v1`, `badge.v1`; each contract says so with `x-kigumi-providers: many`) may have any number of providers; requiring it needs at least one, and you are configured after all of them. List them with `GET {KIGUMI_CORE}/_kigumi/providers/<capability>` (your bearer token; the capability must be in your `requires` or `optional`), which answers `{"items":[{"name":"catalog-source-fs","title":"Files","status":"ready","mount":"/fs"}]}` in `kigumi.yml` order (`title` is the provider's name for people: its nav label, else its manifest `title`, else its name) (`{"items":[]}` when there are none; `mount` only for plugins with one). Forward the user's `X-Kigumi-Identity` to list only the providers that user may access (`plugin.access`), then call each one at `{KIGUMI_CORE}/_kigumi/cap/<capability>@<plugin>/...`. The provider receives the path without `@<plugin>`. Without `@<plugin>` the call is `400 provider_required`; a plugin that does not provide the capability is `404 capability_not_found`. `@<plugin>` naming the provider of a single-provider capability also works. A plugin may provide a many-provider capability and use its other providers, with the capability in both `provides` and `requires` or `optional` (a single-provider one may not be both): it is configured after the others, never sees itself in the list, and answers itself in-process, as calling `<capability>@<itself>` is `400 self_call`. While answering, a provider answers only its own: it never calls the capability it is answering. Core enforces it along each user's chain of calls, which it follows by the `jti` of the identities it signs: a call made with a forwarded identity to a capability that is already in the chain that led to it is `508 capability_loop`, and one more than 8 capability calls deep `508 call_too_deep`. Calls without a forwarded identity have no chain. Browsers cannot call many-provider capabilities (`403 capability_reserved`), except those whose contract is marked for browsers (`picker.v1`): browsers call them at `/api/_cap/<capability>@<plugin>/...`, and with the plugin access check on, only a provider the user may access (`403 forbidden` otherwise).
- To provide `auth.v1`, add the `auth` manifest section and implement `POST /_kigumi/cap/auth.v1/authenticate`. Core sends `{"method","path","host","headers":{"Cookie":[...],"Authorization":[...]},"client":{"ip","userAgent"}}`, with only the cookies your manifest declares (`client`, where the request came from, is for noting where a credential is used; `ip` is the client's address, past the proxies in `server.trustedProxies`), and expects `200 {"identity":{"sub":"alice","groups":["dev"]}}` (add `"scopes":["catalog:read","workflows:write"]` to limit which plugins the request may read (GET and HEAD) or write, `*` for every plugin and `core` for core's own API, which core enforces with `403 insufficient_scope`; add `"permissions":[...]` to name the only permissions any check may allow it, which core enforces on its own checks and on plugins' `permission.v1` answers; add `"credential":"<id>"`, such as an API token's id, to have core rate-limit that credential apart from its user's other requests; add `"delegated":true` for a credential that acts as a user who signed in earlier, such as an API token, and core gives it the user's groups and profile as it knows them now, refusing it with `401 reauthentication_required` once the user has not been seen or confirmed for `auth.credentials.ownerMaxIdle`), `200 {"identity":null}` when you do not recognise the caller, or `200 {"guest":true}` to let the caller in as the guest identity. Anything else (including `guest` together with an identity), or no answer within 2 seconds, becomes `503 auth_unavailable` (fail closed). A plain `alice` is normalized to `user:default/alice`. Add `"idpGroups":[...]` for the groups the identity provider puts the user in, as it names them (such as Entra object ids; at most 500, no commas): core makes them groups only where a catalog `Group` entity maps them with the annotation `kigumi/idp-group.<your plugin>`, and drops the rest, so prefer it to `groups` for a provider whose groups the operator should choose from. Add `"idpSubject"` for the provider's own id of the account (such as an OIDC `sub`; at most 256 characters) when it differs from the user name: core passes it to `signin-observer.v1` providers and never names the user by it. Users and groups must be in the `default` namespace. When the operator gives your plugin an identity prefix (`plugins[].identity.prefix`), core puts it before the names you hand over (`alice` becomes `user:default/partner.alice`), and refuses delegated identities from you; when it has none, names starting with another plugin's prefix and a dot are refused. Core always calls you back (session checks, user lookups, sign-out) with your own names, without the prefix.
- A service account is a `ServiceAccount` catalog entity, for pipelines and other machines: its identity is `serviceaccount:default/<name>`, and any plugin may see that `sub` in `X-Kigumi-Identity`, never with a session. Only the one auth plugin whose manifest says `auth.serviceAccounts: true`, and that has no identity prefix, may hand one over, as `200 {"identity":{"sub":"serviceaccount:default/deploy-bot"}}`, with `credential`, `scopes` and `permissions` as for a user, but nothing else: core takes the rest from the entity, `metadata.title` as the name and `spec.memberOf` as the groups, and lets nobody in for an account whose entity, or whose owner group (`spec.owner`), is gone. The owner is not a member: owning an account does not give its access. To act as a service account when no user is asking, such as a deployment source reading the engines' runs for a user it has already checked, a plugin is bound one in kigumi.yml (`plugins[].serviceAccount`, [configuration](configuration.md)): it calls `POST /_kigumi/service-identities` with `{}` for its own account, which it need not be told the name of (`account.sub` says it), as below, and forwards the identity as `X-Kigumi-Identity` in its capability calls, refreshing it before `expiresAt`; asking for another account is `403 forbidden`. Check the user's own permission first and ask only about what the user asked about, so the account's wider access never reaches a user who lacks it. To run a team's work as an account the team chose, such as the workflows plugin starting a Workflow trigger's run as the account the trigger names, a plugin kigumi.yml lets assume accounts (`plugins[].assumeServiceAccounts`) calls `POST /_kigumi/service-identities` with `{"sub":"serviceaccount:default/ci-builder","for":"workflow:default/build"}`: core answers only for an account whose entity names the plugin in `spec.assumableBy`, and audits it with `for`; anything else is `403 forbidden`, and `for` left out is `400`. Check that the account fits the work first, such as being owned by the Workflow's owner. To act on an account, such as checking what it may do before giving it a token, the auth plugin that hands over service accounts calls `POST /_kigumi/service-identities` with its own bearer token and `{"sub":"serviceaccount:default/deploy-bot"}`, and gets `200 {"identity","expiresAt","account":{"sub","name","owner","groups"}}`, the identity issued for itself (`404 not_found` for no such account).
- To add a picker (suggestions for a form field, such as repositories or projects), provide `picker.v1` ([contract](../spec/capabilities/picker.v1/openapi.yml)): answer `GET /_kigumi/cap/picker.v1/pickers` with your pickers (`id`, `label`, `description`, and the `params` that where each, `multiple` for comma-separated values), and `GET /_kigumi/cap/picker.v1/pickers/<id>?q=&limit=` plus those params with `{"items":[{"value","label","description"}]}`, best first, at most `limit` (default 10, at most 50). Calls come for a user (`X-Kigumi-Identity`): suggest only what they may see, `401` without one. An unknown picker is `404`, an undeclared parameter or bad value `400 bad_param`. An empty `q` asks for the first suggestions, best first. With more than `limit` matches, answer `nextCursor` (opaque, yours; left out at the end) and take it back as `cursor` with the same `q` and parameters. A suggest answer may also carry `notice`, a sentence (at most 256 characters) to show in place of the rows, such as why there are none yet ("Choose a team first"). Optionally answer `GET /_kigumi/cap/picker.v1/pickers/<id>/values?value=…` (repeat up to 50) with `{"items":[…]}`, one item per value in order: its suggestion, or `{"value","missing":true}` for a value that does not exist or that the user may not see, the same answer for both; without it callers show the raw value. A suggestion may also carry `group`, `badges` (`label`, `tone`), `detail` (`label`, `value`), `href`, `disabled` (why it cannot be picked), `problems` and `limited` (the user may only find it, not read it, so the row has only what finding shows), and a picker may say `multiple` and `createHref`; the contract has the limits. Pages show it as `<kigumi-picker source="<your plugin>/<id>">` (see the ui-shell's plugin pages guide), or by role when the operator names it in `kigumi.yml` (`pickers`, see [configuration](configuration.md)); core checks named pickers against your listing, so declare every parameter and mark those that take several values. The catalog's `catalog/entity` picker is an example. A suggestion only helps the user choose: whoever receives the value checks it again.
- To hear of sign-ins, provide `signin-observer.v1` ([contract](../spec/capabilities/signin-observer.v1/openapi.yml)): core posts `POST /_kigumi/cap/signin-observer.v1/signins` with `{"event":"signin"|"revalidate","provider","user","idpSubject","groups","name","email","at"}` each time a user signs in to a session core keeps, and each time their auth plugin confirms it again; answer `204`. Only core calls it (`X-Kigumi-Caller: kigumi`; answer `403` to any other caller). Core does not wait, retry or care what you answer, so keep what you learn as a cache the next sign-in refreshes, and ignore an event older than one you already have. `catalog-source-signins` lists the users who signed in this way. A catalog `User` entity annotated `kigumi/managed-by: signin` is not a User entity to core (with `auth.users: catalog` the user counts as unknown, so `auth.unknownUsers` decides), so a source of such entities never lets anyone in.
- To check the catalog entities of kinds your plugin owns beyond their schema, provide `entity-validator.v1` ([contract](../spec/capabilities/entity-validator.v1/openapi.yml)): answer `GET .../kinds` with your kind refs and `POST .../validate` with each entity's problems (`error` when you will not use it as written, `warning` when you will but likely not as meant; `field`, the dotted path it is about; `rule`, the ref of the catalog entity that states the rule, when one does), using the same code you apply the entities with. The catalog calls you after each load and for `catalog.v1` check (`mode: check`, the entities proposed, not stored), and shows the problems against the entities, with the field, rule and your plugin's name beside the message, so the message only says what is wrong and how to fix it; it never refuses an entity for them.
- To show what your plugin observes about the catalog entities it acts on, as a Kubernetes controller writes an object's status, report conditions through `entity-status.v1` ([contract](../spec/capabilities/entity-status.v1/openapi.yml), provided by the catalog; name it in `optional`): `PUT .../entities/{kind}/{namespace}/{name}` with `{"conditions":[{"type":"Delivering","status":"False","reason":"EndpointFailing","message":"The endpoint answered HTTP 503; it is tried again"}]}` (1 to 16, CamelCase types and reasons, `True`, `False` or `Unknown`; a False condition's `severity`, `Error` by default, `Warning` or `Info`, says whether it is a problem the page counts: `Info` for one that is not, such as a schedule off now) replaces your plugin's status of that entity, under your name (`X-Kigumi-Caller`), never for a person; `DELETE` forgets it. The catalog keeps each condition's `lastTransitionTime` itself, marks a status stale when the entity changes after it, forgets statuses with their entity, and shows them on the entity's page to everyone who may read it, so a message never holds a secret, a secret's path or a URL the entity does not show. Statuses live in the catalog's memory: report each time what you observe changes and again every so often, as a reconcile loop does. Name your conditions as suits your plugin, but when it acts on the entity, report `Ready` too: `True` when it does as the entity says, `False` with why when it cannot, summing up the rest, so tools ask every plugin the same question. A report replaces everything your plugin said of the entity, so send every condition you keep for it each time. In Go, `sdk/go/catalog`'s `StatusReporter` does that: `Report(ref, conds...)` sets those conditions by type and keeps the others (`Remove` drops some, `Clear` all), never blocks, sends only what changed, retries while the catalog is away and sends everything again every two minutes. permission-rbac, notifications, notify-webhook and workflow-dagu report this way.
- To fill in catalog entity fields their authors left out, such as an `env` label from the namespace, provide `entity-defaults.v1` ([contract](../spec/capabilities/entity-defaults.v1/openapi.yml)): answer `GET .../inputs` with the kinds of the entities you work from, such as your rule kind (the catalog sends all of them with every request), and `POST .../defaults` with the fields to fill for each entity (`path`, one key per step; `value`; `rule`, the ref of the rule entity, when one states it) and the problems of your inputs. The catalog calls you while it loads, before validation and relations, fills a field only where the entity has none, never sends configuration kinds (groups ending in `.kigumi`), fills the fields that decide access (`metadata.access` and ref fields making ownership, membership, system or environment relations, such as `spec.owner`, a group's `spec.members` or a component's `spec.environment`) only from rules in its global namespaces or from your own configuration, and records who filled each field (`defaults` on the entity in catalog.v1). Answer from the request alone: the catalog keeps your answer for an unchanged entity and unchanged inputs, and uses it, marked stale, while you cannot answer.
- To let command-line tools sign people in, such as `kigumi auth login`, provide `cli-login.v1` ([contract](../spec/capabilities/cli-login.v1/openapi.yml)); one plugin does, usually the one that keeps API tokens, and the token it gives is an ordinary API token of the person's. Tools call `start`, `token` and `logout` at `/api/_cap/cli-login.v1/...` before they hold any credential, so core forwards them as anonymous operations (`x-kigumi-anonymous`, above): you never learn who calls them, only the address. The pages that ask the person to approve are your own, under your mount, where they are signed in; `start` answers where they are. A provider must: take only PKCE `S256` and check `codeVerifier` against the `codeChallenge` in constant time; take only `http` redirect URIs on a loopback host; give each token once, to the tool that proves the login is its, and then forget the login, as it forgets one denied, expired or ended by a wrong `codeVerifier` or `code` (`invalid_grant`); cap the logins waiting, from each address and in all (`429 rate_limited`), and answer `slow_down` to a tool that asks sooner than `interval`; show the person `client.host`, the address the login came from, the tool's `User-Agent` (`kigumi auth login` sends `kigumi/<version> (<os>/<arch>)`, which core passes on) and the scopes asked for, so they can tell a login they started from one someone sent them; let the person approve less than asked, never more (fewer scopes, write as read, a permission list, a shorter life; never no scopes in place of some, which is full access), and answer what they approved; make nothing until the person approves, with a request from their own session that a page of another site cannot make (a POST with a CSRF check, never a GET); and on `logout`, end the token given and nothing else.
- To send people notifications, list `notify.v1` under `optional` (or `requires`), declare your topics in the manifest's `notifications`, and post `POST {KIGUMI_CORE}/_kigumi/cap/notify.v1/notifications` with your bearer token and `{"to":["user:default/alice","group:default/dev"],"topic":"report-ready","title":"...","body":"...","link":"/reports/42","severity":"info"|"warning"|"danger","dedupeKey":"report-42","labels":{"entity":"component:default/receipts"}}` ([contract](../spec/capabilities/notify.v1/openapi.yml)); `202 {"recipients":n}`. Groups go to their members, a repeat with the same `dedupeKey` replaces the earlier one, text is plain and `link` is a path on kigumi. Send nothing when `notify.v1` is not installed (`GET /_kigumi/providers/notify.v1` lists none). To provide it, take notifications only on the sender's own topics (core names the sender in `X-Kigumi-Caller`; `GET /_kigumi/notification-topics`, with your bearer token, lists every plugin's topics), and provide `inbox.v1` ([contract](../spec/capabilities/inbox.v1/openapi.yml)) as well, which browsers call at `/api/_cap/inbox.v1/...` for the shell's notification bell. A channel, such as email or webhooks, is a plugin that provides `notify-channel.v1` ([contract](../spec/capabilities/notify-channel.v1/openapi.yml)): the hub asks what it is (`GET .../channel`: email addresses or named destinations) and hands it one delivery per recipient (`POST .../deliveries`) with the address resolved; answer `202` once sent, a 4xx when it never will be, `429`/`5xx` to be tried again, and `202` again for an id already sent. Optionally answer `POST .../preview` with the message as you send it (`{"kind":"email","headers":[{"name":"Subject","value":"..."}],"body":"..."}`), sending nothing, so the hub's delivery record shows exactly what went out; without it (`404`) the hub shows the notification's fields.
- To draw diagrams from text on the server, such as D2 or PlantUML, provide `diagram.v1` ([contract](../spec/capabilities/diagram.v1/openapi.yml)): answer `GET /_kigumi/cap/diagram.v1/languages` with `{"items":[{"name":"d2","label":"D2"}]}`, and `POST /_kigumi/cap/diagram.v1/render` with `{"language","source","theme":"light"|"dark"}` with the SVG (`image/svg+xml`): no scripts, no outside requests, the same SVG for the same request, since callers keep it. A source that cannot be drawn is `400 bad_source`, with a message for the reader. The docs plugin draws a fenced block in any language a provider lists. Calls are system calls by the plugin showing the diagram.
- To show events on the calendar, such as maintenance windows or change freezes, provide `calendar-source.v1` ([contract](../spec/capabilities/calendar-source.v1/openapi.yml)): answer `GET /_kigumi/cap/calendar-source.v1/events?from=&to=&entity=` with `{"layers":[{"id","title","description","color","default"}],"events":[{"id","layer","title","start","end","allDay","entity","link"}],"complete"}`: every layer the user may see, and the events that overlap `[from, to)` in order of start. All-day events are dates and timed ones RFC 3339 times with their offset; `end` is not included, as in iCalendar. With `entity` (a full ref), only the events about it. Calls come for a user (`X-Kigumi-Identity`): answer only what they may see, `401` without one. A range longer than 366 days is `400 bad_range`; set `complete` false while events may be missing, such as before your source is read, so nobody takes a missing holiday as none. The calendar plugin names your layers `<plugin>/<id>`; give a layer few people want `"default":"off"`, which the calendar's administrator may override. Send `Cache-Control: max-age=<seconds>` to say how long the calendar may keep your answer for that user (`no-store` for never). Answer only your own events and never call `calendar-source.v1` while answering it (core refuses the loop). To show `Schedule` entities, use `spec/schedule`'s `Schedule.DaySpans(from, to)`, which keeps whole days whole.
- To connect artifact registries, provide `registry.v1` ([contract](../spec/capabilities/registry.v1/openapi.yml)); one plugin does, usually registry. As for `scm.v1`: take a registry's webhooks at `POST /_kigumi/cap/registry.v1/registries/{registry}/hooks`, check its secret (the sender's `Authorization` arrives as `X-Kigumi-Webhook-Authorization`), keep the delivery and answer `202` at once; take forwarded ones at `.../events` with `registry.event.create`; match the image's repository to Repositories of type oci with `lookupRepository`; publish `registry.push.v1` with the tag and digest; keep a day of them for `GET .../events`.
- To connect git hosts, provide `scm.v1` ([contract](../spec/capabilities/scm.v1/openapi.yml)); one plugin does, usually scm. Take a host's webhooks at `POST /_kigumi/cap/scm.v1/hosts/{host}/hooks`, which core forwards as nobody's (`x-kigumi-anonymous`), limited by `server.rateLimit.webhook` (`x-kigumi-webhook`): check the host's signature before reading the body, keep the delivery and answer `202` at once. Take the same webhooks passed on by a forwarder such as Argo Events at `POST .../hosts/{host}/events`, which needs `scm.event.create`. Match the repository to the catalog's Repositories with `catalog.v1` `lookupRepository`, list the files changed (ask the host when the webhook does not list them all) and publish `scm.push.v1`, `scm.pullrequest.v1` or `scm.tag.v1`, with paths and names only, never contents or commit messages. Keep a day of them for `GET .../events`. Answer a Repository's pull requests and branches with your own read-only host credential, for those who hold `scm.pullrequest.read` on it, and report commit statuses for those who hold `scm.status.create`. Never create webhooks on a host.
- To show what is deployed where, from a deploy tool such as Argo CD or a workflow engine's deploy runs, provide `deployment-source.v1` ([contract](../spec/capabilities/deployment-source.v1/openapi.yml)): answer `GET /_kigumi/cap/deployment-source.v1/deployments?entity=&limit=&cursor=` with `{"source":{"title","url"},"current":{...},"health":{"status","message"},"items":[{"id","version","revision","status","startedAt","finishedAt","by","url","run":{"engine","id"},"message"}],"nextCursor","warnings"}`: what is live now, the last deployment that succeeded, its health when the tool watches it, and the entity's deployments newest first. Read the entity as the user (`404` for one they may not read), and ask `permission.v1` for `deployment-source.history.read` on it (`403 forbidden` without it), the one permission for every deploy tool; with nothing about it, answer no `current` and no items. Pass on only what a deployment is, never the tool's logs or other parameters, since reading your tool with an identity of your own, such as a bound service account, may see more than the user. Tie an entity to what the tool deploys by a rule for each kind in your configuration, such as a template of the entity's name, with an annotation for the entity it does not fit; kigumi keeps none of it. Deploys that are workflow runs need no provider of their own: deployment-source-workflows reads them from any `workflow.v1` engine, for the Workflows that say `spec.deployment`.
- To take delivery events from CI, deploy, test and incident tools, provide `cdevents.v1` ([contract](../spec/capabilities/cdevents.v1/openapi.yml)); one plugin does, usually event-intake. Take CDEvents at `POST /_kigumi/cap/cdevents.v1/events` in any CloudEvents mode, from a service account's token or a plugin, and a team's incoming webhooks at `POST .../hooks/{namespace}/{name}` (anonymous: check the signature, token or address the incoming webhook names; the sender's `Authorization` arrives as `X-Kigumi-Webhook-Authorization`). Match each event to an entity, ask `permission.v1` for `cdevents.event.create` on it as the sender, drop duplicates by id and source, keep it, then publish one of the contract's `cdevents.*` types with the entity as subject; keep a day of them for `GET .../events`.
- Contracts are OpenAPI files: the plugin protocol in [`spec/plugin/openapi.yml`](../spec/plugin/openapi.yml), and the shared capabilities in [`spec/capabilities/auth.v1/openapi.yml`](../spec/capabilities/auth.v1/openapi.yml), [`spec/capabilities/calendar-source.v1/openapi.yml`](../spec/capabilities/calendar-source.v1/openapi.yml), [`spec/capabilities/catalog.v1/openapi.yml`](../spec/capabilities/catalog.v1/openapi.yml), [`spec/capabilities/catalog-source.v1/openapi.yml`](../spec/capabilities/catalog-source.v1/openapi.yml), [`spec/capabilities/catalog-entity-ui.v1/openapi.yml`](../spec/capabilities/catalog-entity-ui.v1/openapi.yml), [`spec/capabilities/cdevents.v1/openapi.yml`](../spec/capabilities/cdevents.v1/openapi.yml), [`spec/capabilities/cli-login.v1/openapi.yml`](../spec/capabilities/cli-login.v1/openapi.yml), [`spec/capabilities/deployment-source.v1/openapi.yml`](../spec/capabilities/deployment-source.v1/openapi.yml), [`spec/capabilities/docs-source.v1/openapi.yml`](../spec/capabilities/docs-source.v1/openapi.yml), [`spec/capabilities/permission.v1/openapi.yml`](../spec/capabilities/permission.v1/openapi.yml), [`spec/capabilities/picker.v1/openapi.yml`](../spec/capabilities/picker.v1/openapi.yml), [`spec/capabilities/ui.v1/openapi.yml`](../spec/capabilities/ui.v1/openapi.yml) and [`spec/capabilities/workflow.v1/openapi.yml`](../spec/capabilities/workflow.v1/openapi.yml).

## Testing against the contracts

The contracts are a Go module of their own, `kigumi.sadman.xyz/kigumi/spec`, so a Go plugin can test against them without depending on core. Its `plugintest` package checks every response your tests get against the plugin protocol, the contracts you provide and your own API document, and fails the package on anything undocumented or on a documented operation no test calls:

```go
var contracts = plugintest.New(testToken).Provides("catalog.v1").API("/catalog", openapiDoc)

func TestMain(m *testing.M) { os.Exit(contracts.Main(m)) }

// Send every test request through the wrapped handler.
contracts.Handler(srv).ServeHTTP(rec, req)
```

In tests, an answer may hold only the fields its document names: a field a plugin sends but the capability contract or its own API document leaves out fails, so it is documented before it ships. Add it to the document, or stop sending it.

Core can hold plugins in any language to the same documents at run time: run it with `server.contractCheck: enforce` in your end-to-end tests (see [Configuration](configuration.md)). At run time a field the document does not name passes, since a plugin may be newer than core's documents; the rest is checked as in tests.

Add `.Config("README.md")` to also hold your README to your configSchema: its `## Configuration` section must name every option to two levels, in backticks (`refresh`, `entityPage.layouts`, or `kinds` in the row for `match`), and each of its table rows must name an option the schema has.

A provider of a contract with permissions is held to checking them. Each operation of such a contract says which of its permissions a provider asks `permission.v1` about for the caller before answering (`x-kigumi-requires: {anyOf: [...]}`; with `each: item`, for each item it answers, so an empty list needs no check). Wrap the fake core your tests run against with `contracts.Core(fakeCore)`: the suite then sees what your plugin asks, and fails an answer `2xx` to a caller (`X-Kigumi-Identity`) that asked none of them first. A provider that skips the check would serve what policies deny, and what core withholds from a plugin acting for someone. Without `Core` the suite fails when you provide such a contract. A caller the permission provider answered "not provided" for is not held to it.

A plugin with its own API must document it: an answer under `/api` that no document covers fails the tests. Your document is held to the same rules as the contracts: every 4xx and 5xx response uses the shared `Error` schema (mark a response that reports a state, like a readiness 503, with `x-kigumi-not-error: true`), and `<placeholders>` in descriptions go in backticks so they render. An operation marked `x-kigumi-optional: true`, such as auth.v1's session check, which only providers with `auth.sessions: core` answer, needs no test unless your plugin serves it.

## Errors

Every error, from core or a plugin, has this shape, with a snake_case code. Plugins must use it too; the contracts check it:

```json
{"error":{"code":"plugin_unavailable","message":"plugin hello is not available"}}
```

Codes you may see include `bad_path`, `bad_capability`, `provider_required` and `self_call` (400), `unauthenticated` and `reauthentication_required` (401), `forbidden`, `insufficient_scope`, `capability_reserved` and `capability_not_required` (403), `not_found` and `capability_not_found` (404), `rate_limited` (429, with `Retry-After`), `account_not_found` (403: the service account kigumi.yml binds to the calling plugin is gone), `auth_unavailable`, `permission_unavailable`, `plugin_unavailable`, `provider_unavailable` and `account_unavailable` (503), `plugin_unreachable` and `provider_unreachable` (502), and `capability_loop` and `call_too_deep` (508).

## Events

Core has an event hub that works as Kubernetes' watches do. A plugin publishes events through it when something it owns changes; plugins and browsers watch them and react at once rather than asking every so often. The spec is in [`spec/core/openapi.yml`](../spec/core/openapi.yml) (`/_kigumi/events`).

- An event is a hint, never the state and never a command. Its data is small, at most 16 KiB and often none: whoever hears it asks the owner for the current state, with the owner's usual checks. A lost, repeated or late event then costs a request, never correctness. Side effects that must happen once stay explicit API calls, such as `notify.v1` with a `dedupeKey`.
- Publish after the state is saved, with `POST {KIGUMI_CORE}/_kigumi/events` and your bearer token: `{"events":[{"type":"hello.greeting.changed.v1","subject":"greeting:default/hi","data":{"id":"hi"}}]}`, up to 500 at once, all or none. Core sets `source` (your name), `id` and `time` when left out, and a rising `resourceversion`, and answers `202` with each event's. Only types your manifest declares are taken (`403 event_type_not_declared`), data must match the type's schema, and each plugin has a rate (`server.events.publishRate`, `429` with `Retry-After`). Publish without blocking the change itself: a failed publish only delays watchers until they relist.
- A capability's contract may declare event types of its own (`x-kigumi-events`), named for the capability, such as `workflow.run.changed.v1` of `workflow.v1`: what they mean and their data are the contract's, as a Kubernetes API group owns its resources whichever controller writes them. Every provider of the capability publishes them by naming them in its manifest's `events.provides` (`"events": {"provides": ["workflow.run.changed.v1"]}`), only a provider may, and a plugin subscribes to such a type once to hear every provider, each event's `source` naming which. Prefer one when watchers care about what the capability does rather than which plugin does it, such as a run of any engine; a plugin's own types stay for what is its own, such as its browser updates.
- A browser-visible type's events name who hears them in their browsers in `to`: full refs of users, groups or service accounts. Browsers get them without `data`, so put nothing in a browser-visible event that its subject's page would not show. Pages hear them through the shell (`shell.events`).
- Watch with `GET {KIGUMI_CORE}/_kigumi/events?watch=true&resourceVersion=<v>` and your token: Server-Sent Events of the types your manifest subscribes to (`types=` narrows them), with data. To watch without missing anything, take the head first (`GET /_kigumi/events?limit=0` answers `resourceVersion`), list the owner's state, then watch from that version; after a disconnect, watch from the last version you had. `410 gone` (the version left the window, or core restarted) means list again and watch from the new head. Bookmarks every 25 s move your version on while your types are quiet. Core ends each stream after about 10 minutes: reconnect from your version. Reconcile by key, idempotently, and still list again every so often (a resync), so a missed change heals by itself.
- `GET /_kigumi/event-types` lists every declared type with its schema and subscribers. Users with `core.events.watch` may watch every event with its data (`all=true`) and see who watches and how far behind (`/_kigumi/events/watchers`), as the admin's events page and `kigumi events watch` do. Core counts events, refusals, watchers, lag and relists in `/_kigumi/metrics` (`kigumi_events_*`).

The window lives in core's memory (`server.events`), so several cores need a shared log behind it; events are not an audit trail.

### Events that may leave kigumi

Teams can have events delivered to tools outside kigumi, such as Argo Events, through a plugin the operator lets export events (`plugins[].exportEvents` in kigumi.yml), such as notify-webhook with its `EventSubscription`s. Only the types their publisher marks with `export` go out:

```yaml
events:
  publishes:
    - type: hello.greeting.changed.v1
      description: A greeting changed; subject is its entity
      schema: {type: object, properties: {editors: {type: array, items: {type: string}}}}
      export:
        entities: subject           # what each event is about: subject, or data.<field> with a ref or a list of refs
        refs: [data.editors]        # other refs in its data
        permission: hello.greeting.read   # on one of its entities; catalog.entity.read by default
```

- Only whoever holds `permission` on one of an event's entities gets it. Other refs they can't read are left out of the data.
- Everything else in the data goes to them as it is. So mark a type only when its data is for whoever holds that permission.
- The entities and refs must be full refs, such as `component:default/receipts`. Core refuses an event with any other (`400`), so nothing about an unknown entity goes out. An event about no entity is allowed; it is never delivered, and subscribers are told to read their state again instead.
- `permission` is your own permission, or a contract's, checked on catalog entities. A contract marks its types the same way (`x-kigumi-events`); `workflow.run.changed.v1`, `deployment-source.deployment.changed.v1`, `scm.*`, `registry.push.v1` and `cdevents.*` may leave, as may the catalog's entity changes.
- An exporting plugin watches with `exportable=true`: every event of such a type, with data, without subscribing to them. Any other caller gets `403`. `GET /_kigumi/event-types` shows each type's `export`.

## Badges

A badge is a count or a short word beside a sidebar item or an entity page's tab, such as how many runs of the entity are going, or that its last deployment failed. A plugin serves badges by providing `badge.v1` ([contract](../spec/capabilities/badge.v1/openapi.yml)) and declaring each in its manifest:

```yaml
provides: [badge.v1]
badges:
  - {id: running, scope: entity, title: Runs in progress}   # about one entity: for a tab
  - {id: unread, scope: global, title: Unread notifications} # about the user: for a sidebar item
```

- `GET /_kigumi/cap/badge.v1/badges?entity=<ref>` answers the plugin's entity badges for that entity, without `entity` its global ones, as the user (`X-Kigumi-Identity`): `{"items": {"running": {"count": 2, "tone": "info", "label": "2 runs in progress"}}}`, each a `count` (more than 99 shows as 99+) or a `text` of at most 16 characters, a `tone` of the UI kit's and a `label` that says it in words, for its tooltip and screen readers. Leave out a badge with nothing to show; count only what the user may read. Pages ask after they are drawn, every provider once, and show nothing from one that fails or takes over a second, so answer quickly.
- Where a badge shows is the item owner's default and the operator's choice: a plugin's sidebar entry shows its own global badge with `ui.nav.badge: <id>`, a top bar item (`ui.header[]`) with its `badge: <id>`, such as the unread count on the notifications bell, and its tab its own entity badge with the extension's `badge: <id>` (catalog-entity-ui.v1). The operator may put any plugin's badge there instead, or none: `plugins[].nav.badge` in kigumi.yml for the sidebar (checked against the manifests when core starts), and a layout entry's `badge` in the catalog's config for a tab.
- Pages ask a provider again soon after an event about what its badges are about: any browser event whose subject is the entity, for entity badges, or the user, for global ones, and after a relist; and every few minutes anyway. So a badge that changes with what the plugin already publishes needs nothing more. One that changes without such an event, list `badge.changed.v1` (the contract's) in `events.provides` and publish it with the entity, or the user, as subject.

## Permissions

Core keeps the one list of permissions there are, `GET /_kigumi/permissions`, and a check of any other is a mistake:

- A plugin's own permissions are named for it (`<plugin>.<resource>.<verb>`, such as `notifications.admin.silences.read`) and declared in its manifest; build the name from the plugin's configured name, so a second instance gets its own. `core.` and `plugin.` are core's.
- Permissions that every provider of a capability checks in the same sense are its contract's (`x-kigumi-permissions`), named for the capability, such as `workflow.run.start` of `workflow.v1`, `catalog.entity.read` of `catalog.v1` and `deployment-source.history.read` of `deployment-source.v1`. Providers check them without declaring them, so one grant covers every engine or deploy tool. A manifest that declares one, or one named for another plugin, fails to load.
- `implies` lists what holding a permission grants too, such as read under manage: the permission provider honours it, and so does core for a credential's `permissions`. It names the same declarer's permissions on the same resource, without a circle.
- Core denies a plugin's `permission.v1` check of a permission no one declares, whatever the provider would say: the result is `{"allow": false, "reason": "undeclared-permission"}`, core logs it and counts it in `kigumi_permission_undeclared_total`. A typo fails closed and visibly rather than being granted by the same typo in a policy.

## Audit events

Every operation of a contract that changes something says what the audit trail records of it. [Audit events](audit-events.md) lists them all, with every field of an event.

- A contract declares its audit types (`x-kigumi-audit-types`), named as its permissions are: `workflow.run.start` of `workflow.v1`. Core's start with `core.`.
- Each type says its `activity`, what its actions do to their resource: `create`, `read`, `update`, `delete`, `execute`, `logon`, `logoff` or `other`. SIEM rules such as "every delete" match on it.
- Each operation that is not a GET has `x-kigumi-audit`, the type it is recorded as, or `x-kigumi-audit-exempt`, why it is not:

```yaml
post:
  operationId: startRun
  x-kigumi-audit:
    type: workflow.run.start
    emitter: core                 # core records it as it proxies the call; provider: the provider reports it
    resource: { type: entity, kind: Workflow, namespace: $path.namespace, name: $path.name }
    data: { runId: $body.id }     # only fields the type's schema has
    correlation: $response.runId  # ties the run's later events to this one
```

- `resource`, `data` and `correlation` take literals, or `$path.`, `$query.`, `$body.` and `$response.` and a top-level field of the call. `resource.owner` may name the resource's owner, an entity ref.
- A type's `schema` is closed (`additionalProperties: false`) and names no secret: no password, token, key or cookie, only ids of them.
- spec's tests fail a contract that leaves an operation out, names a field the call does not have, or declares a type nothing records.

### Recording events from a plugin

A plugin records what only it knows: a provider's `emitter: provider` operations, and its own domain events, such as a token created or a policy loaded. It posts them to core with its token:

```http
POST /_kigumi/audit
Authorization: Bearer <plugin token>

{"events": [{
  "type": "auth-token.token.create",
  "outcome": "success",
  "resource": {"type": "token", "id": "tok_7f3a"},
  "data": {"scopes": ["*:read"]},
  "correlationId": "tok_7f3a",
  "identity": "<the X-Kigumi-Identity of the request>",
  "requestId": "<its X-Request-Id>"
}]}
```

- **Types:** those of the capabilities the plugin provides, and its own, declared in its manifest. Its own start with its name and follow the contracts' rules:

```yaml
audit:
  types:
    - type: auth-token.token.create
      description: An API token was made.
      class: authentication
      severity: medium
      activity: create
      resource: token
      schema:
        type: object
        additionalProperties: false
        properties:
          scopes: { type: array, items: { type: string }, description: The scopes it holds. }
    - type: auth-token.token.rename
      description: An API token was renamed.
      class: account_change
      severity: low
      activity: update
      resource: token
      changes:
        name: { description: The token's name. }
```

- **Changes:** an event of a type that declares `changes` may say what changed, as `"changes": [{"field": "name", "from": "ci", "to": "ci-deploy"}]`. Only declared fields are taken; core leaves out the values of one marked `sensitive: true`, or named like a secret, and keeps only that it changed. Fill it only when you know the value before.
- **Correlation and request:** `correlationId` ties events of one action, such as a run's id; `status` and `durationMs` say how the request acted on was answered.

- **Actor:** pass the `X-Kigumi-Identity` core sent with the request acted on. Core checks it signed it for this plugin and records that person; without one, the actor is the plugin. A plugin cannot name anyone else.
- **All or none:** a batch of up to 100 is recorded whole, once on disk, or not at all.
- **When it fails:** `503 audit_unavailable` means the trail cannot take events now. For an action that must be recorded, record first and refuse the action on 503; otherwise retry. `sdk/go/audit` does both.
- **Limits:** 600 events a minute per plugin (`429`, with `Retry-After`).

## Delegation

A plugin that calls a capability for a person, forwarding their `X-Kigumi-Identity`, makes the provider act as that person. `delegation` in the manifest says, by capability, which of the contract's permissions (`x-kigumi-permissions`) it takes for them, as an OAuth client asks for scopes:

```yaml
requires: [catalog.v1, workflow.v1]
delegation:
  catalog.v1: [catalog.entity.read, catalog.entity.discover]
  workflow.v1: [workflow.run.read, workflow.log.read]
```

Core withholds the contract's other permissions on the identity it hands the provider (the token's `withheld`): every check of one on that call, and on any call the provider makes on for the person, is denied with reason `withheld` and counted in `kigumi_permission_withheld_total`, whatever the person may do. So a plugin that only reads runs cannot start one with a person's session even if it is compromised. A permission taken also takes those the contract says it implies. A capability left out keeps all its permissions, unless the operator sets `permissions.delegation: declared`, when it takes none: declare every capability whose contract has permissions that you call for people. An empty list takes none. The operator may narrow it further with `plugins[].delegation` in kigumi.yml, never widen it. Declare what the plugin needs and no more: the status page shows each plugin's withheld permissions. What a plugin does as itself, for no user, is scoped by the policies that name it instead (see `plugins[].serviceAccount`).

The provider still decides with the person's rights; withholding only takes away. Permissions that are not a contract's, such as the provider's own, are not withheld: the provider enforces those on its own terms.

## Core endpoints

Core serves a few endpoints of its own under `/_kigumi/`, described in [`spec/core/openapi.yml`](../spec/core/openapi.yml): `health` (200 when every plugin is `ready`, else 503 with per-plugin status), `plugins` (JSON list with name, mount, version and status; no error details, as they contain socket paths and URLs), `nav`, `apis` and `openapi/<name>.yml` (API documents), `notification-topics` (the topics plugins declare, for plugins), `events`, `events/watchers` and `event-types` (the event hub, see above), `status` (every plugin's status in detail, for plugins and users with `core.status.read`, see [Health and self-healing](#health-and-self-healing)), `plugins/<name>/restart` (restart a managed plugin, for users with `core.plugins.restart`, see [Developing a plugin](#developing-a-plugin)), `providers/<capability>` (for plugins, see above), `jwks`, `service-identities` (for the plugin that hands over service accounts, see above) and `metrics` (Prometheus: core's own, such as `kigumi_requests_total`, `kigumi_request_duration_seconds` and `kigumi_plugin_up`, and the plugins', see [Metrics](#metrics)). `health` and `jwks` also answer `HEAD`. The request counters cover requests forwarded to a plugin; requests core rejects itself (401, 503 and so on) are not counted. While core boots, a request to the mount of a plugin that is not registered yet gets `503 starting`. Core logs each proxied request at `INFO`, except capability calls a plugin makes without a forwarded identity (system calls), which are logged at `DEBUG` unless they fail. Plugin statuses are `starting`, `ready`, `degraded` (healthy, but a required provider, or any provider of a required many-provider capability, is not ready), `unhealthy` and `stopped`.

## Health and self-healing

Core polls every plugin's `/_kigumi/health` every 2 seconds, as a kubelet probes a container:

- **Readiness**: `200` means the plugin takes traffic. Any other answer, such as `503` while it waits for its config or its sources, makes it `unhealthy`: core answers its routes and capabilities `503 plugin_unavailable` until it is ready again, and pushes its config again. Nothing restarts.
- **Liveness**: a plugin that answers at all, even `503`, is alive. A managed plugin that does not answer at all, as when it hangs or deadlocks, is ended (SIGTERM, then SIGKILL) and its supervisor starts it again: after three polls in a row once it was ready since it last started, after 30 (a minute) while it starts, as a Kubernetes startup probe allows a slow start. So answer `/_kigumi/health` from its own goroutine, quickly, without the locks your work holds, and never hang it. An external plugin is only logged: it is another's to restart.
- **Conditions**: the health answer may carry `conditions`, as Kubernetes' status conditions, which admins see on core's status: `{"status": "ok", "conditions": [{"type": "Synced", "status": "True", "reason": "Listed", "message": "All 3 sources listed", "lastTransitionTime": "..."}]}`. Types and reasons are CamelCase, status is `True`, `False` or `Unknown`; core keeps at most 16 and drops malformed ones. Name a type for what is well, as `Synced` or `Configured`, never for a problem (`SyncFailed`), so `True` is healthy: core serves each as `kigumi_plugin_condition`, and the `KigumiPluginConditionFalse` alert fires on one `False` for 15 minutes. A condition's `severity` says how bad `False` is, in entity-status.v1's words: `Error` (the default), `Warning`, or `Info` for one that is no problem, such as an optional provider away, which alerts and [health notifications](operations.md#health-notifications) leave out.

Which conditions to report, so every plugin says why it is not well the same way:

- **`Configured`**, always: `True` once the plugin took a config core pushed, else `False` with reason `WaitingForConfig`. A plugin that only serves pages reports it alone.
- **One condition for each thing outside the plugin it fetches, loads or calls**: a repository it clones (`RepositorySynced`), feeds (`FeedsFetched`), files it loads (`PoliciesLoaded`), an identity provider (`ProviderDiscovered`), a service it calls (`MailServerReachable`). Set it from how the latest try went, its message the error an admin acts on, never a secret; `Unknown` before a first try.
- **Not another plugin's health**: a capability provider that is down reports that itself, and core shows it. Report what the plugin makes of their answers instead, such as whether all of them answered.
- **Gate readiness only on what the plugin cannot serve without**, such as policies for a permission provider. A source that serves what it has, problems included, is ready once its first fetch ended, so its consumers do not take it as empty while it loads. A service away while the plugin still serves is for admins only: the alert above finds it.

The Go SDK's `health` package sets these the same way (`SetConfigured`, `SetResult`, `ReadyWhenTried`), and a test fails any first-party plugin that does not report through it.

Every request core forwards to a plugin, from browsers and from other plugins' capability calls alike, passes the plugin's **circuit breaker** and **bulkhead**, so one plugin that fails or hangs neither holds core's connections nor slows the others. After 5 transport failures or gateway answers (`502`, `504`) in a row the breaker opens: core answers `503 plugin_unavailable` with `Retry-After` at once, without calling the plugin, for 5 seconds; then one request goes through (half-open), and its success closes the breaker, its failure opens it again for twice as long, up to a minute. A plugin's own `503` is its readiness and never counts. The bulkhead caps a plugin's requests in flight at 256, and its event streams apart at 2000; past either, core answers `503 plugin_busy` with `Retry-After`. A request the plugin does not answer in time gets `504 plugin_timeout`.

When the monitor sees a plugin move to another status, core logs it and publishes `kigumi.plugin.status.changed.v1` (subject `plugin:<name>`, data `{plugin, from, to}`) to the plugins subscribed to it. `GET /_kigumi/status` gives each plugin's status and since when, its status text and conditions, its restarts (`livenessRestarts` counts those core caused) and its breaker, to plugins and to users with `core.status.read`; `kigumi plugins status` prints it. Core counts breaker trips and refusals in `/_kigumi/metrics` (`kigumi_plugin_breaker_trips_total`, `kigumi_plugin_requests_refused_total`).

What each failure looks like to an operator, the fixed limits and the alerts to set are in [operations.md](operations.md).


## Examples

[`internal/testplugin/echo`](../internal/testplugin/echo/main.go) is a minimal reference implementation in about 200 lines of Go. Its behaviour is set through the environment: `ECHO_MANIFEST` replaces the manifest, `ECHO_AUTH_SUB` and `ECHO_AUTH_GROUPS` (or `ECHO_AUTH_GUEST=1` for `{"guest": true}`) make it answer `auth.v1`, only for requests carrying the cookie `ECHO_AUTH_COOKIE` or the bearer token `ECHO_AUTH_BEARER` when those are set, and `ECHO_CATALOG_USERS` makes it answer `catalog.v1` user lookups; `ECHO_RELAY=1` makes it replay requests under `/relay/` to core with its own token, so a test can call capabilities as that plugin. The end-to-end test in [`e2e/`](../e2e/e2e_test.go) shows them in use. The first-party plugins in [kigumi-plugins](https://kigumi.sadman.xyz/kigumi-plugins) are real examples.
