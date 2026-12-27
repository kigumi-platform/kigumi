# Requests

Every request to your plugin comes through core. This page covers what core adds, what you answer, and which errors you can meet.

## Check the token

Every request carries `Authorization: Bearer <your token>`. Answer `401` without it, so only core can reach your plugin. Core drops the `Authorization` header the client sent.

## Headers from core

| Header | Meaning |
|---|---|
| `X-Kigumi-Identity` | Who is asking, as a signed token. See [below](#who-is-asking). |
| `X-Forwarded-Prefix` | Your mount. Build every link from it. |
| `X-Forwarded-For` | The client's address, one address. Safe to count failed sign-ins by. Not sent for [public files](manifest.md#public-files). |
| `X-Request-Id` | The request's id. Put it on your log lines, and send it with calls you make to core for the request. |
| `traceparent`, `tracestate` | The trace, when tracing is on. See [Traces](telemetry.md#traces). |
| `X-Kigumi-Caller` | On capability calls: the calling plugin's name. `kigumi` when core itself calls. |
| `X-Kigumi-Timeout-Ms` | How long you have to start your answer, in milliseconds. See [below](#how-long-you-have). |
| `X-Kigumi-Trust-Root` | `true` when core or a provider of `auth.v1`, `permission.v1` or `catalog.v1` calls. |

Core deletes any `X-Kigumi-*` header a client sends, so you can rely on these.

`X-Kigumi-Trust-Root` tells you whose data to believe. From such a caller, take what it sends as true, such as an entity in a permission check. From any other, read it yourself.

Behind a proxy listed in `server.trustedProxies`, `X-Forwarded-For` is the address that proxy names.

## How long you have

You have 60 seconds to start your answer. After that, core answers `504 plugin_timeout` for you.

What you call while answering is part of that time. If you call the catalog after 20 seconds, the catalog gets the 40 seconds that are left, less one second. That second is yours: you hear that the call failed while you can still answer something useful.

- `X-Kigumi-Timeout-Ms` is your own limit. Stop work that would take longer.
- Pass on the identity you received. Without it, core can't tell which request a call belongs to, and gives it the full 60 seconds. In Go, the SDK keeps such calls within your limit too.
- Once your answer has started, there is no limit on the rest of it.
- Event streams have no limit.

## Who is asking

`X-Kigumi-Identity` is a JWT signed with EdDSA. Its audience is your plugin's name, and it is valid for 5 minutes. Verify it with the key at `GET /_kigumi/jwks`. In Go, the SDK's `identity` package does it.

| Claim | Meaning |
|---|---|
| `sub` | The person or account, such as `user:default/alice`. |
| `groups` | Their groups, such as `group:default/dev`. |
| `guest` | `true` for the guest. |
| `name`, `email` | Their profile. |
| `idp` | The plugin that signed them in. |
| `scopes`, `permissions` | What an API token is limited to. Core enforces both. |
| `withheld` | Permissions the calling plugin did not take. Core enforces it. See [Delegation](permissions.md#delegation). |
| `auth_time` | When the person last proved who they are, for a browser session. |
| `recentSignIn` | `true` when that was within `auth.sessions.recentSignIn`. |
| `jti` | New for each token. |

`sub` can be three things:

- **`user:…`:** a person.
- **`serviceaccount:…`:** a machine, such as a pipeline. See [service accounts](sign-in.md#service-accounts).
- **`plugin:…`:** another plugin, acting for itself.

The header is missing on:

- a sign-in plugin's pages and the login chooser, when nobody is signed in
- [public files](manifest.md#public-files)
- [calls without sign-in](capabilities.md#calls-without-sign-in), such as webhooks
- some [calls between plugins](capabilities.md#who-you-call-as)

### Ask for a recent sign-in

Some actions do the most harm with a stolen session, such as making an API token. For those, ask for a fresh sign-in:

1. Without `recentSignIn`, answer `403` with the code `recent_sign_in_required`.
2. Your page sends the browser to `/_kigumi/reauth?next=<the page>`.

API tokens never have `recentSignIn`.

## Name the route

Answer with the route pattern that matched, such as Go's `r.Pattern`:

```http
X-Kigumi-Route: GET /api/things/{id}
```

Core's request metrics then count by route. Core removes the header before the client sees it.

- Send the pattern, never a path with ids in it.
- Core counts at most 64 routes for a plugin. The rest, and anything that is not a pattern, count as `other`.
- Without the header, requests count under `route=""`.

## Errors

Every error, from core or a plugin, has this shape:

```json
{"error": {"code": "plugin_unavailable", "message": "plugin hello is not available"}}
```

The code is in snake_case. Use the same shape in your own answers; the [contract tests](testing.md) check it.

Codes you can get from core:

| Status | Codes |
|---|---|
| 400 | `bad_path`, `bad_capability`, `provider_required`, `self_call` |
| 401 | `unauthenticated`, `reauthentication_required`, `invalid_identity` |
| 403 | `forbidden`, `insufficient_scope`, `capability_reserved`, `capability_not_required`, `caller_not_allowed`, `account_not_found` |
| 404 | `not_found`, `capability_not_found`, `operation_not_found` |
| 405 | `method_not_allowed`, with `Allow` |
| 410 | `gone` |
| 429 | `rate_limited`, with `Retry-After` |
| 502 | `plugin_unreachable`, `provider_unreachable` |
| 503 | `starting`, `auth_unavailable`, `sessions_unavailable`, `permission_unavailable`, `plugin_unavailable`, `plugin_busy`, `provider_unavailable`, `account_unavailable`, `catalog_unavailable`, `audit_unavailable` |
| 504 | `plugin_timeout` |
| 508 | `capability_loop`, `call_too_deep` |

`account_not_found` means the service account that kigumi.yml binds to your plugin is gone. `starting` means that plugin, or yours, is not registered yet: core still reads its manifest. Try again in a moment.

## Core's own endpoints

Core serves its API under `/_kigumi/`. Its [document](../../spec/core/openapi.yml) has every operation.

| Endpoint | What it is |
|---|---|
| `health` | `200` when every plugin is ready, else `503` with each one's status. |
| `status` | Every plugin's status in full. For plugins, and people with `core.status.read`. |
| `plugins` | Every plugin's name, mount, version and status. No error details: they can hold internal addresses. |
| `plugins/<name>/restart` | [Restart](running.md#change-and-restart) a managed plugin. |
| `providers/<capability>` | Who [provides a capability](capabilities.md#many-providers). For plugins. |
| `permissions` | Every [permission](permissions.md) there is. |
| `events`, `event-types`, `events/watchers` | The [event hub](events.md). |
| `audit` | [Audit events](audit.md). |
| `notification-topics` | The topics plugins declare. For plugins. |
| `service-identities` | [Acting as a service account](sign-in.md#act-as-a-service-account). |
| `nav`, `apis`, `openapi/<name>.yml` | The sidebar and the API documents. |
| `jwks` | The key that signs identities. |
| `metrics` | Core's [metrics](../operations/metrics.md) and the plugins'. |

`health` and `jwks` also answer `HEAD`.

Core logs each request it forwards at `INFO`. Calls a plugin makes for itself are logged at `DEBUG`, unless they fail. The request counters leave out requests core rejects itself, such as a `401`.
