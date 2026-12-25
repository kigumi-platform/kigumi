# Permission options

The `permissions` section. Who may do what is decided by a permission plugin, such as [permission-rbac](https://kigumi.sadman.xyz/kigumi-plugins). These options say how core uses it.

For production:

```yaml
permissions:
  required: true
  pluginAccess: true
  delegation: declared
```

| Key | Default | Meaning |
|---|---|---|
| `permissions.required` | `false` | `true`: there must be a permission plugin. |
| `permissions.pluginAccess` | on with a permission plugin | Check who may [open each plugin](#who-can-open-a-plugin). |
| `permissions.delegation` | `all` | What a plugin can do [for the person using it](#what-a-plugin-can-do-for-a-person), when nothing else says: `all` or `declared`. |

With `required` or `pluginAccess` set to `true`, core doesn't start without a permission plugin, and `kigumi validate` fails. `pluginAccess: false` turns the check off.

## Who can open a plugin

With `pluginAccess`, core checks the permission `plugin.access` before it forwards a request to a plugin.

Without access, a person gets `403 forbidden`: JSON for `/api/*`, a small page elsewhere. The plugin also isn't in their sidebar, or in the plugin list `/` shows when no UI shell is installed. With a shell, `/` goes to the shell.

- **The sidebar needs a sign-in.** `/_kigumi/nav` answers `401` to anyone else.
- **If the permission plugin can't answer,** requests get `503 permission_unavailable`. They are never let through.
- **A change applies within 10 seconds** of the permission plugin loading it. Core keeps each answer that long.

Core doesn't check access for sign-in plugins, `/_kigumi/*`, or browser calls to a capability at `/api/_cap/*`. One kind of browser call is checked: a call that names a provider, such as `/api/_cap/picker.v1@<plugin>/...`, needs access to that plugin.

## What a plugin can do for a person

When a plugin calls a capability for someone, it uses that person's rights. `delegation` limits which of them, so that a compromised plugin can't do everything the person can.

A plugin declares what it needs in its manifest. For a capability it doesn't declare:

- **`all`:** it can use all of the capability's permissions that the person has. This keeps older plugins working.
- **`declared`:** it can use none. Use this in production, so every plugin gets only what it asks for.

With `declared`, core logs each capability a plugin calls without declaring it when it starts. `kigumi validate` notes them too. If a plugin needs one, name the permissions yourself:

```yaml
plugins:
  - name: docs
    run: ./kigumi-plugins/docs/bin/docs
    delegation:
      catalog.v1: [catalog.entity.read]
```

See [`plugins[].delegation`](plugins.md#limit-what-it-does-for-people).
