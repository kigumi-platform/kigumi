# Running a plugin

A plugin runs in one of two ways:

- **Managed:** kigumi.yml says `run:`. Core starts the program, gives it its settings and restarts it when it fails.
- **External:** kigumi.yml says `url:`. You run it yourself, for example in Kubernetes, and give it its settings.

## Endpoints

| Endpoint | What to answer |
|---|---|
| `GET /_kigumi/manifest` | The [manifest](manifest.md). |
| `PUT /_kigumi/config` | Take the config core sends as JSON: checked, with defaults filled in. |
| `GET /_kigumi/health` | `200` when ready for traffic, else `503`. Answer `503` until you have your config. See [Health](health.md). |
| `GET /_kigumi/metrics` | Your [metrics](telemetry.md#metrics), if the manifest declares them. |
| `<mount>/*` | Your pages. Core passes on the full path, with the mount. |
| `/api<mount>/*` | Your API. |
| `/_kigumi/cap/<capability>/*` | Each [capability you provide](providing.md). |

A `ui.v1` provider also answers `/_kigumi/cap/ui.v1/<file>` with the shell's static files. Core serves them at `/_kigumi/ui/<file>`.

## Environment

| Variable | Value |
|---|---|
| `KIGUMI_PLUGIN_NAME` | The plugin's name in kigumi.yml. |
| `KIGUMI_LISTEN` | Where to listen: `unix:<path>`. |
| `KIGUMI_TOKEN` | Your token. Core sends it with every request, and you send it with every call to core. |
| `KIGUMI_CORE` | Core's address, for your calls to it. |
| `KIGUMI_STOP_WITH_STDIN` | `true`: core keeps your standard input open for as long as it runs. See [Stop with core](#stop-with-core). |
| `KIGUMI_BASE_URL` | kigumi's public address (`server.baseUrl`), for links and redirects. |
| `KIGUMI_CONFIG` | Your config as JSON, defaults filled in. `{}` until core has read your manifest. |
| `KIGUMI_DATA_DIR` | A directory of your own. Keep anything that must survive a restart here. |
| `KIGUMI_DATABASE_URL` | Your own PostgreSQL schema, when your manifest says `database: true` and kigumi.yml has a database. See [Keep records](#keep-records). |
| `KIGUMI_DATABASE_MIGRATE` | With it: `auto`, or `manual` to wait for `kigumi db migrate`. |
| `KIGUMI_DATABASE_MAX_CONNECTIONS` | With it: the most connections to open. |
| `KIGUMI_LOG_LEVEL` | `debug`, `info`, `warn` or `error`, from `telemetry.log.level` in kigumi.yml. |
| `KIGUMI_TIMEZONE` | The zone for times you write as text for people, when no person's or group's zone applies. See [Time zones](../time-zones.md). |

A managed plugin gets only these variables of core's own: `PATH`, `HOME`, `USER`, `LANG`, `LC_*`, `TZ`, `TMPDIR`, `SSL_CERT_FILE` and `SSL_CERT_DIR`. Pass secrets through `${VAR}` in the plugin's config.

`KIGUMI_CORE` is the address core listens on. When core listens on every address (`0.0.0.0` or `::`), it is the loopback address instead.

### Use the name you are given

Use `KIGUMI_PLUGIN_NAME` wherever the plugin names itself. Then one binary can run as several plugins, such as two `auth-oidc` for two identity providers, each with its own `mount`.

### Stop with core

Core stops a managed plugin with SIGTERM. Finish the requests you have, close your records and exit within 10 seconds.

Core can also end without stopping you, for example when it is killed. A plugin that stays keeps its records locked, and the next core can't start it. On Linux, you get SIGTERM then too. Elsewhere, read standard input until it ends, then stop. Nothing is ever written to it. The Go SDK's `listener.Open` does this for you.

### Never choose your own address

A fixed port in your code can clash with another plugin's. Listen where `KIGUMI_LISTEN` says:

- **Managed:** a socket only core's plugins can reach. Make it readable by your plugin only (`0600`). Core removes it when it stops.
- **External:** whoever deploys the plugin sets the address, with `KIGUMI_LISTEN` or a `-listen` flag. `-listen 127.0.0.1:0` takes any free port, and the plugin logs which.

With no address at all, exit with code 2 and an error. The Go SDK's `listener` package does all of this.

## Keep records

Say `database: true` in the manifest. Your records are then in one of two places:

- **SQLite,** a file in `KIGUMI_DATA_DIR`, when `KIGUMI_DATABASE_URL` is empty
- **PostgreSQL,** in a schema only you can use, when it is set

A plugin that runs elsewhere gets the same with `KIGUMI_DATABASE=core`: it asks core, with `GET /_kigumi/database` and its token. Ask again when signing in fails, since the password can change.

Also:

- **Start while the database is away.** Answer `503` with the code `store_unavailable` until it is back.
- **Answer `db status`, `db migrate` and `db check`** on your command line, with `--json`. `kigumi db` runs them.
- **Take part in backups and moves.** `db export --json` writes your records to stdout, in any format, and its JSON answer to stderr. `db import --json` reads them from stdin. Refuse to import over records unless `--replace` is given, and import all or nothing.
- **Keep older versions working** when you change the schema. During an upgrade, both versions run.

The Go SDK's `store` package does all of this, for both databases.

## Change and restart

While you write a plugin, start kigumi with `kigumi dev` instead of `kigumi run`:

```sh
kigumi dev          # every plugin whose source it finds
kigumi dev hello    # only this one
```

It is the same kigumi, with the same `kigumi.yml`. Sign-in and permissions work as in production, so you notice a missing permission right away.

| You save | What happens |
|---|---|
| A plugin's code | That plugin is built and restarted. Open pages reload. |
| Code that doesn't build | The version before runs on. The error is in the terminal and on your open pages. |
| A Go module on your computer that plugins use, through `replace` or `go.work` | Every plugin that uses it is built and restarted. |
| `kigumi.yml` | It is applied, as by [`kigumi reload`](../configuration.md#applying-a-change). With a problem in it, the settings from before stay. |

A page where you typed something doesn't reload by itself. It offers a **Reload** button.

**Never use `kigumi dev` in production.** Its pages show what builds print. It only listens on the computer it runs on, whatever `server.listen` says.

### Where the source is

For a program `bin/hello`, or `hello/bin/hello`, kigumi looks next to it:

1. A folder `hello`, or the folder `bin` is in.
2. A folder `cmd/hello`.

It runs `make build` when there is a Makefile with that target for the program, else `go build`. Plugins without source there run as they are.

For another place or another language, say it in `kigumi.yml`:

```yaml
plugins:
  - name: reports
    run: ./reports/start.sh
    dev:
      dir: ./reports
      build: npm run build
```

Everything in `dir` is watched, except files git ignores. Without `build`, and with neither a Makefile nor Go, the plugin is only restarted.

### Without `kigumi dev`

Build the plugin and restart it. Core and the other plugins keep running:

```sh
go build -o bin/hello ./hello && kigumi plugin restart hello
```

The command waits until the plugin is ready; `--wait=false` skips that. You need the permission `core.plugins.restart`, and `core.status.read` to wait.

Core reads the manifest again after a restart, so changes to it apply too. If the new manifest conflicts with another plugin, such as by using its path, the plugin stays out and its status tells you why.

A restart you ask for never counts as a crash. `kigumi plugin status hello` shows the plugin's status, its conditions and why it last restarted. Over HTTP, a restart is `POST /_kigumi/plugins/<name>/restart`.

## Logs

Write one JSON object per line to stderr:

```json
{"level": "INFO", "msg": "report ready", "report": "r-42", "request_id": "8f3a"}
```

Core logs it again in its own format, with the plugin's name as `plugin`. In Go, `slog.NewJSONHandler(os.Stderr, nil)` writes exactly this.

- **Level:** `DEBUG`, `INFO`, `WARN` or `ERROR`. Respect `KIGUMI_LOG_LEVEL`.
- **Time:** core sets it, so yours is dropped.
- **A field named `plugin`** becomes `plugin_field`.
- **Anything else,** such as plain text or stdout, is logged as text at `INFO`.
- **Requests:** put core's `X-Request-Id` on the lines of a request as `request_id`. You can then follow it from core's log into yours.

Never log tokens, cookies, `X-Kigumi-Identity` or secrets from your config.

## External plugins and containers

Whoever deploys an external plugin sets the variables above. Support two more things so that it runs well in a container:

- **`KIGUMI_TOKEN_FILE`:** a file with the token, read when `KIGUMI_TOKEN` is not set. A mounted secret is safer: `docker inspect` and `/proc` show environment variables.
- **`-probe`:** a flag for the container's health check. The binary asks the running plugin for `/_kigumi/health` with its own token, and exits `0` when it is ready. The check then needs no curl and no token.

In Go, the SDK's `envfile` and `listener.Probe` do these. Every plugin in kigumi-plugins has both. See [Running in containers](../containers.md).
