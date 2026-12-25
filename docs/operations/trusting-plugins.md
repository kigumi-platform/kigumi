# Trusting plugins

A plugin core runs (`run:`) shares core's user and host. **Run a plugin that way only if you trust it as much as core.** In practice, those are the plugins you build and review. Run any other as an external one, in a container of its own.

kigumi limits what a plugin may do through kigumi. The operating system limits what its process may do on the host. You need both.

## Run a plugin you don't fully trust

Its [container image](../containers.md) is set up for this. It runs as non-root with a read-only root filesystem, has a health check (`-probe`), and reads its token from a file (`KIGUMI_TOKEN_FILE`).

In `kigumi.yml`:

```yaml
permissions:
  delegation: declared            # a plugin that declares no permissions gets none
plugins:
  - name: reports
    url: http://reports:8080
    tokenFile: /run/secrets/reports-token
    isolation: frame              # never native
    delegation:
      catalog.v1: [catalog.entity.read]
```

On the platform:

- **Container:** give it its own container or pod, as a non-root user, with a read-only root filesystem.
- **Volume:** give it its own for its data, never core's or another plugin's.
- **Token:** mount core's copy only into core. The plugin gets its copy from its own secret.
- **Network:** let core reach it, let it reach core, and let out only the hosts it needs.

Then narrow its rights:

- **`delegation`** limits what it may do for a person. List only what you checked it needs.
- **`serviceAccount`** gives it rights of its own. Leave it out, or grant only what it needs. The Access column on the Status page and `permission_rbac_plugin_decisions_total` show what its policies allow.
- **`isolation`** stays `frame` until you trust its UI.

## What kigumi enforces for every plugin

- **Identity:** each plugin has its own token. It calls either as the person it acts for, or as itself: `plugin:default/<name>`, or its `plugins[].serviceAccount`.
- **Short-lived identities:** an identity token lasts 5 minutes, and works only for the plugin it was signed for.
- **Capabilities:** a plugin can call only those its manifest requires or uses.
- **Acting for a person:** it gets only the contract permissions it declares (`delegation`). With `permissions.delegation: declared`, a plugin that declares nothing gets nothing.
- **Acting for itself:** it gets only what the policies that name it grant.
- **Facts:** it can't influence the facts a policy judges. The permission provider reads the entities from the catalog itself.
- **UI extensions:** they run in a sandbox in other plugins' pages, with `plugins[].isolation: kit` or `frame`. `native` has no sandbox.

## What a plugin core runs can reach

Its process runs as core's operating-system user. It can read and write whatever that user can:

- every other plugin's data directory, `<server.dataDir>/<name>/`, such as an auth plugin's keys or stored tokens
- core's files, and `kigumi.yml`
- core's network

The data directories have mode `0700`. That keeps out other users, not other plugins.

## The trust root

The auth, permission and catalog providers are the trust root (`trustRoot: true`). They decide who people are, what they may do, and what the catalog says. Policies can't limit them, because policies rest on them.

- Run them as part of core: managed, or in core's own pod.
- Change them only through reviewed configuration.
- Keep the trust root small. Put a feature that doesn't need to be there in a plugin of its own.

Core doesn't limit their other calls either, such as an auth plugin sending a notification. A compromised trust-root plugin could already do anything, so a limit there would protect nothing.
