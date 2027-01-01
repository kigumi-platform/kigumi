# Manifest

The manifest tells core what your plugin is, has and needs. Core reads it from `GET /_kigumi/manifest`, as YAML or JSON.

A small one:

```yaml
apiVersion: kigumi/v1
name: hello
version: 0.1.0
description: Says hello
requires: [catalog.v1]
ui:
  entry: /
  nav:
    label: Hello
    icon: smile
```

Every field and limit is in the [protocol](../../spec/plugin/openapi.yml). This page explains the ones you choose.

## Fields

| Field | What it is for |
|---|---|
| `name` | Must equal the name in kigumi.yml. Report `KIGUMI_PLUGIN_NAME` when it is set. |
| `version` | Required. Which build runs. Change it with every release: the Status page shows it, and warns when replicas run different versions. |
| `title` | The plugin's name for people, where it has no nav label. At most 40 characters. |
| `mount` | The path the plugin is served under. Default: `/<name>`. |
| `provides` | Capabilities it implements. See [Providing capabilities](providing.md). |
| `requires` | Capabilities it cannot work without. It is `degraded` while no provider is ready, so handle a `503` from them, also at start. |
| `optional` | Capabilities it uses when installed. They never affect its status. |
| `whenDown` | What it does while a capability it calls is down. See [When a provider is down](capabilities.md#when-a-provider-is-down). |
| `permissions` | Its own permissions. See [Permissions](permissions.md). |
| `delegation` | What it may do for a person in other plugins. See [Delegation](permissions.md#delegation). |
| `configSchema` | JSON Schema of its `config:` in kigumi.yml. |
| `ui` | Its pages, menu links and top bar icons. |
| `public` | Static files served without sign-in. |
| `api.openapi` | Its API document. |
| `notifications` | Topics it sends notifications on. See [Notifications](providing.md#notifications). |
| `events` | Events it publishes and watches. See [Events](events.md). |
| `badges` | Counts it shows. See [Badges](badges.md). |
| `audit` | Its own audit types. See [Audit events](audit.md). |
| `database` | `true` when it keeps records in a database. See [Keep records](running.md#keep-records). |
| `telemetry` | That it serves metrics. See [Metrics](telemetry.md#metrics). |
| `auth` | Only for sign-in plugins, which must have it. See [Sign-in plugins](sign-in.md). |
| `runtime.localFs` | `true` when it needs core's filesystem. It can then run as an external plugin only with `sharedFs: true`. |

A capability name looks like `catalog.v1`. List each one only once. The exception is a [many-provider capability](capabilities.md#many-providers), which can be in `provides` and also in `requires` or `optional`.

## Choose a name

A good name tells people what the plugin does before they read about it:

| Your plugin | Name it | Such as |
|---|---|---|
| Adds a feature | A plain name | `catalog`, `workflows` |
| Only connects a tool to one contract | `<contract>-<tool>` | `catalog-source-git`, `notify-email` |
| Shows a tool on pages of its own, and can feed other plugins | The tool, or the kind of tool | `registry` |

Make one plugin for a tool, even when it provides several capabilities. It then has one address, one credential and one set of permissions.

## Pages, menu and top bar

```yaml
ui:
  entry: /                       # the plugin's first page, under its mount
  nav:                           # its sidebar item
    label: Hello
    icon: smile
    order: 10
  menu:                          # links in the user menu, at most 8
    - label: Hello settings
      path: /settings
      section: account
      icon: settings
      permission: hello.greetings.manage
  header:                        # icons in the top bar, at most 2
    - id: inbox
      label: Notifications
      path: /
      icon: bell
      panel: inbox.v1
```

A menu link's `section` decides where it shows:

- **`account`** (the default): a section of the person's Settings.
- **`admin`:** the user menu.
- **`help`:** the user menu. The only section guests see.

`permission` shows a link only to people who hold it. Nobody sees the link when no plugin provides `permission.v1`. It can be one of your own global permissions, or one of core's:

- `core.sessions.manage`
- `core.events.watch`
- `core.status.read`
- `core.plugins.restart`
- `core.config.reload`
- `core.audit.hold.read`
- `core.audit.hold.manage`

To show it to holders of any of several permissions, use `anyPermission` with 1 to 8 names instead.

A top bar item needs an `icon`. Its `panel` names a capability you provide that the shell can draw as a dropdown.

## Public files

```yaml
public: [/assets/]
```

These paths are served to anyone, without sign-in. A path that ends in `/` covers everything below it. You can list at most 8.

Use them only for static files, such as scripts that run in sandboxed frames. Core allows only `GET` and `HEAD`, passes on no cookies and no identity, and adds `Access-Control-Allow-Origin: *`. Of your answer's headers it keeps only `Content-Type`, `Content-Length`, `Content-Encoding`, `ETag`, `Last-Modified`, `Cache-Control` and `Content-Security-Policy`.

## API document

```yaml
api:
  openapi: /openapi.json
```

Set this when users or tools call your API. Core serves the document at `/api<mount>/openapi.json`, and paths in it are relative to `/api<mount>`. It does two things:

- The API docs list your API.
- The API token form offers your plugin as its own choice. Without it, only a token with access to every plugin reaches your API.

## Ship the manifest as a file

Put a copy named `plugin.yml` next to your binary. Then `kigumi validate` can check the config, mounts and dependencies without starting anything, for example in CI.

The usual way is a `--manifest` flag that prints the manifest and exits. It must work without a token, config or core:

```sh
bin/hello --manifest > bin/plugin.yml
```

For an external plugin, publish this output with every release. Operators keep it with their config as `plugins[].manifest`. Core warns when the running plugin's manifest no longer matches it.

The `name` in the file is only the default: `validate` uses the name in kigumi.yml.
