# Calling capabilities

Plugins never call each other by name or address. They ask core for a **capability**, such as `catalog.v1`, and core passes the call to the plugin that provides it.

## Make a call

Name the capability in your manifest:

```yaml
requires: [catalog.v1]     # can't work without it
optional: [notify.v1]      # used when installed
```

Then call it through core, with your token:

```http
GET {KIGUMI_CORE}/_kigumi/cap/catalog.v1/entities
Authorization: Bearer <your token>
X-Kigumi-Identity: <the header of the request you are answering>
```

[Contracts](contracts.md) lists every capability. Each one's contract has its operations.

| Answer | Meaning |
|---|---|
| `403 capability_not_required` | It is not in your `requires` or `optional`. |
| `403 caller_not_allowed` | Its contract names who can call it, with `x-kigumi-callers`. Only a provider of `secrets.v1` can call `secret-store.v1`. |
| `404 capability_not_found` | Nothing provides it. Expect this for an optional one. |
| `503 provider_unavailable` | Its provider is installed but not ready, for example still starting. |
| `401 invalid_identity` | The identity you forwarded was issued for another plugin. |

`auth.v1` is only for core: plugins can't call it.

## When a provider is down

Any plugin can stop, start again or be removed while yours runs. Decide what your plugin then does for people, and say so in the manifest:

```yaml
whenDown:
  catalog.v1: refuse
  docs-source.v1: stale
  notify.v1: hide
```

| Value | What you do | Use it when |
|---|---|---|
| `refuse` | Answer an error that says what is down. | A wrong or old answer would do harm. |
| `stale` | Go on with what you last read. | Older data is still useful. |
| `hide` | Leave out what comes from it. | The page works without it. |

`permission.v1` is always `refuse`. What can't be checked is not allowed.

Admins see your choice on the Status page while the provider is down. The contract tests (`plugintest`) fail when a capability has none, and can [prove that your plugin does it](testing.md#when-a-dependency-fails).

Whatever you choose:

- **Don't confuse "down" with "empty".** Never store a failed answer as "there is none".
- **Don't wait in line.** Give each provider its own time limit, and ask several at once.
- **Try again** only what is safe to repeat. A `GET` is. A `POST` that starts something is not.

In Go, the SDK's `core` package does the calls and tells these cases apart.

## Who you call as

**For a person:** forward the `X-Kigumi-Identity` you received. The provider then answers with that person's rights. Say in your manifest what you do for people: see [Delegation](permissions.md#delegation).

**As yourself:** leave the header out. Core then sends the call as:

1. the service account kigumi.yml binds to your plugin (`plugins[].serviceAccount`), or else
2. the plugin itself, `plugin:default/<name>`, which has no groups.

Policies decide what a plugin can see, as they do for people. So a plugin that reads the catalog for itself sees only what it is granted.

Two kinds of call carry no identity at all. The provider treats them as made by the calling plugin, never by a user, and doesn't filter what it answers:

- Calls that providers of `auth.v1`, `permission.v1` and `catalog.v1` make for themselves. Policies rest on these three, the **trust root**.
- Operations a contract marks `x-kigumi-system: true`, such as writes to `entity-status.v1`, and all of `secret-store.v1` and `fact-source.v1`.

## Many providers

Some capabilities can have any number of providers. Their contracts say `x-kigumi-providers: many`.

The many-provider capabilities: `auth.v1`, `catalog-source.v1`, `catalog-entity-ui.v1`, `workflow.v1`, `docs-source.v1`, `picker.v1`, `diagram.v1`, `signin-observer.v1`, `audit-sink.v1`, `notify-channel.v1`, `entity-validator.v1`, `entity-defaults.v1`, `calendar-source.v1`, `deployment-source.v1`, `badge.v1`, `secret-store.v1`, `fact-source.v1`, `software-source.v1`, `security-source.v1`.

List the providers, then call each by name:

```http
GET {KIGUMI_CORE}/_kigumi/providers/deployment-source.v1
```

```json
{"items": [{"name": "deployment-source-workflows", "title": "Workflow deployments", "status": "ready"}]}
```

```http
GET {KIGUMI_CORE}/_kigumi/cap/deployment-source.v1@deployment-source-workflows/deployments?entity=component:default/receipts
```

- **Order:** as in kigumi.yml. `title` is the provider's name for people. `mount` is there only when it has one.
- **None installed:** `items` is empty. That can happen even when you *require* the capability, since plugins start in no order.
- **For a person:** forward `X-Kigumi-Identity` to list only the providers they can access.
- **Without `@<plugin>`:** `400 provider_required`.
- **A plugin that doesn't provide it:** `404 capability_not_found`.

`@<plugin>` also works for a capability with a single provider. The provider never sees the suffix.

### Provide it and use it

A plugin can provide a many-provider capability and use the other providers of it. A calendar that combines calendars is one. Put the capability in both `provides` and `requires` or `optional`.

- `requires` shows you as `degraded` while none of the others is ready. `optional` does not.
- You are not in the list you get. Calling yourself is `400 self_call`, so answer for yourself in your own code.
- While answering such a call, never call the same capability.

## Loops

Core follows each chain of calls and stops one that goes in circles:

- **`508 capability_loop`:** the capability is already in the chain that led to this call.
- **`508 call_too_deep`:** more than 8 calls deep.

Pass on the identity you received, so that core can follow the chain. Calls that [carry no identity](#who-you-call-as) have none, so core can't catch a loop in them.

## Calls from the browser

Your pages reach your own API at `/api<mount>/...`. They can also call some capabilities directly, at `/api/_cap/<capability>/...`.

Capabilities open to browsers: `catalog.v1`, `inbox.v1`, `cli-login.v1`, `token-exchange.v1`, `scm.v1`, `registry.v1`, `cdevents.v1`, `scorecard.v1`, and three with many providers: `picker.v1`, `badge.v1` and `security-source.v1`.

Their contracts say `x-kigumi-browser: true`. Only the operations in the contract work:

| Answer | Why |
|---|---|
| `403 capability_reserved` | The capability is not open to browsers. This includes your own. |
| `404 operation_not_found` | The contract has no such path. |
| `405 method_not_allowed` | It has the path, not the method. `HEAD` works wherever `GET` does. |

Call those three with a provider's name, such as `/api/_cap/picker.v1@catalog/...`. A person who can't access that plugin gets `403 forbidden`.

Browsers can't call `permission.v1`. To hide a button, ask your own backend, and let it check.

### Read-only tokens

An API token can be limited to reading. It can then call `GET` and `HEAD` operations, and those a contract marks `x-kigumi-read: true`. Those change nothing, whatever their method: `POST check` of `catalog.v1` is one.

### Calls without sign-in

An operation marked `x-kigumi-anonymous: true` is for callers that have no credential yet. Examples:

- a command-line tool that signs in
- a CI job that exchanges its platform's token
- a git host or a security tool that sends a webhook

Core never works out who calls, even when it is a signed-in user. The provider gets the caller's address in `X-Forwarded-For`, and none of these: an identity, a caller's name, cookies. Core drops any `Set-Cookie` in the answer.

Such calls are rate-limited by address (`429 rate_limited`).

A webhook operation is also marked `x-kigumi-webhook: true`. That changes two things:

- The limit is `server.rateLimit.webhook`.
- The sender's own `Authorization` arrives as `X-Kigumi-Webhook-Authorization`. Some senders can put a shared secret nowhere else.

Only core's contracts can use these marks.
