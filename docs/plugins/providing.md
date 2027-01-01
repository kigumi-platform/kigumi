# Providing capabilities

To connect a tool to kigumi, provide the capability that stands for it. Core and other plugins then use your plugin without knowing which tool is behind it.

```yaml
provides: [calendar-source.v1]
```

Core sends you the calls at `/_kigumi/cap/<capability>/...`. Each capability has a **contract**: an OpenAPI file with every operation, field and limit. This page says what each is for and what to watch out for.

| I want to | Provide |
|---|---|
| Suggest values in a form field | [`picker.v1`](#pickers) |
| Show events on the calendar | [`calendar-source.v1`](#calendar-events) |
| Show what is deployed where | [`deployment-source.v1`](#deployments) |
| Connect git hosts | [`scm.v1`](#git-hosts) |
| Connect container registries | [`registry.v1`](#registries) |
| Take events from CI and other tools | [`cdevents.v1`](#delivery-events) |
| Decide who can do what | [`permission.v1`](#deciding-permissions) |
| Connect a secret backend | [`secret-store.v1`](#secret-backends) |
| Draw diagrams from text | [`diagram.v1`](#diagrams) |
| Check catalog entities | [`entity-validator.v1`](#checking-entities) |
| Offer facts about entities | [`fact-source.v1`](#facts-about-entities) |
| Tell what software images or services contain | [`software-source.v1`](#software) |
| Tell which security problems a tool found | [`security-source.v1`](#security-problems) |
| Fill in missing catalog fields | [`entity-defaults.v1`](#filling-in-entities) |
| Send notifications to a channel | [`notify-channel.v1`](#a-notification-channel) |
| Sign people in | [`auth.v1`](sign-in.md) |
| Sign in command-line tools | [`cli-login.v1`](#command-line-sign-in) |
| Hear who signs in | [`signin-observer.v1`](#sign-ins) |
| Show a count beside a tab | [`badge.v1`](badges.md) |

Two things you use rather than provide: [report an entity's status](#entity-status) and [send notifications](#notifications).

[Contracts](contracts.md) lists every capability.

## Rules for every provider

- **Answer for the person asking.** `X-Kigumi-Identity` says who. Show only what they can see, and answer `401` without an identity where the contract wants one.
- **Check permissions.** Ask `permission.v1` before you answer, for the permissions the contract names. The [tests](testing.md#permission-checks) hold you to it.
- **Say when you are not sure.** Many answers have a `complete` field. Set it to `false` while something may be missing, so that nobody takes "not loaded yet" for "none".

## Pickers

[`picker.v1`](../../spec/capabilities/picker.v1/openapi.yml) suggests values as someone types, such as repositories or projects.

| Operation | Answer |
|---|---|
| `GET pickers` | Your pickers, with the parameters each takes. |
| `GET pickers/<id>?q=&limit=` | `{"items": [{"value", "label", "description"}]}`, best first. |
| `GET pickers/<id>/values?value=` | Optional: the suggestion for each stored value. |

- **Empty `q`:** answer your best first suggestions.
- **More than `limit`:** add a `nextCursor`, and take it back as `cursor`.
- **Nothing to show yet:** add a `notice`, such as "Choose a team first".
- **A value that is gone, or that the person can't see:** answer `missing: true` for both, so that nobody learns which it is.
- **Unknown picker:** `404`. **Unknown parameter or bad value:** `400 bad_param`.

Declare every parameter, and mark those that take several values with `multiple`. Core checks the pickers named in [kigumi.yml](../configuration/pickers.md) against your list.

A page shows it with `<kigumi-picker source="<your plugin>/<id>">`. A picker only helps people choose. Whoever receives the value checks it again.

## Calendar events

[`calendar-source.v1`](../../spec/capabilities/calendar-source.v1/openapi.yml) shows events on the calendar, such as maintenance windows or change freezes.

You answer `GET events?from=&to=&entity=` with two lists:

- **`layers`:** every layer the person can see, even the empty ones. People turn layers on and off. Give one few people want `"default": "off"`.
- **`events`:** those that overlap the range, by start time. With `entity`, only those about it.

Details:

- `end` is not included, as in iCalendar.
- An all-day event has dates. A timed one has RFC 3339 times with an offset.
- A range longer than 366 days is `400 bad_range`.
- `Cache-Control: max-age=<seconds>` says how long the calendar can keep your answer. `no-store` means never.

To show `Schedule` entities in Go, use `Schedule.DaySpans` from `spec/schedule`. It keeps whole days whole.

## Deployments

[`deployment-source.v1`](../../spec/capabilities/deployment-source.v1/openapi.yml) shows what is deployed where, from a tool such as Argo CD.

You answer `GET deployments?entity=` with:

- **`current`:** what is live now, the last deployment that succeeded.
- **`health`:** when your tool watches it.
- **`sync`:** when your tool compares what is live with what is declared, such as in git.
- **`items`:** the entity's deployments, newest first.
- **`images`** of a deployment: what it runs, with digests if your tool knows them. kigumi finds the software in them.

Before you answer:

1. Read the entity as the person. Answer `404` when they can't read it.
2. Ask `permission.v1` for `deployment-source.history.read` on it. Answer `403 forbidden` without it.

Pass on what a deployment is, never the tool's logs or parameters. Your access to the tool is often wider than the person's.

Let the operator say how an entity maps to the tool: a rule for each kind, and the annotation [`kigumi/app.<plugin>`](../catalog-entities.md#metadataannotations) for exceptions.

Teams choose their entities' names and annotations. So let the operator also say what each team may reach in the tool, and answer nothing for the rest. `deployment-source-argocd` does this with Argo CD projects.

Are your deploys workflow runs? Then you need no provider. `deployment-source-workflows` reads them from any `workflow.v1` engine, for Workflows with `spec.deployment`.

## Git hosts

[`scm.v1`](../../spec/capabilities/scm.v1/openapi.yml) connects git hosts. One plugin provides it, usually `scm`.

For a host's webhook, `POST hosts/{host}/hooks`:

1. Check the signature before you read the body. Core [doesn't know who sent it](capabilities.md#calls-without-sign-in).
2. Keep the delivery on disk and answer `202` at once.
3. Match the repository to the catalog, with `lookupRepository` of `catalog.v1`.
4. List the changed files. Ask the host when the webhook leaves some out.
5. Publish `scm.push.v1`, `scm.pullrequest.v1` or `scm.tag.v1`. Send paths and names, never contents or commit messages.

You also answer:

- **`POST hosts/{host}/events`:** the same webhooks, passed on by a forwarder such as Argo Events. Needs `scm.event.create`.
- **`GET events`:** the last day's events.
- **Pull requests and branches:** for people with `scm.pullrequest.read`, read with your own read-only credential.
- **Commit statuses:** for callers with `scm.status.create`.

Never create webhooks on a host.

## Registries

[`registry.v1`](../../spec/capabilities/registry.v1/openapi.yml) connects artifact registries. One plugin provides it, usually `registry`. It works as [git hosts](#git-hosts) do, with these differences:

- Webhooks arrive at `POST registries/{registry}/hooks`. The sender's secret is in `X-Kigumi-Webhook-Authorization`.
- Forwarded ones arrive at `POST registries/{registry}/events`, and need `registry.event.create`.
- An image matches a Repository of type `oci`.
- You publish `registry.push.v1` with the tag and digest.
- **`POST images/resolve`** answers the digest an image's tag has now. Needs `registry.image.read`, which is for plugins.

## Delivery events

[`cdevents.v1`](../../spec/capabilities/cdevents.v1/openapi.yml) takes events from CI, deploy, test and incident tools. One plugin provides it, usually `event-intake`.

- **`POST events`:** CDEvents, in any CloudEvents mode, from a service account or a plugin.
- **`POST hooks/{namespace}/{name}`:** a team's incoming webhook. Check the signature, token or address that webhook asks for.

For each event:

1. Match it to an entity.
2. Ask `permission.v1` for `cdevents.event.create` on it, as the sender.
3. Drop it if you had the same id from the same source.
4. Keep it, then publish the matching `cdevents.*` type with the entity as subject.

`GET events` answers the last day's.

## Diagrams

[`diagram.v1`](../../spec/capabilities/diagram.v1/openapi.yml) draws diagrams from text, such as D2 or PlantUML. The docs plugin then draws every fenced block in your languages.

- **`GET languages`:** `{"items": [{"name": "d2", "label": "D2"}]}`.
- **`POST render`:** takes `language`, `source` and `theme` (`light` or `dark`), and answers SVG.

The SVG must have no scripts and load nothing from outside. Always draw the same request the same way, since callers keep the result. For a source you can't draw, answer `400 bad_source` with a message for the reader.

## Checking entities

[`entity-validator.v1`](../../spec/capabilities/entity-validator.v1/openapi.yml) checks entities of the kinds your plugin owns, beyond their schema.

- **`GET kinds`:** the kinds you check.
- **`POST validate`:** each entity's problems.

Use `error` when you won't use the entity as written. Use `warning` when you will, but likely not as its author meant. Run the same code you apply the entities with, so that the check and the result agree.

The catalog shows `field`, `rule` and your plugin's name beside the message. So the message only needs to say what is wrong and how to fix it. A problem never stops an entity from loading.

If a problem depends on what a person can see, add `"needsCaller": true` to `GET kinds`. When someone checks files, the catalog then sends you their `X-Kigumi-Identity`. Without one, leave out anything you would hide from somebody.

## Deciding permissions

[`permission.v1`](../../spec/capabilities/permission.v1/openapi.yml) decides who can do what. One plugin provides it, usually `permission-rbac`.

`POST authorize` takes up to 1,000 checks, in at least 8 MB, and answers each in order. Core denies what a credential or a plugin isn't allowed, whatever you answer.

The catalog asks about every entity a person could see. In a large catalog, tell it how to ask less. These fields are optional, and only for callers in the [trust root](capabilities.md#who-you-call-as):

| Field | What you tell the catalog | What it does with it |
|---|---|---|
| `revision` | A name for the rules in force | Keeps your answers until the name changes |
| `reads` | The attributes your rules read | Sends only those |
| `readsRef` | The parts of a ref your rules read: kind, namespace, name | Asks once for entities that look the same |
| `namedRefs` | The refs your rules name one by one | Asks about each of these alone |

- **Change `revision` with everything you decide by:** policies, group membership, and anything else you look up.
- **Leave `revision` out** when a rule that applies depends on the time.
- **When in doubt, leave a field out.** The catalog then asks more, and is never wrong.

The catalog still asks you something for every page. So a right you take away is gone on the next page, and an outage of yours is noticed at once.

## Secret backends

[`secret-store.v1`](../../spec/capabilities/secret-store.v1/openapi.yml) connects a secret backend, such as Vault. You say which secrets there are, how they are and where a tool finds them.

**You never answer a value, and never read one.** Sign in to the backend with access to names and dates only. If your sign-in could read values, answer `notReady` with the reason `canReadValues`.

- **Administrators set the limits.** Your configuration names the connections, and the owners, paths and parameters each allows. Refuse everything else before you ask the backend.
- **Read the `SecretStore` yourself.** You get its ref. Take its owner and path from the catalog, not from the caller.
- **Down is not missing.** When the backend fails, answer `unavailable`, or `503` with the code `store_unavailable`, [never `502`](health.md#when-a-plugin-fails).
- **Refuse calls with an identity.** Only the `secrets.v1` provider calls you. It checks what each person can see.

## Filling in entities

[`entity-defaults.v1`](../../spec/capabilities/entity-defaults.v1/openapi.yml) fills in fields an author left out, such as an `env` label from the namespace.

- **`GET inputs`:** the kinds you work from, such as your rule kind. The catalog sends you all entities of these kinds with every request.
- **`POST defaults`:** the fields to fill, each with its `path`, `value` and the `rule` it comes from.

The catalog asks you while it loads, before it checks entities. It protects what authors wrote:

- It never replaces a field that has a value.
- Fields that decide access, such as `spec.owner`, are filled only from rules in its global namespaces or from your own configuration.
- It never sends configuration kinds, whose groups end in `.kigumi`.

Answer from the request alone. The catalog keeps your answer until the entity or the rules change, and uses it when you are away.

## Facts about entities

[`fact-source.v1`](../../spec/capabilities/fact-source.v1/openapi.yml) offers what your plugin knows about entities, such as how many critical vulnerabilities a service has. Scorecards measure entities with them: a check reads this one as `facts.vulnerabilities.critical`.

- **`GET facts`:** the facts you offer, each with a type, the kinds it is about and how long a value counts.
- **`POST facts/query`:** their values for up to 100 entities. Each has `observedAt`, the time you last knew it to be so.

```json
{"items": [{"entity": "component:default/payments", "facts": [
  {"name": "vulnerabilities.critical", "value": 2, "observedAt": "2026-06-01T08:00:00Z"}
]}]}
```

- **Name what it is about, not your tool.** Then a company can change tools and keep its Scorecards.
- **Unknown is not none.** Answer `null` when you looked and there is nothing. Leave the fact out when you don't know, or name the entity in `failures` when your tool is away. It is then unknown, and no check fails for it.
- **Report, don't judge.** Answer the number, not whether it is good enough. Whoever reads the fact decides.
- **Mark a fact `sensitive`** when not everyone who can read the entity can see its value.
- **Answer from what you have.** You are asked about many entities at once, so collect slow data in the background.
- **Publish `fact-source.facts.changed.v1`** when you learn of a change. Its subject is the entity.
- **Refuse calls with an identity.** Only the `scorecard.v1` provider calls you. It checks what each person can see.

## Software

[`software-source.v1`](../../spec/capabilities/software-source.v1/openapi.yml) tells what software an image or a running service contains, and which versions. A provider reads it from a software bill of materials (SBOM), or from what a server tells about itself.

`POST software/query` asks about up to 10 images and entities:

```json
{"items": [{
  "image": "ghcr.io/acme/receipts@sha256:2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae",
  "os": {"name": "debian", "version": "12.15"},
  "software": [{"name": "stdlib", "version": "1.26.1", "purl": "pkg:golang/stdlib@1.26.1"}],
  "method": "sbom", "tool": "syft 1.58.0", "observedAt": "2026-06-01T08:00:00Z"
}]}
```

- **Answer what a tool found.** Don't guess a version, and don't judge it.
- **Unknown is not none.** Name what you can't tell in `failures`, with a `reason`. Leave out images and entities that aren't yours, such as those of another registry.
- **Check the permission.** Entities need `software-source.software.read` on each one. Images need `software-source.image.read`.
- **Answer within a few seconds.** For what takes longer, answer `pending` and go on in the background. Then publish `software-source.software.changed.v1`.
- **Don't trust an SBOM.** Anyone who can push an image writes one. Limit its size, depth and number of parts.

## Security problems

[`security-source.v1`](../../spec/capabilities/security-source.v1/openapi.yml) tells which security problems tools found in an image, a service or a repository. The `security` plugin puts all tools' findings together and ranks them.

`POST findings/query` asks about up to 10 images and entities:

```json
{"items": [{
  "image": "ghcr.io/acme/receipts@sha256:2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae",
  "scans": [{"id": "trivy", "tool": "trivy", "toolVersion": "0.77.0", "kinds": ["vulnerability"], "observedAt": "2026-06-01T08:00:00Z"}],
  "findings": [{
    "key": "9f1c2e", "scan": "trivy", "kind": "vulnerability", "id": "CVE-2024-21538",
    "title": "cross-spawn: denial of service", "severity": "high",
    "package": {"name": "cross-spawn", "version": "7.0.3", "purl": "pkg:npm/cross-spawn@7.0.3", "fix": "available", "fixedIn": ["7.0.5"]}
  }]
}]}
```

- **Answer what the tool found,** with its own severity. Don't rank, and don't leave out what you find unimportant.
- **Nothing found is an answer.** Name the scan, with no findings. When there is no scan, answer the failure `not_scanned`. Leave out images and entities that aren't yours.
- **Keep `key` the same** from scan to scan, or an old problem looks new.
- **Leave out code and secrets.** Many tools quote the line they found, with the password in it. Tell the rule, the file and the line.
- **Check the permission.** Entities need `security-source.finding.read` on each one. Images need `security-source.image.read`.
- **Limit who can point where.** When an entity's annotation names a project in your tool, check that the project is its owner's. Otherwise a team can read another team's problems.
- **Publish `security-source.findings.changed.v1`** when you learn of a change.
- **Take the tool's webhook** if it has one, at `POST tools/{tool}/hooks`. Tools reach it at `/api/_cap/security-source.v1@<plugin>/tools/<tool>/hooks`, without signing in. Check its secret, and use it only as a hint to read the project again.

## Entity status

Use [`entity-status.v1`](../../spec/capabilities/entity-status.v1/openapi.yml) to show on an entity's page how your plugin is doing with it. The catalog provides it, so put it in `optional`.

```http
PUT {KIGUMI_CORE}/_kigumi/cap/entity-status.v1/entities/{kind}/{namespace}/{name}

{"conditions": [{"type": "Delivering", "status": "False", "reason": "EndpointFailing",
                 "message": "The endpoint answered HTTP 503; it is tried again"}]}
```

- **Report `Ready`:** `True` when you do what the entity says, `False` with why when you can't. Every plugin's `Ready` then means the same.
- **Send every condition each time.** A report replaces all you reported before. `DELETE` removes it.
- **Say how bad `False` is** with `severity`: `Error` (the default), `Warning` or `Info`. Use `Info` for what is no problem, such as a schedule that is off now.
- **Repeat it.** Statuses live in the catalog's memory. Report when something changes, and again every few minutes.
- **No secrets.** Everyone who can read the entity sees the message. That rules out secrets, their paths, and addresses the entity doesn't show.

In Go, use `StatusReporter` from the SDK's `catalog` package. It keeps your conditions, sends only changes, and retries.

## Notifications

To send some, put `notify.v1` in `optional`, declare your topics and post to the [contract](../../spec/capabilities/notify.v1/openapi.yml):

```yaml
optional: [notify.v1]
notifications:
  - id: report-ready
    title: Report ready
    description: A report you asked for is ready
```

```http
POST {KIGUMI_CORE}/_kigumi/cap/notify.v1/notifications

{"to": ["user:default/alice"], "topic": "report-ready", "title": "Your report is ready",
 "link": "/reports/42", "severity": "info", "dedupeKey": "report-42"}
```

- A group goes to its members.
- The same `dedupeKey` replaces the earlier notification.
- Text is plain, and `link` is a path on kigumi.
- `required: true` on a topic means people can't turn it off. Keep it for things like a leaked credential.
- Send nothing when `notify.v1` is not installed.

### Provide the inbox

A `notify.v1` provider takes a notification only on the sender's own topics. `X-Kigumi-Caller` names the sender, and `GET /_kigumi/notification-topics` lists every plugin's topics. Provide [`inbox.v1`](../../spec/capabilities/inbox.v1/openapi.yml) too: the shell's bell reads it.

### A notification channel

[`notify-channel.v1`](../../spec/capabilities/notify-channel.v1/openapi.yml) sends notifications somewhere, such as email or webhooks. The inbox hands you one delivery for each recipient, with the address filled in.

| Operation | Answer |
|---|---|
| `GET channel` | What you send to: email addresses, or named destinations. |
| `POST deliveries` | `202` once sent, also for an id you already sent. |
| `POST preview` | Optional: the message as you would send it, sending nothing. |

When a delivery fails, a `4xx` means never try again. `429` and `5xx` mean try later.

## Command-line sign-in

[`cli-login.v1`](../../spec/capabilities/cli-login.v1/openapi.yml) lets tools such as `kigumi auth login` sign a person in. One plugin provides it, usually the one that keeps API tokens. The result is an ordinary API token.

The tool calls `start`, `token` and `logout` [without a credential](capabilities.md#calls-without-sign-in). The page where the person approves is your own.

This gives out credentials, so follow all of these rules.

**Check the tool:**

- Take only PKCE `S256`, and compare `codeVerifier` in constant time.
- Take only `http` redirect addresses on a loopback host.
- Limit the logins waiting, from each address and in all (`429 rate_limited`).
- Answer `slow_down` to a tool that asks more often than `interval`.

**Protect the token:**

- Give it once, to the tool that proves the login is its own. Then forget the login.
- Also forget a login that was denied, expired, or ended by a wrong code (`invalid_grant`).
- On `logout`, end the token you were given and nothing else.

**Let the person decide:**

- Show where the login came from: `client.host`, the address, and the tool's `User-Agent`. Show the scopes it wants. People can then spot a login someone else sent them.
- Let them approve less than was asked, never more. No scopes at all means full access, so never answer that in place of some.
- Answer what they approved.
- Make nothing until they approve, with a `POST` from their own session and a CSRF check. Never a `GET`.

## Sign-ins

[`signin-observer.v1`](../../spec/capabilities/signin-observer.v1/openapi.yml) tells you each time someone signs in, and each time their session is confirmed. `catalog-source-signins` uses it to list the people who have signed in.

Core posts to `signins`; answer `204`.

- Only core calls it. Answer `403` when `X-Kigumi-Caller` is not `kigumi`.
- Core doesn't wait or try again. Treat what you learn as a cache that the next sign-in refreshes.
- Ignore an event older than one you have.

If you turn sign-ins into catalog `User` entities, annotate them `kigumi/managed-by: signin`. Core then doesn't count them as known users, so listing someone never lets them in.
