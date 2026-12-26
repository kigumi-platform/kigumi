# Server options

The `server` section, and the two keys above it. Values shown are the defaults, except `baseUrl` and `trustedProxies`.

```yaml
apiVersion: kigumi/v1
timezone: UTC

server:
  listen: :8080
  baseUrl: https://idp.example.com
  dataDir: data
  trustedProxies: [10.0.0.0/8]
  hideVersion: false
  contractCheck: off
  rateLimit:
    user: {perMinute: 1200, burst: 300}
    anonymous: {perMinute: 300, burst: 75}
    webhook: {perMinute: 3000, burst: 750}
  events:
    retention: 15m
    maxEvents: 50000
    publishRate:
      perMinute: 60000
      burst: 10000
```

| Key | Default | Meaning |
|---|---|---|
| `apiVersion` | required | Always `kigumi/v1`. |
| `timezone` | `UTC` | The [zone](#time-zone) for times in text people read, such as `Europe/Berlin`. |
| `server.listen` | `:8080` | `host:port` to serve on. |
| `server.baseUrl` | `http://localhost:<port>` | The address people open, for links and redirects. Plugins that core runs get it as `KIGUMI_BASE_URL`. |
| `server.dataDir` | `data` | Parent of each managed plugin's data folder, `<dataDir>/<plugin>/`. Core creates them with mode `0700`. |
| `server.trustedProxies` | none | Addresses or ranges of the [proxies in front of core](#behind-a-proxy). |
| `server.hideVersion` | `false` | `true` [hides core's version](#hiding-the-version) from users. |
| `server.contractCheck` | `off` | `warn` or `enforce` [checks plugins' answers](#checking-plugins-answers). |
| `server.rateLimit` | | [How often callers may call](#rate-limits). |
| `server.events` | | [The event hub](#events). |

Plugins that core runs don't call core through `baseUrl`. They get core's local address in `KIGUMI_CORE`: the address it listens on, or loopback when it listens on every interface.

Core answers `400 bad_path` for a request path with `.`, `..` or an empty part in it.

## Time zone

`timezone` is for text that core or a plugin writes for people when no person's or group's zone applies. Examples are status messages, catalog history, and notifications to someone without a zone of their own.

Give a [zone name](https://en.wikipedia.org/wiki/List_of_tz_database_time_zones), not an offset such as `+01:00`, so that daylight saving time works. It never changes data: API answers, audit events, events and logs stay in UTC, and schedules keep their own zone. See [Time zones](../time-zones.md).

## Behind a proxy

If an ingress, load balancer or other proxy is in front of core, list it:

```yaml
server:
  trustedProxies: [10.0.0.0/8, 192.168.1.7, "fd00::/64"]
```

Core then takes a caller's address from the proxy's `X-Forwarded-For` header. Without this, every caller seems to come from the proxy.

The address is used for:

- the session on the devices page and the last use of an API token;
- the rate limit for callers nobody signed in;
- the `X-Forwarded-For` that plugins get. For example, auth-basic uses it to limit failed sign-ins by address.

List only proxies that set `X-Forwarded-For` themselves. Core reads the header from the right, past every trusted proxy, so callers can't choose their own address.

## Rate limits

Core limits how often users and browsers may call it. Over a limit, it answers `429 rate_limited` with `Retry-After`.

| Key | Default | Meaning |
|---|---|---|
| `server.rateLimit.user` | | Each signed-in user, all browser sessions together. Each API token counts on its own. |
| `server.rateLimit.user.perMinute` | `1200` | Requests a minute on average. A page load is a few dozen. |
| `server.rateLimit.user.burst` | a quarter of `perMinute` | Requests at once. |
| `server.rateLimit.anonymous` | | Callers nobody signed in, and guests, by address. |
| `server.rateLimit.anonymous.perMinute` | `300` | As for `user`. |
| `server.rateLimit.anonymous.burst` | a quarter of `perMinute` | As for `user`. |
| `server.rateLimit.webhook` | | Webhooks sent straight to kigumi, such as a git host's, by address. |
| `server.rateLimit.webhook.perMinute` | `3000` | As for `user`. |
| `server.rateLimit.webhook.burst` | a quarter of `perMinute` | As for `user`. |

`perMinute` takes 0 to 1000000, and `0` is no limit. `burst` takes 1 to 100000.

- **What counts:** every request for which core finds out who is asking, such as plugin pages and APIs, `/_kigumi/me` and the sessions API. Plugins calling core with their own tokens don't count. Neither do public files.
- **API tokens:** a sign-in plugin names each credential, so a busy tool doesn't lock its owner out.
- **Anonymous callers** are sign-in pages, guests, and public calls such as revoking a leaked API token. Guests behind one NAT share a limit, so raise it if you have many.
- **Behind a proxy you didn't list**, core can't tell anonymous callers apart. It then doesn't limit them, and logs a warning once.
- **Webhooks:** a git host sends many from few addresses, each one signed. Some hosts don't send a webhook again after `429`, so raise the limit rather than lose changes.
- **Several replicas of core** count together when they share a [`database`](database.md). They compare about once a second, so a caller can go over by what they let through in that second, and then waits longer. While the database is down, each replica counts alone.

Core logs once when a caller goes over, and counts refusals in `kigumi_rate_limited_total`.

## Events

Plugins publish [events](../plugins/events.md) through core, and plugins and browsers watch them. Core keeps the latest ones, so a watcher that reconnects can resume.

| Key | Default | Meaning |
|---|---|---|
| `server.events.retention` | `15m` | How long an event is kept, `1m` to `24h`. A watcher can be away this long and still resume. |
| `server.events.maxEvents` | `50000` | The most events kept, 1000 to 10000000. An event's data can be 16 KiB, and each replica of core keeps them all in memory. |
| `server.events.publishRate` | | How fast each plugin may publish. |
| `server.events.publishRate.perMinute` | `60000` | Events a minute on average, up to 1000000. `0` is no limit. |
| `server.events.publishRate.burst` | `10000` | Events at once, 500 to 100000. A single publish can hold 500. |

A watcher that was away for longer reads the full list again from its owner.

**With a [`database`](database.md),** all replicas of core share the events. A watcher can go on at another replica, or after a restart. While the database is down, publishing answers `503` and plugins try again. Without a database, every watcher lists again after core restarts.

A plugin over the publish rate gets `429 rate_limited` with `Retry-After`. Core counts these in `kigumi_events_refused_total`.

## Hiding the version

By default, signed-in users see core's version in the UI, so they can name it when they ask for help. Guests and people who aren't signed in never see it, since a version tells an attacker which flaws to try.

With `hideVersion: true`, `/_kigumi/me` leaves the version out, and so do the UI and the command line.

Admins with `core.status.read` still see it on the Status page and in `kigumi status`. Plugins still get it from `/_kigumi/status`. `kigumi version` prints the command line's own version.

## Checking plugins' answers

`contractCheck` compares every answer a plugin gives core with its contracts:

| Value | What core does with a wrong answer |
|---|---|
| `off` | Nothing: no answers are checked. |
| `warn` | Logs it and counts it in `kigumi_contract_violations_total`. Use this in staging. |
| `enforce` | Also replaces the answer with `502 contract_violation`. Use this in CI and end-to-end tests. |

Core checks answers to its own calls and to requests it forwards, against:

- the plugin protocol (`spec/plugin`);
- the contracts of the capabilities the plugin provides (`spec/capabilities`);
- the plugin's own API under `/api<mount>`, by the document its manifest names in `api.openapi`. Core fetches that once per version. A plugin without one may only answer `404` or `405` there.

Core doesn't check pages, static files, compressed answers, or JSON over 4 MiB. The log names the plugin, the document and what is wrong. The browser never sees those details.
