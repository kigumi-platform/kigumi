# Configuration

kigumi reads one file, `kigumi.yml`. This page gets you a working file. The [pages below](#every-option) list every option.

## Start with a small file

```yaml
apiVersion: kigumi/v1

plugins:
  - name: auth-basic                # sign-in with a password
    run: ./kigumi-plugins/auth-basic/bin/auth-basic
    trustRoot: true
  - name: ui-shell                  # the pages around the plugins
    run: ./kigumi-plugins/ui-shell/bin/ui-shell
```

You need `apiVersion` and at least one sign-in plugin. Everything else has a default.

- `run` starts a plugin and keeps it running. `url` connects to one that runs elsewhere, such as in its own container.
- `trustRoot: true` confirms that you trust the plugin as much as core. Sign-in, permission and catalog plugins need it.
- `config` holds the plugin's own options. They are in the plugin's README.
- Relative paths start from the folder `kigumi.yml` is in.

Start it:

```sh
kigumi run -c kigumi.yml
```

Without `-c`, kigumi reads `kigumi.yml` from the current directory. An unknown key is an error.

For production, also look at these:

- [`server.baseUrl`](configuration/server.md), the address people open.
- [`server.trustedProxies`](configuration/server.md#behind-a-proxy), when there is a proxy or load balancer in front.
- [Permissions](configuration/permissions.md): `required: true` and `delegation: declared`.
- [Audit](configuration/audit.md): a volume of its own, and a signing key you provide.
- [`telemetry.metrics`](configuration/telemetry.md#who-may-read-the-metrics), since the metrics are open to anyone until you set it.

## Checking a config

```sh
kigumi validate -c kigumi.yml
```

This makes the checks core makes when it starts, without starting anything. It covers every option, each plugin's `config`, mounts, named pickers and what plugins need from each other.

To check a plugin, it reads the plugin's manifest:

- For a plugin with `run`, that is the `plugin.yml` next to the binary. The plugins' `make build` writes it. After `go install` there is none: set `plugins[].manifest`, as below.
- For a plugin with `url`, set [`plugins[].manifest`](configuration/plugins.md#keep-a-copy-of-the-manifest) to a copy. The plugin prints it with `--manifest`.

A plugin without a manifest is noted and left unchecked. In CI, use `kigumi validate --strict`: a missing manifest is then an error. Run it before every deploy.

## Applying a change

```sh
kigumi reload
```

This has the running kigumi read the file again. It needs the permission `core.config.reload`. A file with a problem changes nothing, and the command tells you what is wrong.

| You changed | What happens |
|---|---|
| Added a plugin | It starts. |
| Removed a plugin | It gets no new requests, finishes the open ones and stops. Its data stays on disk. |
| A plugin's `run`, `url`, `token`, `env`, `database` or `config` | It starts again with the change. A plugin with `url` gets a new `config` while it runs. |
| Anything else about a plugin | It applies while the plugin runs. |
| `pickers` or `permissions` | It applies at once. |
| `server`, `auth`, `database`, `audit`, `telemetry` or `timezone` | Restart core. The command and `kigumi plugins status core` list what is waiting. |

Plugins you didn't change keep running. If a plugin restarts, its pages answer `503` for a moment.

### With several replicas

A replica is one running copy of core. [High availability](operations/high-availability.md) shows how to run several. Replicas that share a [`database`](configuration/database.md) all reload, whichever of them you call, and the command lists how each one did:

```text
kigumi-0: restarted: catalog
error: kigumi-1 rejected: its kigumi.yml has problems, so it goes on with the last one
  plugins[2]: unknown key "confg"
```

- **Each replica reads its own `kigumi.yml`.** Put the new file on all of them first.
- **Use the same file everywhere.** Set what a replica needs of its own, such as `audit.instance`, with a [`KIGUMI__` variable](configuration/environment.md). The [status](operations/monitoring.md#replicas) warns when the files differ.
- **They take turns.** The next one starts once the plugins that restarted are ready again, so there is always a replica to take requests.
- **It stops when a plugin isn't ready within a minute.** The rest keep their settings and are listed as `skipped`. Fix the file and reload again.
- **When the first replica rejects its file,** nothing changes on any.

The command exits 1 when a replica didn't reload, and names it. If you call the API yourself, read `replicas` in the answer: `200` only tells you about the replica that answered.

Core doesn't watch the file. `kill -HUP` doesn't reload it either: that opens the log files again.

## Secrets

Keep secrets out of the file. Refer to an environment variable of core instead:

```yaml
plugins:
  - name: scaffolder
    url: http://scaffolder:8080
    token: ${SCAFFOLDER_TOKEN}
```

- `${NAME}` works in any text value. An unset variable is an error.
- The result is always text. In a field that takes a number or a boolean, `${NAME}` is a type error.
- Many options take a file instead, such as `tokenFile`. Use those with mounted secrets.

## Setting keys from the environment

Any key can come from a variable, over the file or without a file:

```sh
KIGUMI__SERVER__BASE_URL=https://idp.example.com
KIGUMI__PLUGINS__CATALOG__CONFIG__PAGE_SIZE=50
```

Two underscores separate the levels, and a plugin goes by its name. See [Environment variables](configuration/environment.md) for lists, secrets from files and what wins.

`kigumi config show --origin` prints the config core runs with, and where each value came from.

## Completion in your editor

Write a JSON Schema of the file, with each plugin's own options in it:

```sh
kigumi schema -c kigumi.yml > kigumi.schema.json
```

Then start `kigumi.yml` with this line. The YAML extensions of VS Code and JetBrains read it, and show completion, descriptions and errors as you type:

```yaml
# yaml-language-server: $schema=./kigumi.schema.json
```

- Write the schema again when your plugins change. It reads the same manifests as `kigumi validate`.
- It needs none of the `${NAME}` variables set.
- It accepts `${NAME}` in place of any text with fixed values or a pattern.
- It checks shape only. `kigumi validate` also checks what a schema can't, such as unique names and mounts.

## Every option

| Page | Keys | What it is for |
|---|---|---|
| [Server](configuration/server.md) | `apiVersion`, `timezone`, `server` | Addresses, proxies, rate limits, events, the time zone. |
| [Sign-in](configuration/sign-in.md) | `auth` | Where groups come from, sessions, API tokens. |
| [Permissions](configuration/permissions.md) | `permissions` | Who can open a plugin, and what plugins can do for people. |
| [Database](configuration/database.md) | `database` | PostgreSQL for the plugins' records, in place of a file each. |
| [Audit](configuration/audit.md) | `audit` | The signed record of who did what. |
| [Telemetry](configuration/telemetry.md) | `telemetry` | Logs, metrics, traces and browser monitoring. |
| [Plugins](configuration/plugins.md) | `plugins` | Running plugins, their sidebar entries, accounts and trust. |
| [Pickers](configuration/pickers.md) | `pickers` | Where pages look up users, groups and other things. |
| [Time zones](time-zones.md) | `timezone` | Which zone people, groups and messages use. |
| [Environment variables](configuration/environment.md) | Any key | Setting keys without changing the file. |

[`examples/kigumi.yml`](../examples/kigumi.yml) sets every option, with a comment on each.

To sign the command line in, see [Command line](cli.md#signing-the-command-line-in).
