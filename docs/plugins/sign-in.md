# Sign-in plugins

A sign-in plugin tells core who is asking. It provides `auth.v1` ([contract](../../spec/capabilities/auth.v1/openapi.yml)). Any number can be installed, such as single sign-on for people and API tokens for scripts.

There are two kinds:

- **Sign people in once** and let core keep the session. Use this for login pages.
- **Check a credential on every request.** Use this for API tokens.

## The manifest

```yaml
provides: [auth.v1]
ui:
  entry: /login
auth:
  label: Sign in with Acme SSO
  sessions: core
```

| Field of `auth` | Meaning |
|---|---|
| `label` | The text on the login chooser, 1 to 64 characters. |
| `sessions: core` | Core keeps the session. Needs `ui.entry`. |
| `revalidate` | How often core asks whether a session still stands, such as `1m`. With `sessions: core`. |
| `logout` | `true`: hear of sign-outs. With `sessions: core`. |
| `lookup` | `true`: you can answer [who a user is now](#who-is-this-user-now). |
| `cookies` | Session cookies you set yourself, at most 8. Core asks you about requests that carry them. |
| `bearerPrefixes` | How your bearer tokens start, such as `[kgt_]`. See [below](#say-which-tokens-are-yours). |
| `basic` | `true`: you take a user name and password in an `Authorization: Basic` header. |
| `anonymous` | `true`: core also asks you about requests no other plugin recognised. |
| `login` | `false`: `ui.entry` is not a sign-in page, only pages for people already signed in. |
| `serviceAccounts` | `true`: you hand over [service accounts](#service-accounts). |

`ui.entry` is your login page. Without it you are not on the login chooser, but you can still check credentials. If you keep sessions yourself, `ui.logout` is where a `POST` signs the person out.

The operator confirms the plugin with `trustRoot: true` in kigumi.yml. Core doesn't start without it, since everyone's access rests on what a sign-in plugin answers.

## Let core keep the session

You only sign the person in. The operator's session rules, sign-out and session list then work the same for every plugin.

1. The person picks your plugin. Core sends the browser to your `ui.entry` with `?login=<id>`.
2. You sign them in, however you do that.
3. You tell core who they are:

   ```http
   POST {KIGUMI_CORE}/_kigumi/login/tickets
   Authorization: Bearer <your token>

   {"login": "<id>", "identity": {"sub": "alice", "groups": ["dev"]}}
   ```

4. You redirect the browser to the `redirect` in the answer. Core sets its session cookie, which plugins never see, and sends the person on.

A sign-in can finish only in the browser that started it.

You can add two fields to the ticket:

- **`externalId`:** your own name for this sign-in, such as an OIDC `sid`.
- **`notAfter`:** when the session must end at the latest.

`503 catalog_unavailable` means core can't yet tell which kigumi groups the person's [`idpGroups`](#what-an-identity-can-hold) map to. Show an error and let them try again shortly.

You still answer [`authenticate`](#check-a-credential) for requests with an `Authorization` header.

### Is the session still good?

With `revalidate`, core asks you at most that often for each session:

```http
POST /_kigumi/cap/auth.v1/session

{"sub": "user:default/alice", "externalId": "sid-1"}
```

- **Still good:** `{"identity": {...}}` with the person's current groups and profile. Never another `sub`.
- **End it:** `{"identity": null}`.

This is how removing a user or changing a password signs them out. If you can't answer, the session keeps working for up to twice the interval. After that, its requests get `503 auth_unavailable` until you answer again.

### Sign-out

Core signs people out at `POST /_kigumi/logout`. With `logout: true`, it then tells you:

```http
POST /_kigumi/cap/auth.v1/logout

{"sub": "user:default/alice", "externalId": "sid-1"}
```

Answer `{"redirect": null}`, or an address to send the browser to, such as your identity provider's sign-out page. It must be `https`, `http` on a loopback host, or a path on this site. Core waits up to 2 seconds, and the person is signed out whatever you answer.

When a session ends at the identity provider instead, tell core:

```http
POST {KIGUMI_CORE}/_kigumi/sessions/end

{"externalId": "sid-1"}
```

It ends the sessions you started with that `externalId`, and answers how many: `{"ended": 1}`.

## Check a credential

Core asks you who a request is from:

```http
POST /_kigumi/cap/auth.v1/authenticate

{"method": "GET", "path": "/catalog/", "host": "kigumi.example.com",
 "headers": {"Authorization": ["Bearer kgt_..."]},
 "client": {"ip": "192.0.2.7", "userAgent": "curl/8.5.0"}}
```

| Answer | Meaning |
|---|---|
| `{"identity": {"sub": "alice", "groups": ["dev"]}}` | It is Alice. |
| `{"identity": null}` | Not mine. Core asks the next plugin. |
| `{"guest": true}` | Let them in as the guest. |

Anything else, or no answer within 2 seconds, counts as no answer. Core then asks the other plugins the request has a credential for. If none of them recognises the person, it is `503 auth_unavailable`: nobody gets in by mistake.

You see only the cookies your manifest names. `client` is there to note where a credential is used.

### Say which tokens are yours

Give your tokens a prefix, and name it in the manifest:

```yaml
auth:
  label: Acme tokens
  bearerPrefixes: [acme_]
```

Core then asks only you about a token that starts with `acme_`. The token works while another sign-in plugin is down, and no other plugin sees it.

| `bearerPrefixes` | You are asked about |
|---|---|
| `[acme_]` | Tokens that start with it |
| `[]` | No tokens. Use it when people only sign in on your page. |
| Left out | Any `Authorization` header that no plugin claims |

Do you check user names and passwords, as in `curl -u alice`? Set `basic: true`. Core then asks only you about them, and no other plugin sees the password.

## What an identity can hold

| Field | Use |
|---|---|
| `sub` | The user name. `alice` becomes `user:default/alice`. |
| `groups` | Their groups in kigumi. |
| `idpGroups` | Their groups as the identity provider names them. |
| `idpSubject` | The provider's own id of the account, when it differs from the user name. |
| `name`, `email`, `timezone` | Their profile. |
| `scopes` | Which plugins the request can read or write, such as `catalog:read`. |
| `permissions` | The only permissions any check can allow it. |
| `credential` | The credential's id, so core rate-limits it apart from its user. |
| `delegated` | `true` when a credential acts for someone who signed in earlier. |

Users and groups must be in the `default` namespace. You can't hand over a `plugin:` identity.

**Prefer `idpGroups` to `groups`** when the operator should choose which groups count. Core keeps only those a catalog `Group` maps with the annotation `kigumi/idp-group.<your plugin>`.

**Scopes** look like `<plugin>:read` or `<plugin>:write`. `*` stands for every plugin, `core` for core's own API. Core enforces them with `403 insufficient_scope`.

### Name prefixes

The operator can give your plugin a prefix, with `plugins[].identity.prefix`. With the prefix `partner`, your `alice` becomes `user:default/partner.alice`. You always send and receive your own names, without it.

- With a prefix, you can't hand over delegated identities or service accounts.
- Without one, core refuses names that start with another plugin's prefix.

## Who is this user now?

An API token acts as its owner, with the groups the owner has now. Core knows those from the owner's latest signed-in request. When that is older than `auth.credentials.ownerRefresh`, it asks the plugin that last signed them in:

```http
POST /_kigumi/cap/auth.v1/user

{"sub": "user:default/alice"}
```

| Answer | What happens |
|---|---|
| `{"identity": {...}}` | The new groups and profile apply at once. |
| `{"identity": null}` | You no longer know them. Their tokens stop until they sign in again. |
| `{"unknown": true}` | You can't tell. Core keeps what it had, up to `auth.credentials.ownerMaxIdle`. |

No answer counts as `unknown`. Core asks again only after another `ownerRefresh`.

Set `auth.lookup: true` when you can tell whether a user still exists, for example from a user list. Without it, tokens stop `ownerMaxIdle` after their owner last used kigumi signed in.

## Service accounts

A service account is an identity for a pipeline or another machine. It is a `ServiceAccount` entity in the catalog, and its `sub` is `serviceaccount:default/<name>`.

One plugin at most can hand them over: the one whose manifest has `auth.serviceAccounts: true`. It can't use `sessions: core` or have a name prefix.

```json
{"identity": {"sub": "serviceaccount:default/deploy-bot"}}
```

You can add `credential`, `scopes` and `permissions`, and nothing else. Core takes the name and groups from the entity. It lets nobody in when the entity or its owner group is gone.

The owner is not a member: owning an account doesn't give the account your access.

### Act as a service account

A plugin sometimes has work to do when no person is asking. Core can give it a service account's identity:

```http
POST {KIGUMI_CORE}/_kigumi/service-identities
Authorization: Bearer <your token>

{}
```

```json
{"identity": "<token>", "expiresAt": "2026-01-02T15:04:05Z",
 "account": {"sub": "serviceaccount:default/deploy-reader", "owner": "group:default/platform", "groups": []}}
```

`account.sub` names the account, so you don't have to be told. Forward `identity` as `X-Kigumi-Identity` in your calls, and ask again before `expiresAt`.

| You are | Send | You get |
|---|---|---|
| Bound to an account (`plugins[].serviceAccount`) | `{}` | Your own account. |
| Allowed to assume accounts (`plugins[].assumeServiceAccounts`) | `sub` and `for` | An account that names your plugin in `spec.assumableBy`. |
| The plugin that hands over service accounts | `sub` | Any account, to check what it can do before you give it a token. |

`for` is the entity the work is for, such as `workflow:default/build`. It goes into the audit trail.

Any other account is `403 forbidden`. An unknown one is `404 not_found`.

**Check the person first.** Your account can often see more than they can. Check that they are allowed to ask, then ask only about what they asked for.

**Check that an account fits the work** before you assume it. For example, the owner of the Workflow should also own the account.
