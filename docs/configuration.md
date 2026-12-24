# Configuration

Everything `kigumi.yml` accepts, and how core behaves with it.

[`examples/kigumi.yml`](../examples/kigumi.yml) sets every option, with a comment on each. Each plugin's own options, under its `config`, are in that plugin's README.

## Reference

Core reads `kigumi.yml` from the current directory, or the file given with `-c`. Any key can also be set from the environment, over the file or with no file at all: see [Setting keys from the environment](#setting-keys-from-the-environment). Unknown keys are errors. Relative paths (`run`, `server.dataDir`) resolve against the config file's directory.

```yaml
apiVersion: kigumi/v1            # required, must be kigumi/v1
timezone: UTC                    # IANA zone for times written for people, such as Europe/Berlin

server:
  listen: :8080                  # host:port to serve on. Default ":8080"
  baseUrl: http://localhost:8080 # public URL, passed to managed plugins as KIGUMI_BASE_URL.
                                 # Default "http://localhost:<listen port>"
  dataDir: data                  # parent of per-plugin data dirs. Default "data"
  contractCheck: off             # off (default), warn or enforce: hold plugins' answers to their contracts
  rateLimit:
    user:                        # each signed-in user, and each API token
      perMinute: 1200
      burst: 300
    anonymous:                   # callers nobody signed in, by address
      perMinute: 300
      burst: 75
    webhook:                     # webhooks sent straight to kigumi, by address
      perMinute: 3000
      burst: 750
  trustedProxies: []             # proxies whose X-Forwarded-For core believes, such as [10.0.0.0/8]
  hideVersion: false             # keep core's version from users; admins still see it
  events:                        # core's event hub
    retention: 15m               # how long watchers can resume after a disconnect
    maxEvents: 50000             # most events kept for resuming, in memory
    publishRate:                 # each plugin's publishes
      perMinute: 60000
      burst: 10000

auth:
  users: auth                    # "auth" (default) or "catalog"
  unknownUsers: deny             # users: catalog only: "deny" (default) or "claims" for users without a User entity
  sessions:                      # sign-ins core keeps, for auth plugins with auth.sessions: core
    idleTimeout: 8h
    maxAge: 168h
    maxPerUser: 20
    recentSignIn: 15m
  credentials:                   # delegated credentials, such as API tokens
    ownerMaxIdle: 720h
    ownerRefresh: 1h

permissions:
  pluginAccess: true             # default: on when a plugin provides permission.v1
  required: false                # true: refuse to start without a permission.v1 provider
  delegation: declared           # all (default) or declared: what a plugin acting for a person takes of a contract it declares nothing for

audit:                           # who did what, signed and chained; on by default
  enabled: true
  dir: /var/lib/kigumi/audit     # default <dataDir>/audit; a volume of its own
  instance: kigumi-0             # default the host name; one chain per replica
  onFailure: refuse              # refuse (default) or continue when an event cannot be recorded
  segmentSize: 64MB
  maxSize: 20GB                  # none by default
  signingKeyFile: /run/secrets/audit.key   # default one core makes in dir
  checkpoint:
    every: 1000
    interval: 5m
  retentionDays: 400             # delete older files once shipped and signed; unset, keep all
  sourceIp: full                 # full (default), truncated or off
  sensitivePermissions: [core.sessions.manage]   # granted checks recorded too
  sinks:                         # plugins that keep the log elsewhere too; none by default
    - plugin: audit-sink-s3
      maxDelay: 30m              # unset, never
      batchWait: 1m              # default at once

telemetry:
  endpoint: http://otel-collector:4318  # OTLP/HTTP, for logs, metrics and spans that name no endpoint of their own
  log:
    level: info                  # debug, info (default), warn or error; kigumi run --log-level overrides it
    format: json                 # json (default) or text, on stderr
    schema: otel                 # field names: otel (default) or ecs, on stderr
    file:                        # a log file as well as stderr, for Filebeat and logrotate; none by default
      path: /var/log/kigumi/kigumi.log
      format: json               # json (default) or text, whatever format is
      schema: otel               # otel (default) or ecs, whatever schema is
      maxSize: 100MB             # rotate at this size, keeping maxFiles; none by default (logrotate's job)
      maxFiles: 10
    access:                      # a line for each request core takes
      mode: all                  # all (default), errors (400 and up) or off
      file: /var/log/kigumi/access.log # the access lines alone; with the rest of the log by default
    otlp:                        # send the lines to the collector as well; on when set
      enabled: true              # default true
  metrics:                       # who may read /_kigumi/metrics; open to anyone when neither is set
    listen: 127.0.0.1:9100       # an address of its own for the scrape; none by default
    tokenFile: metrics-token     # the bearer token a scraper sends; none by default
    otlp:                        # send the metrics to the collector as well; on when set
      enabled: true              # default true
      interval: 60s              # 10s to 1h; default 60s
  tracing:                       # off unless an endpoint, telemetry.endpoint or OTEL_EXPORTER_OTLP_ENDPOINT is set
    enabled: true                # false keeps it off whatever endpoint is set; default true
    endpoint: http://otel-collector:4318  # OTLP/HTTP; spans go to its /v1/traces
    sampleRatio: 0.2             # share of new traces kept; default 1
    trustIncoming: false         # continue callers' traceparent; default only plugins'
  browser:                       # real user monitoring of the UI's pages; on when set
    enabled: true                # default true
    endpoint: http://otel-collector:4318  # pages' spans and logs; default telemetry.endpoint
    sampleRatio: 0.1             # share of page loads whose spans are sent; default 0.1
    guests: false                # guests' pages too; default false
    rate:                        # each user's sends, on top of server.rateLimit
      perMinute: 60              # default 60
      burst: 30                  # default half of perMinute

plugins:                         # at least one
  - name: catalog                # required, ^[a-z][a-z0-9-]{0,62}$, unique, must equal the manifest's name
    run: ./plugins/catalog       # managed: path to the executable. Exactly one of run / url
    # url: http://catalog:8080   # external: http(s) URL
    # token: ${CATALOG_TOKEN}    # external only, required with url: bearer token core sends to the plugin
    # tokenFile: ./secrets/catalog-token  # external only, in place of token: a file holding it, such as a mounted secret
    trustRoot: true              # required on providers of auth.v1, permission.v1 and catalog.v1, refused on others
    mount: /catalog              # optional, default from the manifest, else "/<name>"
    requires: [permission.v1]    # optional, added to the manifest's requires
    sharedFs: false              # external only: allow a plugin whose manifest says runtime.localFs
    # manifest: ./manifests/catalog.yml  # copy of the plugin's manifest, for validate and schema (external plugins)
    isolation: kit               # kit (default), frame or native: how other pages embed its UI extensions
    nav:                         # optional: change the plugin's entry in the navigation
      label: Catalog             # its name, at most 40 characters
      icon: list                 # one of the shell's icons
      order: 10                  # lower comes first
      # hidden: true             # leave the entry out; its pages stay reachable
      # badge: notifications/unread   # another plugin's badge beside it, or none
    telemetry:                   # this plugin's own telemetry
      log:                       # managed only: this plugin's log level instead of telemetry.log.level
        level: debug
      metrics:                   # when its manifest has telemetry.metrics
        maxSeries: 5000          # more than the default 2000 series each scrape
      tracing:                   # managed only: its own spans, while telemetry.tracing is on
        sampleRatio: 0.1         # of the traces it starts itself; core's choice holds for core's
    env:                         # managed only: the plugin's environment, last over core's OTEL_* settings
      OTEL_EXPORTER_OTLP_HEADERS: ${CATALOG_OTLP_HEADERS}  # a secret from core's environment
    serviceAccount: catalog-bot  # optional: the one service account it may act as when no user is asking
    assumeServiceAccounts: false # optional: also assume service accounts whose entity names it in spec.assumableBy
    exportEvents: false          # optional: hear every event that may leave kigumi, to deliver it outside
    config:                      # optional, validated against the plugin's configSchema
      refresh: 30s
  - name: partners               # a second sign-in plugin, for people outside the main directory
    title: Partner sign-in       # its name for people; tells two of one plugin apart
    run: ./kigumi-plugins/auth-oidc/bin/auth-oidc
    identity:                    # auth plugins only
      prefix: partner            # its users and groups become partner.<name>
    trustRoot: true
  - name: docs
    run: ./kigumi-plugins/docs/bin/docs
    delegation:                  # optional: narrows the manifest's delegation, by capability
      catalog.v1: [catalog.entity.read]  # what it may make the catalog do for a person; the contract's others are withheld

pickers:                         # optional: named pickers pages ask for by role
  user:                          # ^[a-z0-9][a-z0-9-]{0,62}$
    source: catalog/entity       # required: the picker.v1 picker <plugin>/<id>
    params:                      # optional: the picker's own parameters
      kind: [User]               # a string, or a list: any of the values may match
```

| Key | Default | Notes |
|---|---|---|
| `apiVersion` | none (required) | Must be `kigumi/v1`. |
| `timezone` | `UTC` | The [IANA time zone](https://en.wikipedia.org/wiki/List_of_tz_database_time_zones), such as `Europe/Berlin`, for times written as text for people when no person's or group's zone applies: status messages, catalog history, notifications to someone with no zone of their own. Give a zone name, not an offset such as `+01:00`, so daylight saving time follows the zone's rules. It never changes data: API answers, audit events, events and logs stay UTC, and schedules keep their own zone. See [Time zones](time-zones.md). |
| `server.listen` | `:8080` | Must be `host:port`. |
| `server.baseUrl` | `http://localhost:<port of listen>` | The public URL of core, for links and redirects. Given to managed plugins as `KIGUMI_BASE_URL`. Managed plugins reach core through `KIGUMI_CORE`, core's local address (the address its listener bound, a wildcard host mapped to loopback), never through this URL. |
| `server.dataDir` | `data` | Core creates `<dataDir>/<plugin name>/` (mode `0700`) for each managed plugin. |
| `server.contractCheck` | `off` | `warn` checks every answer a plugin gives core against its contracts, logs each violation and counts it in `kigumi_contract_violations_total`; `enforce` also replaces the answer with `502 contract_violation`. Use `enforce` in CI and end-to-end tests, `warn` in staging. |
| `server.rateLimit` | | How often users and browsers may call core: every request core authenticates (plugin pages and APIs, `/_kigumi/me`, the sessions API), not plugins calling core with their tokens or public files. Over a limit core answers `429 rate_limited` with `Retry-After`, logs once when a caller goes over, and counts refusals in `kigumi_rate_limited_total`. Each core process counts on its own. |
| `server.rateLimit.user` | | Each signed-in user on their own, browser sessions together; each credential an auth plugin names apart (`credential` in its answer, such as each API token) on its own, so a busy tool does not lock its owner out. |
| `server.rateLimit.user.perMinute` | `1200` | Requests a minute on average, 0 to 1000000; `0` is no limit. A page load is a few dozen requests. |
| `server.rateLimit.user.burst` | a quarter of `perMinute` | Requests at once, 1 to 100000. |
| `server.rateLimit.anonymous` | | Callers nobody signed in, guests included, by their address (see `server.trustedProxies`): sign-in pages, public API calls such as revoking a leaked API token, and guests. A request that names a proxy (`X-Forwarded-For`) while `trustedProxies` is empty is not limited, since core cannot tell the callers behind the proxy apart and would limit them all as one; core logs a warning once. Guests behind one NAT share a limit: raise it for many guests from one address. |
| `server.rateLimit.anonymous.perMinute` | `300` | As for `user`. |
| `server.rateLimit.anonymous.burst` | a quarter of `perMinute` | As for `user`. |
| `server.rateLimit.webhook` | | Webhooks sent straight to kigumi, such as a git host's to the scm plugin (`scm.v1`), by address, in place of `anonymous`. A host sends many from few addresses, each signed, so they get a limit of their own. A host may not send a webhook again after `429`: raise it rather than lose changes. |
| `server.rateLimit.webhook.perMinute` | `3000` | As for `user`. |
| `server.rateLimit.webhook.burst` | a quarter of `perMinute` | As for `user`. |
| `server.events` | | Core's event hub (`/_kigumi/events`): plugins publish events of the types their manifest declares and plugins and browsers watch them, as Kubernetes' watches go. Core keeps the latest events in a window in its memory, so a watcher that reconnects resumes from the last version it had; one further behind, or after core restarts, relists from the owner. See [Events](plugin-development.md#events). |
| `server.events.retention` | `15m` | How long an event stays in the window, 1m to 24h: how long a watcher may be away and still resume rather than relist. |
| `server.events.maxEvents` | `50000` | The most events the window holds, 1000 to 10000000; with the 16 KiB data cap, mind core's memory. |
| `server.events.publishRate` | | How fast each plugin may publish; over it core answers `429 rate_limited` with `Retry-After` and counts refusals in `kigumi_events_refused_total`. |
| `server.events.publishRate.perMinute` | `60000` | Events a minute on average; `0` is no limit. |
| `server.events.publishRate.burst` | `10000` | Events at once, at least 500 (a whole publish). |
| `server.trustedProxies` | none | Addresses or CIDR ranges (`10.0.0.0/8`, `192.168.1.7`, `fd00::/64`) of the proxies in front of core, such as an ingress or load balancer. A request from one of them comes from the address its `X-Forwarded-For` names, read from the right past every trusted proxy, so a caller cannot choose their address by sending the header. That address is the session's on the devices page, the API token's last use, the anonymous rate limit's, and what plugins get as `X-Forwarded-For`, such as auth-basic to limit failed sign-ins by address. Behind a proxy, set it: otherwise every caller has the proxy's address there. List only proxies that set `X-Forwarded-For` themselves. |
| `server.hideVersion` | `false` | Keeps core's version from users. By default every signed-in user who is not a guest gets it in `/_kigumi/me`, and the UI shows it, so they can say which version they are on when they ask for help; guests and anyone not signed in never do, since a version tells an attacker which known flaws to try. With `true`, `/_kigumi/me` leaves it out, for the UI and the CLI alike. Admins with `core.status.read`, and plugins, still get it in `/_kigumi/status`: the Status page shows it, and `kigumi status` asks there when `/me` has none. `kigumi version` prints the CLI's own. |
| `auth.users` | `auth` | `catalog` takes groups and profile from the catalog `User` entity; boot fails if nothing provides `catalog.v1`. |
| `auth.unknownUsers` | `deny` | With `auth.users: catalog`, what to do with a user who has no `User` entity. `deny` treats them as not signed in. `claims` lets them in as their auth plugin describes them: its name, email and groups, mapped as for `auth.users: auth`. Curated entities still win for the users who have one, so a directory can be kept in the catalog for some people (owners, on-call) while everyone else signs in from the identity provider. |
| `auth.sessions` | | The sign-in sessions core keeps for auth plugins that hand their sign-ins to core (manifest `auth.sessions: core`). Plugins that keep their own sessions are not affected. |
| `auth.sessions.idleTimeout` | `8h` | A session not used for this long ends. A Go duration of at least `1m`, no longer than `maxAge`. |
| `auth.sessions.maxAge` | `168h` | A session ends this long after sign-in, however busy; sooner when the auth plugin says so (`notAfter`). |
| `auth.sessions.maxPerUser` | `20` | A user's oldest sessions end beyond this many (1 to 1000). |
| `auth.sessions.recentSignIn` | `15m` | How long after a user proved who they are their sign-in counts as recent (1m to 24h). Actions that can hurt most when a session is stolen ask for a recent sign-in: making an API token, finding a token's owner by its value, releasing a user name from its identity provider account. Otherwise they answer `403 recent_sign_in_required` and the page sends the user through `/_kigumi/reauth`, where their auth plugin asks them to prove again who they are (manifest `auth.reauth`). The time comes from the auth plugin (`authTime`, OpenID Connect's `auth_time`): a sign-in through the identity provider's own session, without a password, does not make it recent when the provider says so. Plugins get it as the identity's `auth_time` and `recentSignIn`. API tokens never count as a recent sign-in. |
| `auth.credentials` | | Delegated credentials: those an auth plugin marks `delegated`, such as API tokens, which act as a user who signed in earlier. Core gives such a request its owner's groups and profile as it knows them now (with `auth.users: catalog`, from the catalog; otherwise from the owner's latest signed-in request, or their auth plugin's latest answer to `auth.v1 user`), not as they were when the credential was made. |
| `auth.credentials.ownerMaxIdle` | `720h` | A credential stops working (`401 reauthentication_required`) when its owner was neither seen signed in nor confirmed by their auth plugin for this long, so the tokens of someone who left stop without anyone revoking them. A Go duration of at least `1h`, or `0` for never. |
| `auth.credentials.ownerRefresh` | `1h` | When what core knows of the owner is older than this and their auth plugin answers `auth.v1 user` (manifest `auth.lookup`), core asks it who they are now: new groups apply, and a user it no longer knows has their credentials refused. At least `1m`, no longer than `ownerMaxIdle`. |
| `permissions.pluginAccess` | on when a plugin provides `permission.v1` | Core checks `plugin.access` with the `permission.v1` provider before proxying to a plugin and when building the nav. `false` turns it off; `true` without a provider fails boot (and `kigumi validate`). |
| `permissions.required` | `false` | `true` fails boot (and `kigumi validate`) when nothing provides `permission.v1`. |
| `audit` | | Core's [audit trail](audit-events.md): who did what, to which resource, and how it ended. Core writes each event to a log on disk before it answers, chains it to the one before by hash and signs the chain every so often, so `kigumi audit verify` finds an event changed, removed or reordered. |
| `audit.enabled` | `true` | `false` turns the trail off. Leave it on in production. |
| `audit.dir` | `<dataDir>/audit` | Where the log is kept: files of JSON lines in one directory per instance, the signing key and its public keys under `keys/`. Put it on a volume of its own, so a full disk elsewhere does not stop it. |
| `audit.instance` | the host name | This core's name among its replicas: each has its own chain. Two cores must never share one, or a directory. |
| `audit.onFailure` | `refuse` | What an action that must be recorded does when the log cannot take its event, as when its disk is full: `refuse` answers `503 audit_unavailable`, so nothing happens unrecorded; `continue` lets it go on and counts it in `kigumi_audit_refused_total`. |
| `audit.segmentSize` | `64MB` | A new file of the log starts past this size, 1MB to 100GB. |
| `audit.maxSize` | none | The most the log may hold, at least twice `segmentSize`; past it the log takes no events, as `onFailure` says. Set `retentionDays` too, so old files go before it is reached. |
| `audit.retentionDays` | none | Delete the log's oldest files once their events are older than this many days (1 to 36500), every sink has taken them and a checkpoint signs them. Core records each deletion in the log first (`core.audit.prune`), so `kigumi audit verify` can tell it from tampering. Unset, the log keeps everything. Legal holds, placed through core's API, keep what they cover whatever it says. See [Audit log](operations.md#audit-log). |
| `audit.signingKeyFile` | one core makes in `dir` | The Ed25519 key, PKCS #8 PEM, that signs the checkpoints. Mount it from a secret, apart from the log, so whoever can write the log cannot sign it again; keep its public key with whoever checks the log. |
| `audit.checkpoint` | | How often core signs the log. |
| `audit.checkpoint.every` | `1000` | Sign the log after so many events, 1 to 1000000. |
| `audit.checkpoint.interval` | `5m` | Sign the log after so long when events were written, 10s to 24h. Events after the last checkpoint are unsigned. |
| `audit.sourceIp` | `full` | How much of a caller's address events hold: `full`; `truncated`, its /24 (IPv4) or /48 (IPv6), so it names a network rather than a person, where privacy law asks for less; or `off`, no address and no user agent. Core's log lines and access log keep as much. |
| `audit.sinks` | none | Plugins, providers of `audit-sink.v1`, that keep the log somewhere else as well, such as object storage, a syslog server or a SIEM. Core sends each one every event, in order, from the first, and sends nothing to a provider not named here. See [Audit sinks](operations.md#audit-sinks). |
| `audit.sinks[].plugin` | | The plugin, by its name in `plugins`. |
| `audit.sinks[].maxDelay` | none | How long the sink may go without taking an event, `1m` to `24h`. Past it, actions that must be recorded are refused as when the log cannot write (with `onFailure: refuse`). Set it where the copy elsewhere is what your auditors rely on. |
| `audit.sinks[].batchWait` | `0` | How long to wait for more events before sending a smaller batch, up to `15m`: object storage keeps each batch as an object, and fewer, bigger ones cost less. Shorter than `maxDelay`. |
| `audit.sensitivePermissions` | none | Permissions whose granted checks are recorded too, such as `core.sessions.manage`. Every denied check is recorded, the same one once in 5 minutes, so pages asking on every load do not bury the rest. |
| `permissions.delegation` | `all` | What a plugin calling a capability for a person takes of the contract's permissions when neither its manifest's `delegation` nor `plugins[].delegation` names the capability: `all` of them, or none with `declared`. Use `declared` in production, so every plugin, a third party's included, gets only what it declares; core logs at boot (and `kigumi validate` notes) each capability a plugin calls without declaring, and give it `plugins[].delegation` if it needs some. `all` keeps plugins written before `delegation` working. |
| `telemetry` | | What core tells of itself and of its plugins: its log lines (`log`), its metrics (`metrics`) and its spans (`tracing`), each with where it goes. |
| `telemetry.endpoint` | none | The OpenTelemetry collector's OTLP/HTTP base URL, such as `http://otel-collector:4318`, for the logs (`log.otlp`), metrics (`metrics.otlp`) and spans (`tracing`) that name no endpoint of their own. It turns tracing on, unless `telemetry.tracing.enabled` is `false`. Credentials go in `OTEL_EXPORTER_OTLP_HEADERS`, never in the file. |
| `telemetry.log` | | Core's log lines, and the plugins' through it: on stderr always, and to a file and an access log when set. |
| `telemetry.log.level` | `info` | What core logs, and the level managed plugins are given in `KIGUMI_LOG_LEVEL`. `kigumi run --log-level debug` overrides it for one run. |
| `telemetry.log.format` | `json` | How stderr's lines are written: `json`, one JSON object per line, or `text`, easier to read in a terminal. Plugins' lines come out in the same format. |
| `telemetry.log.schema` | `otel` | What stderr's lines' fields are named: `otel`, OpenTelemetry's semantic conventions, or `ecs`, the Elastic Common Schema (`@timestamp`, `telemetry.log.level`, `message`, `trace.id`, `event.duration` and so on, with `ecs.version` and `service.name`). Either goes with either format. See the [log schema](operations.md#log-schema).
| `telemetry.log.file` | | A log file core writes as well as stderr, with every plugin's lines, for an agent such as Filebeat or Splunk's forwarder to read, and logrotate or core to rotate. See [operations](operations.md#logs). |
| `telemetry.log.file.path` | none | The file. Core creates it with mode `0640` if need be; its directory must exist, or core does not start. `kill -HUP <core>` closes and opens it again, as logrotate's `postrotate` does after moving it. Relative to the config file. |
| `telemetry.log.file.format` | `json` | `json` or `text`, whatever `telemetry.log.format` is, so the terminal can have text and the file JSON. |
| `telemetry.log.file.schema` | `otel` | `otel` or `ecs`, whatever `telemetry.log.schema` is: with `ecs` (and `json`), Filebeat and Elasticsearch take the file's lines as they are. |
| `telemetry.log.file.maxSize` | none | Rotates the file when a line would take it past this size, such as `100MB` (`K`, `M` and `G`, with or without `B`, are powers of 1024, as logrotate's), 1MB to 100GB: it becomes `<path>.1`, the older ones move up and the oldest past `maxFiles` is removed. For hosts and containers without logrotate; with logrotate, leave it unset. Rotates `telemetry.log.access.file` too. |
| `telemetry.log.file.maxFiles` | `10` | How many rotated files to keep, 1 to 1000; needs `maxSize`. |
| `telemetry.log.access` | | The access log: a line, `access`, for each request core takes, its own endpoints and those it forwards to plugins: who made it, from where, the method, path (never the query), core's and the plugin's route, the status, size and duration, and the request's id and trace. Its fields are in the [log schema](operations.md#log-schema), with their OpenTelemetry and ECS names; the client's address follows `server.trustedProxies`. It names people and addresses: keep it as your retention rules for personal data say. Health checks, metrics scrapes and plugins' own calls that succeed are logged at debug. |
| `telemetry.log.access.mode` | `all` | `all`, `errors` (answers of 400 and up) or `off`. |
| `telemetry.log.access.file` | none | A file of the access lines alone, as nginx's `access.log`, formatted and rotated as `telemetry.log.file` says; otherwise they go with the rest of the log, to stderr and `telemetry.log.file.path`. Relative to the config file. |
| `telemetry.log.otlp` | off | Sends the lines, plugins' and the access lines included, to the collector over OTLP/HTTP as well as to stderr and the files; on when set. A plugin's own lines go as its service (`service.name: <plugin>`), as its spans do; `trace_id` and `span_id` become the record's trace context. Lines wait in a queue of 2048, the oldest dropped when it is full; a collector that is down never holds core up, and the files stay the durable record ([operations](operations.md#sending-logs-and-metrics-over-otlp)). Core does not start when no endpoint is set anywhere. |
| `telemetry.log.otlp.enabled` | `true` | `false` stops sending them, leaving the rest as it is. |
| `telemetry.log.otlp.endpoint` | `telemetry.endpoint` | The collector's OTLP/HTTP base URL; the lines go to its `/v1/logs`. Unset with no `telemetry.endpoint`, `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT` or `OTEL_EXPORTER_OTLP_ENDPOINT`. |
| `telemetry.metrics` | | Who may read core's Prometheus metrics (see [operations](operations.md#metrics)), which name every plugin, event type and route and how busy each is. With neither key set they are at `/_kigumi/metrics` for anyone who reaches core, and core warns when it starts: set one in production. |
| `telemetry.metrics.listen` | none | A `host:port` of its own serving the metrics at `/metrics` and `/_kigumi/metrics`, and nothing else, such as one only the scraper reaches. Core's own listener then answers `404` for them. It must differ from `server.listen`. |
| `telemetry.metrics.tokenFile` | none | A file holding the bearer token (at least 16 characters; surrounding whitespace is trimmed) a scraper must send as `Authorization: Bearer <token>`, on whichever listener serves the metrics; `401` otherwise. Core reads it when it starts. Prometheus sends it with `authorization: {credentials_file: ...}`. |
| `telemetry.metrics.otlp` | off | Sends the metrics, plugins' included, to the collector over OTLP/HTTP every `interval`, as well as serving them to scrapers; on when set. A send reads the plugins as a scrape does, and shares the read with scrapes at the same time. Core does not start when no endpoint is set anywhere. |
| `telemetry.metrics.otlp.enabled` | `true` | `false` stops sending them, leaving the scrape as it is. |
| `telemetry.metrics.otlp.endpoint` | `telemetry.endpoint` | The collector's OTLP/HTTP base URL; the metrics go to its `/v1/metrics`. Unset with no `telemetry.endpoint`, `OTEL_EXPORTER_OTLP_METRICS_ENDPOINT` or `OTEL_EXPORTER_OTLP_ENDPOINT`. |
| `telemetry.metrics.otlp.interval` | `60s` | How often they are sent, `10s` to `1h`. |
| `telemetry.tracing` | | OpenTelemetry tracing: a span for each request core serves and each call it makes to a plugin, with the W3C `traceparent` passed on to the plugin. Off by default. |
| `telemetry.tracing.enabled` | `true` | `false` keeps tracing off whatever endpoint is set, as when `telemetry.endpoint` is there for logs or metrics alone. |
| `telemetry.tracing.endpoint` | `telemetry.endpoint` | The OpenTelemetry collector's OTLP/HTTP base URL; core sends its spans to `<endpoint>/v1/traces`. Tracing is on when this, `telemetry.endpoint` or `OTEL_EXPORTER_OTLP_ENDPOINT` (or `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`) is set, and off with `OTEL_SDK_DISABLED=true`. The other `OTEL_EXPORTER_OTLP_*` variables apply, such as `OTEL_EXPORTER_OTLP_HEADERS` for the collector's credentials, which do not belong in this file, and `OTEL_SERVICE_NAME` and `OTEL_RESOURCE_ATTRIBUTES` name the service (default `kigumi`). See [operations.md](operations.md#tracing). |
| `telemetry.tracing.sampleRatio` | `1` | The share of new traces kept, `0` to `1`. A trace a plugin started keeps that plugin's choice. |
| `telemetry.tracing.trustIncoming` | `false` | `true` continues the trace a caller sends (`traceparent`), as behind a gateway that traces. By default only plugins' traces are continued; a browser's or any other caller's request starts a new trace linked to theirs, so callers cannot choose core's trace ids or which traces are kept. With `telemetry.browser` on, a same-origin request from one of the UI's pages continues the page's trace too ([browser telemetry](operations.md#browser-telemetry)). |
| `telemetry.browser` | | Real user monitoring ([browser telemetry](operations.md#browser-telemetry)): the UI's pages send their web vitals, script errors and, for a share of page loads, spans to core at `/_kigumi/telemetry/browser/v1/traces` and `/_kigumi/telemetry/browser/v1/logs`. Core counts them as `kigumi_browser_*` metrics and sends them on to the collector, with query strings and fragments cut from URLs, no user named, and the plugin whose page it was. Browsers that send Global Privacy Control send nothing. Off by default; on when set. |
| `telemetry.browser.enabled` | `true` | `false` turns it off, leaving the rest as it is. |
| `telemetry.browser.endpoint` | `telemetry.endpoint` | The OpenTelemetry collector's OTLP/HTTP base URL: pages' spans go to `<endpoint>/v1/traces`, their errors and web vitals to `<endpoint>/v1/logs`, with the headers in `OTEL_EXPORTER_OTLP_HEADERS`. Else `OTEL_EXPORTER_OTLP_ENDPOINT`; with none, core counts them and sends nothing on. |
| `telemetry.browser.sampleRatio` | `0.1` | The share of page loads, `0` to `1`, whose spans are sent and whose calls continue in core's trace. Web vitals and errors are sent for every page, so the metrics are whole. |
| `telemetry.browser.guests` | `false` | `true` lets guests' pages send them too; otherwise only signed-in users' pages do, and others get 401. |
| `telemetry.browser.rate` | | How often each user's pages may send, on top of `server.rateLimit`; over it they get 429. |
| `telemetry.browser.rate.perMinute` | `60` | Sends a minute on average, 0 to 1000000; `0` is no limit. A page sends a few. |
| `telemetry.browser.rate.burst` | half of `perMinute` | Sends at once, 1 to 100000. |
| `plugins[].name` | required | Also the default mount (`/<name>`). |
| `plugins[].title` | its nav label, else the manifest's `title` | Its name for people wherever core names it: in a capability's providers (`/_kigumi/providers/<capability>`), which pages use to name the plugin that answered, such as the workflow engine a workflow runs on or the source of a calendar layer, and in the API docs. At most 60 characters. Set it to tell two of one plugin apart, such as `Dagu (prod)` and `Dagu (staging)`. It does not change the nav label, which `nav.label` does. |
| `plugins[].run` / `url` | exactly one | `run` starts a managed child, which runs as core's user and can read every other plugin's files: only for plugins you trust as much as core. `url` registers an external plugin, which the platform runs and isolates, as any plugin you do not ([operations.md](operations.md#trusting-plugins)). |
| `plugins[].token` | none | Required with `url`, not allowed with `run`. Managed plugins get a random token per run. |
| `plugins[].tokenFile` | none | External only, in place of `token`: a file holding the bearer token core sends to the plugin, such as a mounted Kubernetes secret, relative to this file. Core reads it when it starts (surrounding whitespace trimmed; empty is an error), so the token never sits in kigumi.yml or core's environment. |
| `plugins[].mount` | manifest `mount`, else `/<name>` | Must start with `/`, must not end with `/`, must not be `/`, and must not be on or under `/api`, `/_kigumi` or `/_cap` (a mount under `/_cap` would put the plugin's API on `/api/_cap/*`, which is the browser capability route). Mounts must be unique. |
| `plugins[].requires` | none | Extra capabilities, added to the manifest's. Each must look like `name.v1`. |
| `plugins[].manifest` | the `plugin.yml` next to a managed plugin's binary | Path of a copy of the plugin's manifest, what it prints with `--manifest`, relative to this file. `kigumi validate` and `kigumi schema` read it to check the plugin's `config`, its mount and dependencies, so set it for external plugins (`url`), keeping the file with the config and updating it with each release of the plugin. At boot core compares the running plugin's manifest with it and logs a warning when the version, capabilities or `configSchema` differ: the copy is out of date. A missing file is an error for `validate`. |
| `plugins[].sharedFs` | `false` | External plugins whose manifest sets `runtime.localFs: true` are refused unless this is `true`. |
| `plugins[].isolation` | `kit` | How other plugins' pages embed this plugin's UI extensions (catalog entity tabs and cards). `kit` and `frame` run them sandboxed, able to call only the plugin's own API: `kit` has the page draw them with its UI kit, as part of itself, `frame` shows them in a frame of their own (and is used for extensions not made of the kit). `native` puts them in the page with the user's whole session; use it only for plugins you trust as much as core. |
| `plugins[].nav` | the manifest's `ui.nav` | Changes the plugin's entry in the navigation (`/_kigumi/nav`), so the operator decides what the sidebar shows and in which order. Each of `label` (at most 40 characters), `icon` (a name of the shell's icons) and `order` (lower first; ties by label) replaces the manifest's; `hidden: true` leaves the entry out, though its pages stay reachable, and cannot be set with the others. A plugin with pages but no entry of its own gets one with `label`; `nav` on a plugin without pages fails boot. The label also names the plugin in the API docs. `badge` is the [badge](plugin-development.md#badges) beside the entry in place of the plugin's own (`ui.nav.badge`): `plugin/id` of a global badge any configured plugin declares, so the sidebar can show what another plugin counts, such as unread notifications beside Home, or `none`; a badge no configured plugin declares, or one about an entity, fails boot. |
| `plugins[].serviceAccount` | none: the plugin acts as itself, `plugin:default/<name>` | The one service account the plugin acts as, by name (`deploy-bot`) or ref (`serviceaccount:default/deploy-bot`), as a Kubernetes pod runs as its `serviceAccountName`. Core makes the plugin's capability calls made for no user as the account, and the plugin may also get the account's identity itself (`POST /_kigumi/service-identities`, its own bearer token); it may get no other account's. Without one, those calls are made as the plugin, `plugin:default/<name>`, which policies grant to as to an account; a plugin that provides `auth.v1`, `permission.v1` or `catalog.v1` calls as itself without either (the trust root). What the account may do is what its policies grant, as for any caller; its ServiceAccount entity and owner must exist, as for any service account. Bind each plugin its own account, owned by the team that runs the plugin, and grant it only what the plugin needs. The account's calls show it as the caller in the plugins' and core's logs. |
| `plugins[].assumeServiceAccounts` | `false` | Let the plugin also assume service accounts for work a team runs as an account of its own, such as the workflows plugin starting a Workflow trigger's runs as the account the trigger names. It may assume only an account whose ServiceAccount entity names it in `spec.assumableBy`: the operator says yes here, the account's owner team there, and it takes both. It says what each identity is for (`POST /_kigumi/service-identities` with `sub` and `for`), and the audit log keeps it (`core.serviceaccount.assume`). Taking the plugin out of an account's `assumableBy` holds within 30 seconds. Turn it on only for plugins that need it. |
| `plugins[].exportEvents` | `false` | Let the plugin hear every event of a type that may leave kigumi (an event type's `export`), with its data, to deliver it to tools outside, such as notify-webhook to the webhooks teams subscribe. The plugin still delivers each event only to whoever holds the type's permission on its entities. Without it, no event leaves kigumi through the plugin. Turn it on only for the plugin that delivers events. |
| `plugins[].trustRoot` | `false` | Confirms the plugin is in the trust root: it provides `auth.v1`, `permission.v1` or `catalog.v1`, which policies rest on, so its calls are plain system calls no policy scopes (it is shown as `trustRoot` on the status page). Required on every such plugin, and refused on any other: core will not start, and `kigumi validate` fails, so installing or upgrading a plugin into the trust root always takes the operator saying so. Run only plugins you trust as much as core there. |
| `plugins[].delegation` | the manifest's | Narrows what the plugin may make a capability's provider do for a person, by capability: `{catalog.v1: [catalog.entity.read]}`. The values are that contract's permissions (`x-kigumi-permissions`); a permission held grants those it implies. Core withholds the contract's other permissions on the identity it hands the provider when the plugin calls it for someone (the token's `withheld`), and every check of one is denied with reason `withheld` (`kigumi_permission_withheld_total`), whatever the person may do: a compromised plugin cannot use a person's session for more than it declared. It only narrows the manifest's `delegation` (more is a boot error); a capability neither names keeps all its permissions, or none with `permissions.delegation: declared`. The status page shows what each plugin does not take. |
| `plugins[].identity` | none | Auth plugins only. `prefix` (lowercase letters, digits and `-`, at most 16 characters, no dots) is put before every user and group name the plugin hands over, as `<prefix>.<name>`: with `prefix: partner`, the plugin's `carol` is `user:default/partner.carol` and its group `dev` is `group:default/partner.dev`. Use it when a sign-in plugin's users are not the main directory's, such as partners signing in with Google: they can then never be taken for a user or group of the main directory, nor of another prefixed plugin, whatever the plugin sends. The main directory's plugins keep no prefix; one that hands over a name starting with any configured prefix and a dot is refused. Two plugins with the same prefix, or both with none, share their users: the same name is the same person, so give them the same prefix only when both sign in people of one directory, by a name the directory sets and never reuses (not `preferred_username`). Users are always in the `default` namespace: core refuses users and groups in any other from any auth plugin. A prefixed plugin cannot hand over delegated credentials (API tokens). Changing a prefix renames that plugin's users: their sessions, tokens and catalog entries no longer match. |
| `plugins[].telemetry` | | The plugin's own telemetry: `log`, `metrics` and `tracing`, below. |
| `plugins[].telemetry.log` | `telemetry.log.level` | `level` sets one managed plugin's level, to debug it alone. Not allowed with `url`: an external plugin's logging is its own. |
| `plugins[].telemetry.metrics` | read, 2000 series | For a plugin whose manifest has `telemetry.metrics`, managed or external. `enabled: false` stops core reading its metrics, as for one whose series grow without bound, or one Prometheus scrapes itself. `maxSeries` (1 to 100000) is the most series core takes from it each scrape; the rest are dropped and counted in `kigumi_plugin_scrape_dropped_total{reason="limit"}`. |
| `plugins[].telemetry.tracing` | on, `telemetry.tracing.sampleRatio` | While `telemetry.tracing` is on, core gives a managed plugin the `OTEL_*` settings that send its own spans to the same collector ([plugins' own spans](operations.md#plugins-own-spans)). `enabled: false` gives it none. `sampleRatio` (0 to 1) is the share kept of the traces the plugin starts itself, such as its background work; a trace core started keeps core's choice. Not allowed with `url`: an external plugin's tracing is set where it runs. |
| `plugins[].env` | none | Environment variables for a managed plugin, as `NAME: value`. Names are `[A-Z_][A-Z0-9_]*`; `KIGUMI_*` are core's and refused. They go over the `OTEL_*` settings core gives the plugin while `telemetry.tracing` is on ([plugins' own spans](operations.md#plugins-own-spans)), such as `OTEL_EXPORTER_OTLP_HEADERS` for a collector that wants credentials, which core keeps to itself. A plugin otherwise gets only `PATH`, `HOME`, `USER`, `LANG`, `TZ`, `TMPDIR`, `SSL_CERT_FILE`, `SSL_CERT_DIR` and `LC_*` of core's environment, so put secrets here as `${NAME}`, read from core's, not in the file. Core never logs the values. Not allowed with `url`: an external plugin's environment is set where it runs. |
| `pickers` | `user`, `group` and `serviceaccount`, see below | Named pickers: a page asks for one by name (`<kigumi-picker name="user">`, a workflow parameter's picker) instead of naming the plugin that answers, so the operator decides where users, groups or repositories are looked up. |
| `pickers.<name>.source` | required | The picker.v1 picker `<plugin>/<id>`. The plugin must be configured, and must provide `picker.v1` (checked against its manifest when core starts). |
| `pickers.<name>.params` | none | The parameters the picker is called with, as its listing declares them. Each is a string, or a list of strings any of which may match; core sends a list comma-separated (`kind=User,Group`), so a list item cannot contain a comma, and a string with commas is several values. `q` and `limit` are the page's. The page adds no parameters of its own to a named picker: the operator may point it at another plugin, whose parameters differ. |
| `plugins[].config` | `{}` | Checked against the manifest's JSON Schema, with the schema's defaults applied, before it is pushed. A plugin only ever receives its own section. |

Users see and end their own sessions at `GET /_kigumi/sessions` and `DELETE /_kigumi/sessions/<id>` (the `ui.v1` shell's **Settings** links them, at `<shell mount>/sessions`); `DELETE /_kigumi/sessions?user=<ref>` ends all of a user's sessions. Seeing and ending other users' sessions needs the `core.sessions.manage` permission from the `permission.v1` provider; without one, nobody has it. Each session's auth plugin hears of an ended session as of a sign-out.

## Setting keys from the environment

Every key of `kigumi.yml` can be set by an environment variable, as in a container or a Helm chart:

```sh
KIGUMI__SERVER__BASE_URL=https://idp.example.com
KIGUMI__TIMEZONE=Asia/Tokyo
KIGUMI__TELEMETRY__TRACING__ENABLED=true
KIGUMI__PLUGINS__CATALOG__CONFIG__PAGE_SIZE=50
KIGUMI__PLUGINS__AUTH_OIDC__CONFIG__CLIENT_SECRET_FILE=/run/secrets/oidc-client-secret
```

How a name is made:

- It starts with `KIGUMI__`, and each level is separated by two underscores. Core's single-underscore variables, such as `KIGUMI_SERVER` or the `KIGUMI_*` ones it gives plugins, are never config.
- A key is matched without case or underscores: `BASE_URL` and `BASEURL` both set `baseUrl`.
- A plugin is named, not numbered: `KIGUMI__PLUGINS__CATALOG_SOURCE_GIT__...` sets the plugin `catalog-source-git`, wherever it is in the list. A name no plugin has adds one, so a plugin can be configured with variables alone (it still needs `run` or `url`).
- A new key in a map is written camelCase (`PAGE_SIZE` becomes `pageSize`), except keys of `plugins[].env`, which are taken as they are, `pickers` and plugin names (`MY_PICKER` becomes `my-picker`), and capabilities in `plugins[].delegation` (`CATALOG_SOURCE_V1` becomes `catalog-source.v1`). A key the file already has is matched as above, whatever its spelling.

What a value is:

- Text is taken as it is. `${NAME}` in a variable's value is not filled in.
- `true` or `false` for a boolean, a number for a number.
- A list or an object is written as JSON: `KIGUMI__SERVER__TRUSTED_PROXIES='["10.0.0.0/8"]'`. Lists are set whole; a variable cannot set one item.
- In a plugin's `config`, a value is read as it would be in the file: `50` is a number, `true` a boolean, `{...}` and `[...]` JSON, anything else text.
- A name ending in `_FILE` reads the value from the file it names, as with Docker and Kubernetes secrets: `KIGUMI__SERVER__BASE_URL_FILE=/run/secrets/base-url`. One line ending is dropped, and the file may be at most 1 MiB. A relative path resolves against the working directory. A key whose own name ends in `File`, such as `plugins[].tokenFile`, is that key: `KIGUMI__PLUGINS__SCAFFOLDER__TOKEN_FILE` sets `tokenFile`.

Which wins:

- A variable wins over the file, and the defaults fill what neither sets.
- An object set as JSON is refined by deeper variables, whatever order the environment lists them in: `KIGUMI__SERVER='{"listen": ":9000"}'` with `KIGUMI__SERVER__BASE_URL=...` sets both.
- Two variables for the same key, such as `KIGUMI__SERVER__BASEURL` and `KIGUMI__SERVER__BASE_URL`, are an error.

Mistakes fail the start, as they do in the file. An error names the variable:

```
KIGUMI__SERVER__RATE_LIMIT__USER__PER_MINUTE: server.rateLimit.user.perMinute: must be a whole number, got "many"
KIGUMI__SERVER__NOPE: server has no setting NOPE
```

With no config file and `KIGUMI__` variables set, the variables alone are the config, and `apiVersion` is `kigumi/v1`. This applies to the file `-c` names too, so a container needs no file. If that config has errors, the error also says the file was missing, so a file mounted in the wrong place is noticed. Core logs the names of the variables that set keys when it starts, never their values.

The audit trail's `core.config.load` event counts a key a variable set as part of its section. A change of which variables are set shows there, but a change of a value alone does not. Keys whose values the event records, such as `auth.sessions.maxAge`, show their changes in the event's `changes` either way.

`kigumi config show` prints the config core runs with: the file, the variables over it and the defaults. `--origin` comments each value with where it came from:

```console
$ kigumi config show --origin
server:
    listen: :8080 # default
    baseUrl: https://idp.example.com # KIGUMI__SERVER__BASE_URL
plugins:
    - name: catalog # line 12
      config:
        pageSize: 50 # KIGUMI__PLUGINS__CATALOG__CONFIG__PAGE_SIZE
        clientSecret: <redacted> # line 15 ${CLIENT_SECRET}
```

It redacts these values:

- keys named like secrets, such as `token`, `clientSecret`, `password`, `apiKey` or `headers`, anywhere, plugins' `config` too;
- every value of `plugins[].env`;
- values read from a `_FILE` variable's file.

## Checking a config

- `kigumi validate -c kigumi.yml` checks everything core checks at boot without starting anything: the keys below, each plugin's `config` against its `configSchema`, mounts, named pickers and dependencies. It reads each plugin's manifest: `plugins[].manifest`, else the `plugin.yml` next to a managed plugin's binary (the plugins' `make build` writes it). A plugin without either is noted and its part left unchecked; with `--strict` it is an error, so in CI run `kigumi validate --strict` before every deploy and give every external plugin a `manifest`.
- `kigumi schema -c kigumi.yml > kigumi.schema.json` writes a JSON Schema of the file, every key described, with each plugin's `configSchema` under its `config` (from the same manifests; it needs none of the `${VAR}`s set). Point an editor at it for completion, descriptions on hover and errors as you type; with the YAML extension of VS Code or JetBrains, start `kigumi.yml` with:

  ```yaml
  # yaml-language-server: $schema=./kigumi.schema.json
  ```

  Generate it again when plugins change. Any string with fixed values or a pattern may also be a `${VAR}` reference, as core expands those first. The schema checks shape only; `validate` also checks what a schema cannot, such as unique names and mounts.

## Signing the command line in

The commands that call a running kigumi call the one `--server` names, else `KIGUMI_SERVER`, else the last login's (`kigumi catalog validate` and `kigumi catalog schema` only with `--server`, as they work offline). They send the API token in `KIGUMI_API_TOKEN` when it is set, else in the file `KIGUMI_API_TOKEN_FILE` names, else the one `kigumi auth login` stored for exactly that kigumi; a stored token is never sent to another kigumi. `kigumi auth login` needs a plugin providing `cli-login.v1`, usually the one that keeps API tokens: the person approves the request in their browser, where their identity provider's sign-in and policies apply, and the token is an ordinary API token of theirs, listed and revocable with the others. Without such a plugin, make a token in the web UI and export it as `KIGUMI_API_TOKEN`.

- `kigumi auth login [--server URL] [--device] [--scope S]... [--full-access] [--days N]` opens the browser here and takes the answer on a loopback address. With `--device`, or by itself over SSH (`SSH_CONNECTION` or `SSH_TTY` set) or on Linux and BSD without a display (`DISPLAY` and `WAYLAND_DISPLAY` unset, outside WSL), it shows a code to enter at an address opened on any device. The token may only read (`*:read`) unless asked for more: `--scope` is repeatable and takes scopes as API tokens have them, `<plugin>:read` or `<plugin>:write`, where the plugin may also be `core` (core's own API) or `*` (every plugin), such as `catalog:write`, `core:read` or `*:read`; `--full-access` asks for a token without scopes, which may do everything the user can, in every plugin. `--days` asks for a lifetime; the server refuses more than it allows, and auth login prints its reason. On the approval page the person may approve less than asked, never more (fewer scopes, write as read, a permission list, a shorter life): auth login prints what was approved, says where it is less, and keeps that. Plain `http` is refused except to this machine (`localhost`, `127.0.0.0/8`, `::1`).
- `kigumi auth status [--server URL] [--json]` shows the stored login (by default the last one's): the token's name, scopes, permissions, expiry and who the server says it acts as, and exits 1 when the token no longer works.
- A command that uses a stored token (not `KIGUMI_API_TOKEN`) ending within 7 days warns on stderr, `warning: your kigumi sign-in for <url> expires in 3 days (<date>); run kigumi auth login --server <url> to renew`, and goes on. It never sends a token that has ended: it says so and stops. `kigumi auth status` shows the same.
- `kigumi auth logout [--server URL] [--local]` ends the stored token at the server and forgets it. When the server cannot end it, the login is kept; `--local` forgets it here only.
- `kigumi auth exchange --service-account REF (--token-file F | --token-env NAME | --github-actions --audience AUD) [--server URL] [--lifetime D] [--scope S]... [--permission P]... [--github-env] [--json]` is for CI jobs: it exchanges a token the job's platform signed, such as a GitHub Actions ID token, for a short-lived token of the service account (`token-exchange.v1`, when the platform is accepted and a rule in the account's `spec.federation` accepts the token), and prints it alone, for `export KIGUMI_API_TOKEN=$(...)`. `--github-env` writes `KIGUMI_API_TOKEN` and `KIGUMI_SERVER` to `$GITHUB_ENV` for the job's later steps and masks the token in the job's log instead. It stores nothing. It sends tokens only over https (plain http to this machine alone), GitHub's ID token request too, and refuses a token the server answers that is not printable without spaces, so a server gone wrong cannot set other variables for the job's later steps.
- Logins are kept in `credentials.json` under `KIGUMI_CONFIG_DIR`, else the user's configuration directory's `kigumi` (`~/.config/kigumi` on Linux, `~/Library/Application Support/kigumi` on macOS, `%AppData%\kigumi` on Windows). The directory is made with mode `0700` and the file written with `0600`; like ssh with a private key, kigumi refuses a file that others may read or write, saying how to fix it.

## How core behaves

- Named pickers: unless `pickers` sets them, `user`, `group` and `serviceaccount` are `<p>/entity` with `kind: User`, `kind: Group` and `kind: ServiceAccount`, where `<p>` is the `catalog.v1` provider, when it also provides `picker.v1`. `GET /_kigumi/pickers` lists them for pages, leaving out those whose plugin the caller may not access (with the plugin access check on). A plugin that declares `picker.v1` may list them too, with its token and the user's forwarded `X-Kigumi-Identity`, as an engine does to check a Workflow's `picker` fields. Once a source's plugin answers, core checks each named picker against the plugin's listing (`GET /_kigumi/cap/picker.v1/pickers`): an unknown picker id, a parameter the picker does not declare, or several values for one it does not declare `multiple` is logged as a warning and the name is left out, never the other names. Listings are cached for a minute.

- Every `${NAME}` in a string value of the file is replaced from core's environment. ([`KIGUMI__` variables](#setting-keys-from-the-environment) set keys of any type.) An unset variable is a config error. The result is always a string, so `${VAR}` works in string fields only: in a boolean or number field (`permissions.pluginAccess`, a numeric `config` value) it is a type error.
- Core does not hot-reload the file. Restart to apply changes.
- Groups from the identity provider: an auth plugin may hand over the provider's own group ids (auth.v1 `idpGroups`), such as Entra object ids or Okta group names. Each becomes a kigumi group only through a catalog `Group` entity that lists it in the annotation `kigumi/idp-group.<plugin>`, where `<plugin>` is the auth plugin's name in `kigumi.yml`: a comma-separated list of ids. The ids no Group lists are dropped, so the catalog decides which of the provider's groups mean anything here, and one auth plugin's ids never map to groups meant for another's. A Group may map several ids, and an id may map to several Groups. Core reads the map from the catalog once a minute per auth plugin. Until the catalog has read every source (such as while a git source still clones after a restart), an id it does not map may yet be mapped by a source it has not read, and the groups a sign-in gets stay with its session: so when the catalog cannot be asked or answers incompletely, core keeps the last complete map, and before it has one it refuses a sign-in with ids as unavailable (`503`), asking again every few seconds, rather than letting the user in without their groups. Without a catalog plugin the ids map to nothing. The mapped groups count with `auth.users: auth` and for users let in by `auth.unknownUsers: claims`; a user with a `User` entity gets the entity's groups. Who may edit Group entities may grant these groups: keep the catalog source as protected as your permission policies. Renaming an auth plugin breaks its mappings.

  ```yaml
  kind: Group
  metadata:
    name: platform
    annotations:
      kigumi/idp-group.auth-oidc: 3f2b9c1e-7d4a-4a52-9b1e-0c8d5e6f7a81
  ```
- `auth.users: catalog` looks up the `User` entity for the authenticated `sub` through `catalog.v1`. Groups come from its `memberOf` relations, `name` and `email` from `spec.profile`, and the auth plugin's own groups are ignored. A user without an entity is treated as not logged in (and no further auth plugin is asked), unless `auth.unknownUsers: claims`. An entity annotated `kigumi/managed-by: signin`, which a catalog source such as `catalog-source-signins` made only because the user signed in, counts as none: it never lets in a user `deny` would keep out, nor keeps one in once their own entity is gone. Catalog lookups are cached for 30 seconds per user.
- With the plugin access check on: a denied plugin answers `403 forbidden` (JSON for `/api/*`, a small HTML page for UI paths) and is left out of `/_kigumi/nav` and `/` (the plugin list `/` shows when no `ui.v1` shell is installed; with a shell, `/` redirects to it), which then also require an identity (anonymous `/_kigumi/nav` gets `401`). If the provider cannot answer, requests get `503 permission_unavailable` (never allowed). The auth plugins' mounts, `/_kigumi/*` and browser capability calls (`/api/_cap/*`) are not checked, except calls to a provider of a many-provider capability (`/api/_cap/picker.v1@<plugin>/...`), which need access to that plugin. Answers are cached for 10 seconds per user and plugin, so a policy change applies up to 10 seconds after the provider has reloaded it (the provider's own reload delay comes first).
- Authentication routing: for each request core asks the auth plugins whose session cookies (manifest `auth.cookies`) the request carries; if none of them recognises the caller and the request has an `Authorization` header, every other auth plugin; then the plugins marked `auth.anonymous`. Each group goes in `kigumi.yml` order and the first answer that is not `null` wins. A request with an `Authorization` header is never let in as a guest: credentials nobody accepts, such as an expired API token, get `401`. A failing plugin that is asked fails the request with `503 auth_unavailable`.
- A request nobody recognises gets `302` to the login page for UI paths, `401 unauthenticated` for `/api/*`. The login page is the `ui.v1` shell's chooser (`<shell mount>/login`) when there are two or more auth plugins with a `ui.entry` and a shell is installed, otherwise the first auth plugin's `<mount><ui.entry>`; `next=<path>` is appended. With no login page at all it is `401`. Every auth plugin's mount and the chooser stay reachable without a login.
- An auth plugin answering `{"guest": true}` (like `auth-guest`) logs the request in as `user:default/guest` in `group:default/guest` with the claim `guest: true`. A guest is logged in: no redirect, and plugins decide what a guest may do.
- An auth plugin's session cookies reach only that plugin: core strips every cookie an auth plugin declares from requests to all other plugins.
- One sign-in per browser: when an auth plugin sets its session cookie, core expires the other auth plugins' cookies (signing in with a password ends a guest session); a `POST` to any auth plugin's `ui.logout` expires all of them.
- Request paths containing `.`, `..` or empty segments get `400 bad_path` before routing.
- With `server.contractCheck` on, every answer a plugin gives core, to core's own calls and to proxied requests alike, is checked: the plugin protocol (`spec/plugin`), the contracts of the capabilities it provides (`spec/capabilities`) and its own API under `/api<mount>`, against the document its manifest names in `api.openapi` (fetched from the plugin once per version). A plugin without one may answer only `404` or `405` there. Pages and static files are not checked, nor JSON answers over 4 MiB or compressed ones. A violation is logged with the plugin, the document and what is wrong, never sent to the browser.
