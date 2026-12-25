# Sign-in options

The `auth` section: where users' groups come from, how long sessions last, and when API tokens stop. How people sign in is up to the sign-in plugins you list under [`plugins`](plugins.md).

```yaml
auth:
  users: catalog
  unknownUsers: deny
  sessions:
    idleTimeout: 8h
    maxAge: 168h
    maxPerUser: 20
    recentSignIn: 15m
  credentials:
    ownerMaxIdle: 720h
    ownerRefresh: 1h
```

| Key | Default | Meaning |
|---|---|---|
| `auth.users` | `auth` | Where [groups and profiles](#where-groups-come-from) come from: the sign-in plugin (`auth`) or the `catalog`. |
| `auth.unknownUsers` | `deny` | With `users: catalog`, what happens to [someone the catalog doesn't have](#people-the-catalog-doesnt-have): `deny` or `claims`. |
| `auth.sessions` | | [Sign-in sessions](#sessions). |
| `auth.credentials` | | [API tokens](#api-tokens) and other credentials that act for a user. |

## Where groups come from

With `users: auth`, a person has the groups, name and email their sign-in plugin sends.

With `users: catalog`, core looks up the person's `User` entity:

- Groups are the entity's `memberOf` relations. Name and email come from `spec.profile`.
- The sign-in plugin's own groups are ignored.
- Core keeps each lookup for 30 seconds.
- A plugin must provide `catalog.v1`, or core doesn't start.

### People the catalog doesn't have

With `users: catalog`, `unknownUsers` decides about someone without a `User` entity:

- **`deny`:** they count as not signed in, and core asks no other sign-in plugin.
- **`claims`:** they get in with the name, email and groups their sign-in plugin sends. People who do have an entity still get what it says.

Use `claims` to keep only some people in the catalog, such as owners and on-call, while everyone else comes from the identity provider.

An entity that exists only because the person signed in doesn't count. `catalog-source-signins` makes those, with the annotation `kigumi/managed-by: signin`. So `deny` still keeps such a person out, and someone whose own entity was removed doesn't stay in.

### Groups from the identity provider

A sign-in plugin can send the identity provider's own group ids, such as Entra object ids or Okta group names. You choose in the catalog which ones count, with an annotation on the `Group`:

```yaml
kind: Group
metadata:
  name: platform
  annotations:
    kigumi/idp-group.auth-oidc: 3f2b9c1e-7d4a-4a52-9b1e-0c8d5e6f7a81
```

The key ends with the sign-in plugin's name in `kigumi.yml`. The value is one id, or several separated by commas. An id can also be on several Groups.

- Ids that no Group lists are dropped. Without a catalog plugin, all of them are.
- One plugin's ids never give groups meant for another's.
- The mapped groups count with `users: auth`, and for people let in by `unknownUsers: claims`. Someone with a `User` entity gets the entity's groups.

**Protect these entities.** Whoever can edit a Group can give out its access, so keep the catalog's source as safe as your permission policies.

**Renaming a sign-in plugin breaks its mappings.** Change the annotations with it.

Core reads the mappings once a minute for each sign-in plugin. If the catalog is down or still loading a source:

- Core keeps the last complete mappings.
- If it has none yet, as after a restart, a sign-in with group ids gets `503`. Core asks the catalog again every few seconds. This way nobody is signed in without their groups.

## Sessions

These apply to sign-in plugins that hand their sessions to core (`auth.sessions: core` in the manifest). Other plugins keep their own.

| Key | Default | Meaning |
|---|---|---|
| `auth.sessions.idleTimeout` | `8h` | A session not used for this long ends. At least `1m`, and no longer than `maxAge`. |
| `auth.sessions.maxAge` | `168h` | A session ends this long after sign-in, however busy. The sign-in plugin can end it sooner. |
| `auth.sessions.maxPerUser` | `20` | With more sessions than this, a user's oldest ones end. 1 to 1000. |
| `auth.sessions.recentSignIn` | `15m` | How long a sign-in counts as [recent](#asking-for-a-recent-sign-in), `1m` to `24h`. |

People see and end their own sessions in **Settings**. The API behind it:

| Request | What it does |
|---|---|
| `GET /_kigumi/sessions` | Lists your sessions. |
| `DELETE /_kigumi/sessions/<id>` | Ends one. |
| `DELETE /_kigumi/sessions?user=<ref>` | Ends all of a user's sessions. |

For other people's sessions, you need the permission `core.sessions.manage`. Without a permission plugin, nobody has it. The sign-in plugin hears of an ended session as it does of a sign-out.

### Asking for a recent sign-in

Some actions would do the most harm with a stolen session. They need a recent sign-in:

- making an API token
- finding a token's owner by its value
- giving a user name to another account, with the [auth-oidc](https://kigumi.sadman.xyz/kigumi-plugins) plugin

If the sign-in is older, the action answers `403 recent_sign_in_required`. The page then sends the person to `/_kigumi/reauth`, where their sign-in plugin asks them to prove who they are again. The plugin's manifest needs `auth.reauth` for that.

- The time is the one the sign-in plugin reports (`authTime`, or `auth_time` in OpenID Connect). If the identity provider let the person in without asking for a password, the sign-in doesn't become recent.
- API tokens never count as a recent sign-in.
- Plugins see it in the identity, as `auth_time` and `recentSignIn`.

## API tokens

An API token acts for the user who made it, with the groups and profile they have now. Those come from the catalog with `users: catalog`. Otherwise, they come from the owner's latest signed-in request, or from their sign-in plugin.

| Key | Default | Meaning |
|---|---|---|
| `auth.credentials.ownerMaxIdle` | `720h` | A token stops when its owner wasn't seen or confirmed for this long. At least `1h`, or `0` for never. |
| `auth.credentials.ownerRefresh` | `1h` | How old core's record of the owner may get before it asks their sign-in plugin again. At least `1m`, and no longer than `ownerMaxIdle`. |

So the tokens of someone who left stop on their own. A stopped token gets `401 reauthentication_required`.

Core can ask only a sign-in plugin with `auth.lookup` in its manifest. The answer brings new groups, and if the plugin no longer has the user, their tokens stop. Both can take up to `ownerRefresh`. With other plugins, `ownerMaxIdle` counts from the owner's last signed-in request.

The same goes for any credential that a sign-in plugin marks as [`delegated`](../plugins/sign-in.md#what-an-identity-can-hold).

## Several sign-in plugins

You can install any number. Core finds out who a request is from in this order, and the first answer wins:

1. The session core keeps, if the request carries one.
2. The plugins whose own session cookies the request carries.
3. If the request has an `Authorization` header, every other sign-in plugin.
4. The plugins that take anonymous requests (`auth.anonymous` in the manifest), such as auth-guest.

Within a step, core asks in the order of `kigumi.yml`.

- **Bad credentials never become a guest.** An expired API token gets `401`.
- **A plugin that fails while it is asked** fails the request, with `503 auth_unavailable`.
- **A guest is signed in,** as `user:default/guest` in `group:default/guest`, with the claim `guest: true`. Plugins decide what a guest may do.
- **One sign-in per browser.** Signing in with one plugin ends the sign-ins of the others, so a password sign-in ends a guest session. Signing out ends all of them.
- **Cookies stay apart.** Core removes a sign-in plugin's session cookies from requests to every other plugin.

To keep the users of two plugins from being mixed up, give one of them a [name prefix](plugins.md#a-second-group-of-users).

### Where people sign in

Someone who isn't signed in goes to the login page, with `next=<path>` to come back. An API call gets `401 unauthenticated` instead.

- With two or more sign-in plugins that have a login page, and a UI shell, it is the shell's chooser at `<shell mount>/login`.
- Otherwise it is the first sign-in plugin's own login page.
- If no plugin has one, the answer is `401`.

Sign-in plugins and the chooser are open without a login.
