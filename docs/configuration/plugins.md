# Plugin options

Each item under `plugins` is one plugin. Core runs it for you, or connects to one that runs elsewhere:

```yaml
plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
    trustRoot: true
    config:
      refresh: 30s

  - name: scaffolder
    url: http://scaffolder:8080
    tokenFile: ./secrets/scaffolder-token
    manifest: ./manifests/scaffolder.yml
```

You need at least one plugin, and one of them must be a sign-in plugin.

| Key | Default | Meaning |
|---|---|---|
| `plugins[].name` | required | The plugin's name, as in its manifest. Unique. Lowercase letters, digits and `-`, at most 63 characters. |
| `plugins[].title` | its sidebar label, else the manifest's title | Its [name for people](#two-of-the-same-plugin), at most 60 characters. |
| `plugins[].run` | | The program to start. Core runs and restarts it. |
| `plugins[].url` | | The address of a plugin that runs elsewhere. Every plugin has either `run` or `url`. |
| `plugins[].token` | none | With `url`: the token core sends to the plugin. |
| `plugins[].tokenFile` | none | With `url`, in place of `token`: a file that holds it. |
| `plugins[].config` | `{}` | The plugin's own options. See its README. |
| `plugins[].database` | as `database` says | Where it [keeps its records](database.md). |
| `plugins[].database.urlFile` | none | With `run`: a file with a [PostgreSQL URL of its own](database.md#another-server-for-one-plugin). |
| `plugins[].database.maxConnections` | `database.maxConnections` | The most database connections each replica of it opens. |
| `plugins[].mount` | the manifest's, else `/<name>` | [The path](#the-path) its pages are at. |
| `plugins[].requires` | none | Capabilities it needs, on top of its manifest's, such as `permission.v1`. |
| `plugins[].manifest` | `plugin.yml` next to `run` | [A copy of its manifest](#keep-a-copy-of-the-manifest). |
| `plugins[].sharedFs` | `false` | With `url`: accept a plugin that [needs local files](#plugins-that-run-elsewhere). |
| `plugins[].env` | none | With `run`: [environment variables](#environment-variables). |
| `plugins[].dev` | found by itself | With `run`: how [`kigumi dev`](../plugins/running.md#where-the-source-is) builds it. |
| `plugins[].dev.dir` | next to `run` | The folder of its source. |
| `plugins[].dev.build` | `make build` or `go build` | The command that builds it. |
| `plugins[].nav` | the manifest's | [Its sidebar entry](#change-the-sidebar). |
| `plugins[].telemetry` | | [Its logs, metrics and traces](#a-plugins-own-telemetry). |
| `plugins[].trustRoot` | `false` | [Confirm](#confirm-what-you-trust) a sign-in, permission or catalog plugin. |
| `plugins[].isolation` | `kit` | How other pages [show its parts](#how-other-pages-show-it): `kit`, `frame` or `native`. |
| `plugins[].delegation` | the manifest's | [Limit what it does](#limit-what-it-does-for-people) for the person using it. |
| `plugins[].identity` | none | Sign-in plugins: [a prefix](#a-second-group-of-users) for its users and groups. |
| `plugins[].serviceAccount` | none | [The account](#give-it-an-account) it acts as when no person is asking. |
| `plugins[].assumeServiceAccounts` | `false` | Let it [act as teams' accounts](#let-it-act-as-teams-accounts) too. |
| `plugins[].exportEvents` | `false` | Let it [send events outside](#let-it-send-events-outside) kigumi. |

Core checks `config` against the manifest's schema and fills in its defaults. A plugin only ever receives its own options.

## Plugins that core runs

With `run`, core starts the plugin, gives it a new token each time, and restarts it when it fails.

**The plugin runs as core's user.** It can read every other plugin's files, so use `run` only for plugins you trust as much as core.

### Where its source is

Only [`kigumi dev`](../plugins/running.md#change-and-restart) reads `dev`. It finds most plugins' source by itself. For another place or another language, name the folder and the command:

```yaml
plugins:
  - name: reports
    run: ./reports/start.sh
    dev:
      dir: ./reports
      build: npm run build
```

`dir` is required with `dev`. Both do nothing with `kigumi run`, so the same file works in production.

## Plugins that run elsewhere

With `url`, your platform runs the plugin and isolates it. Do this for any plugin you don't fully trust. See [Trusting plugins](../operations/trusting-plugins.md).

```yaml
plugins:
  - name: docs-source-fs
    url: http://docs-source-fs:8080
    token: ${DOCS_SOURCE_TOKEN}
    sharedFs: true
```

- **Give `token` or `tokenFile`, not both.** With a file, such as a mounted Kubernetes secret, the token is never in `kigumi.yml` or core's environment. Core reads the file when it starts and on `kigumi reload`, and drops spaces and line ends around it. An empty file is an error.
- **Some plugins need files core shares with them** (`runtime.localFs` in the manifest). Core refuses those with `url`, unless you set `sharedFs: true`.
- **`env`, `telemetry.log` and `telemetry.tracing` aren't allowed.** Set those where the plugin runs.

### Several replicas

Core finds the replicas of a plugin through DNS. Set `url` to a name that lists every replica's IP address, and core looks it up again every 5 seconds:

```yaml
plugins:
  - name: docs
    url: http://docs-replicas:8080
    tokenFile: /etc/kigumi/tokens/docs
```

In Kubernetes, that name is a headless Service. Set `publishNotReadyAddresses`, because a new replica only gets ready once core has sent its config:

```yaml
apiVersion: v1
kind: Service
metadata:
  name: docs-replicas
spec:
  clusterIP: None
  publishNotReadyAddresses: true
  selector: { app: docs }
  ports: [{ port: 8080 }]
```

Behind any other Service or load balancer, core sees one address. It then can't give each replica its config, and warns with the condition `ReplicasReady`.

- **Every replica gets the same token** and its own config, health checks and connections.
- **A request goes to a ready replica,** the least busy first. If core can't reach it, it tries another one once, unless the request may already have changed something.
- **A replica that keeps failing** gets no requests for 5 seconds, then twice as long each time, up to a minute.
- **A plugin that keeps its records in SQLite runs as one replica.** Core uses the oldest and reports the others. Give the plugin [a PostgreSQL database](database.md) to use them all.

**During an upgrade,** old and new replicas work side by side if the new version still offers everything the old one does, at the same path, and requires nothing more. If not, the new ones wait until the last old one is gone.

An IP address, `localhost` or an address behind an HTTP proxy counts as one replica.

### Keep a copy of the manifest

`kigumi validate` and `kigumi schema` don't call the plugin. They read its manifest from a file. Write that file from the plugin itself:

```sh
scaffolder --manifest > manifests/scaffolder.yml
```

Keep it with your config, and write it again with each release of the plugin. A missing file is an error for `kigumi validate`.

When core starts, it compares the copy with the running plugin. If the version, capabilities or config schema differ, it logs a warning that the copy is out of date.

## The path

```yaml
plugins:
  - name: permission-rbac
    run: ./kigumi-plugins/permission-rbac/bin/permission-rbac
    trustRoot: true
    mount: /access
    requires: [catalog.v1]    # start after the catalog it reads policies from
```

`mount` must start with `/`, must not end with `/`, and must be unique. It can't be `/`, or be on or under `/api`, `/_kigumi` or `/_cap`.

The plugin's API is at `/api<mount>`, so `/_cap` would clash with `/api/_cap/*`, where browsers call capabilities.

## Two of the same plugin

`title` tells them apart wherever core names a plugin to people:

```yaml
plugins:
  - name: workflow-dagu
    title: Dagu (prod)
    run: ./kigumi-plugins/workflow-dagu/bin/workflow-dagu
```

Pages use it, for example, to name the engine a workflow runs on or the source of a calendar. It is also in the API reference and in `/_kigumi/providers/<capability>`. It doesn't change the sidebar, which `nav.label` does.

## Change the sidebar

```yaml
plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
    trustRoot: true
    nav:
      label: Software
      icon: list
      order: 10
      badge: notifications/unread
  - name: calendar
    run: ./kigumi-plugins/calendar/bin/calendar
    nav:
      hidden: true
```

| Key | Meaning |
|---|---|
| `plugins[].nav.label` | The text, at most 40 characters. It also names the plugin in the API reference. |
| `plugins[].nav.icon` | One of the UI shell's icons. |
| `plugins[].nav.order` | Lower comes first. Equal ones are sorted by label. |
| `plugins[].nav.badge` | The [badge](../plugins/badges.md) beside it, as `<plugin>/<id>`, or `none`. |
| `plugins[].nav.hidden` | `true` leaves the entry out. Its pages still open. Not with `label`, `icon` or `order`. |

- What you leave out stays as the plugin's manifest has it.
- A plugin with pages but no entry gets one when you set `label`.
- The badge can be another plugin's, such as unread notifications beside Home. It must be one that a configured plugin declares, and not one about an entity.

`kigumi validate` and `kigumi reload` refuse a wrong badge, and `nav` on a plugin without pages. A core that starts with one leaves it out and logs a warning.

## Environment variables

```yaml
plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
    trustRoot: true
    env:
      OTEL_EXPORTER_OTLP_HEADERS: ${CATALOG_OTLP_HEADERS}
```

A plugin doesn't get core's whole environment. It gets only `PATH`, `HOME`, `USER`, `LANG`, `TZ`, `TMPDIR`, `SSL_CERT_FILE`, `SSL_CERT_DIR` and `LC_*`, plus what core sets for it.

- **Secrets:** write `${NAME}`, which core fills in from its own environment. Core never logs the values.
- **Names** have capital letters, digits and `_`. `KIGUMI_*` belong to core and are refused.
- **They win over the `OTEL_*` settings** core gives a plugin [while tracing is on](#a-plugins-own-telemetry). Core doesn't pass on its own `OTEL_EXPORTER_OTLP_HEADERS`, so set it here if the collector needs credentials.

## A plugin's own telemetry

```yaml
plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
    trustRoot: true
    telemetry:
      log:
        level: debug
      metrics:
        enabled: true
        maxSeries: 5000
      tracing:
        enabled: true
        sampleRatio: 0.1
```

| Key | Default | Meaning |
|---|---|---|
| `plugins[].telemetry.log` | | The plugin's logging. Only with `run`. |
| `plugins[].telemetry.log.level` | `telemetry.log.level` | Its log level, to debug one plugin alone. |
| `plugins[].telemetry.metrics` | | Its metrics, if its manifest has `telemetry.metrics`. |
| `plugins[].telemetry.metrics.enabled` | `true` | `false`: core doesn't read them. |
| `plugins[].telemetry.metrics.maxSeries` | `2000` | The most series core takes each time, 1 to 100000. |
| `plugins[].telemetry.tracing` | | Its own spans. Only with `run`. |
| `plugins[].telemetry.tracing.enabled` | `true` | `false`: the plugin gets no tracing settings. |
| `plugins[].telemetry.tracing.sampleRatio` | `telemetry.tracing.sampleRatio` | The share to keep of the traces it starts itself, 0 to 1. |

- **Metrics:** turn them off for a plugin whose series grow without end, or one that Prometheus scrapes itself. Core drops series over the limit and counts them in `kigumi_plugin_scrape_dropped_total{reason="limit"}`.
- **Tracing:** while `telemetry.tracing` is on, core gives the plugin the `OTEL_*` settings that send its spans to the same collector. `sampleRatio` is for its background work. A trace core started keeps core's choice.

See [Telemetry](../operations/telemetry.md) for what plugins send.

## Confirm what you trust

Sign-in, permission and catalog plugins are the **trust root**. Policies rest on what they answer, so no policy limits their own calls.

You must set `trustRoot: true` on every plugin that provides `auth.v1`, `permission.v1` or `catalog.v1`, and on no other. Otherwise core doesn't run that plugin, and `kigumi validate` fails. So a plugin never gets there through an install or upgrade without you confirming it.

Trust these plugins as much as core. The Status page shows which ones they are.

## How other pages show it

Plugins can add tabs and cards to other plugins' pages, such as an entity's page in the catalog. `isolation` says how:

```yaml
plugins:
  - name: scorecards
    run: ./plugins/scorecards
    isolation: frame
```

| Value | How it is shown |
|---|---|
| `kit` | The page draws it with its own components, so it looks like part of the page. |
| `frame` | In a frame of its own. Parts that aren't made with those components are always shown this way. |
| `native` | Straight in the page, with the user's whole session. |

With `kit` and `frame`, it is sandboxed and can call only the plugin's own API. Use `native` only for plugins you trust as much as core.

## Limit what it does for people

```yaml
plugins:
  - name: docs
    run: ./kigumi-plugins/docs/bin/docs
    delegation:
      catalog.v1: [catalog.entity.read]
```

When this plugin calls the catalog for a person, it can only read entities, whatever else the person can do. So a compromised plugin can't use someone's session for more.

- The values are the capability's own permissions (`x-kigumi-permissions` in its contract). A permission includes those it implies.
- Core denies a check of any other, with the reason `withheld`. It counts them in `kigumi_permission_withheld_total`.
- You can only narrow what the plugin's manifest declares. With more than that, core doesn't run the plugin.
- For a capability that neither names, [`permissions.delegation`](permissions.md#what-a-plugin-can-do-for-a-person) decides.

The Status page shows what each plugin doesn't take.

## A second group of users

You might have a second sign-in plugin for people outside your main directory, such as partners who sign in with Google. Give it a prefix, so nobody there can be taken for one of your own users:

```yaml
plugins:
  - name: partners
    title: Partner sign-in
    run: ./kigumi-plugins/auth-oidc/bin/auth-oidc
    trustRoot: true
    identity:
      prefix: partner
```

| Key | Meaning |
|---|---|
| `plugins[].identity.prefix` | Goes before every user and group name the plugin sends. Lowercase letters, digits and `-`, at most 16 characters. |

This plugin's `carol` is `user:default/partner.carol`, and its group `dev` is `group:default/partner.dev`, whatever the plugin sends.

- **Your main directory's plugins have no prefix.** Core refuses a name from them that starts with another plugin's prefix and a dot.
- **Plugins with the same prefix share their users,** and so do all plugins without one. The same name is then the same person. Do this only when both sign in people of one directory, by a name that directory sets and never reuses. OIDC's `preferred_username` is not such a name.
- **A plugin with a prefix can't issue API tokens** or other credentials that act for a user.
- **Changing a prefix renames the users.** Their sessions, tokens and catalog entries no longer match.

Users and groups are always in the `default` namespace. Core refuses any other from every sign-in plugin.

## Give it an account

Some plugins have work to do when no person is asking. Such calls are made as the plugin itself, `plugin:default/<name>`, and policies can grant it permissions. To use a service account instead:

```yaml
plugins:
  - name: deployment-source-workflows
    run: ./kigumi-plugins/deployment-source-workflows/bin/deployment-source-workflows
    serviceAccount: deploy-reader
```

Give a name, or `serviceaccount:default/deploy-reader`. The plugin can get this account's identity from core, and no other's.

- The account needs a `ServiceAccount` entity in the catalog, and its owner must exist.
- It can do what its policies grant. Grant only what the plugin needs.
- Give each plugin an account of its own, owned by the team that runs the plugin.
- Core's and the plugins' logs show the account as the caller.

Plugins in the [trust root](#confirm-what-you-trust) don't need one: no policy limits their calls. [Act as a service account](../plugins/sign-in.md#act-as-a-service-account) has the API for plugin authors.

## Let it act as teams' accounts

`assumeServiceAccounts: true` is for a plugin that does work for teams as their own accounts. For example, the workflows plugin starts a trigger's runs as the account the trigger names.

```yaml
plugins:
  - name: workflows
    run: ./kigumi-plugins/workflows/bin/workflows
    assumeServiceAccounts: true
```

It takes two to agree: you, here, and the team that owns the account, by naming the plugin in the entity's `spec.assumableBy`. When the team takes the plugin out again, that applies within 30 seconds.

The plugin tells core what each identity is for, and the audit log keeps it as `core.serviceaccount.assume`. Turn this on only for plugins that need it.

## Let it send events outside

`exportEvents: true` lets a plugin hear every event that may leave kigumi, with its data, to deliver it to outside tools. notify-webhook does this for the webhooks teams subscribe.

```yaml
plugins:
  - name: notify-webhook
    run: ./kigumi-plugins/notify-webhook/bin/notify-webhook
    exportEvents: true
```

An event type's `export` says whether it may leave. The plugin still delivers each event only to those with the type's permission on its entities. Without this option, no event leaves through the plugin, so turn it on only for the one that delivers them.
