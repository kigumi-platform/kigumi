<!-- Made from spec/audit and the contracts' x-kigumi-audit-types, x-kigumi-audit and x-kigumi-audit-exempt by `go test -run TestAuditReference -update` in spec/. Edit those, not this file. -->

# Audit events

kigumi records who did what, to which resource, when, and how it ended, as audit events. This page lists every kind of event and every operation's part in the trail, for the people who review it: security teams, auditors and the owners of a SIEM.

- Each event is one JSON object, the same shape whoever wrote it.
- Each kind of event (its **type**) is declared by a contract: core's own start with `core.`, a capability's with the capability's name, such as `workflow.run.start`.
- An event holds only what its type allows. It never holds a secret, a password, a token or a request's body.
- Each writer chains its events by hash, so a removed, reordered or changed event is found.

## An event

```json
{
  "schemaVersion": 1,
  "id": "01JF5Q8Z3XK7M2B9R4T6V8W0YA",
  "time": "2026-12-13T09:30:00Z",
  "type": "workflow.run.start",
  "class": "api_activity",
  "outcome": "success",
  "severity": "low",
  "activity": "execute",
  "correlationId": "deploy-api-20261213-0930",
  "actor": {
    "type": "user",
    "sub": "user:default/alice",
    "groups": [
      "group:default/platform"
    ],
    "provider": "auth-oidc",
    "session": "9c1f0e7a2b4d6c8e",
    "credential": {
      "type": "session"
    },
    "via": [
      {
        "plugin": "workflows",
        "subject": "plugin:default/workflows"
      }
    ]
  },
  "resource": {
    "type": "entity",
    "kind": "Workflow",
    "namespace": "default",
    "name": "deploy-api",
    "owner": "group:default/platform"
  },
  "source": {
    "ip": "192.0.2.0",
    "userAgent": "Mozilla/5.0"
  },
  "request": {
    "id": "b7c2d1",
    "traceId": "4bf92f3577b34da6a3ce929d0e0e4736",
    "method": "POST",
    "route": "/_kigumi/cap/workflow.v1/workflows/{namespace}/{name}/runs",
    "status": 201,
    "durationMs": 184
  },
  "emitter": {
    "name": "core",
    "instance": "kigumi-0",
    "seq": 1842
  },
  "data": {
    "runId": "deploy-api-20261213-0930"
  },
  "prevHash": "sha256:5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e",
  "hash": "sha256:d09bf80375c20586a94584a863c92a9b03ea8144ac817e14c3b405659d1b0d04"
}
```

## Fields

The JSON Schema of an event is `event.schema.json` in [`spec/audit`](../spec/audit); this table is made from it. A nested field is required when its parent is there. Each field maps to an attribute of the [Open Cybersecurity Schema Framework](https://schema.ocsf.io) (OCSF), so a SIEM can map events one to one.

| Field | Type | Required | What it is | OCSF |
|---|---|---|---|---|
| `activity` | enum |  | What the action does to its resource, as the type declares. | `activity_id` |
| `actor` | object | yes | Who acted, and the chain of plugins the action came through. | `actor` |
| `actor.credential` | object |  | What the actor proved who they are with. | `actor.session` |
| `actor.credential.id` | string |  | Such as a token's id, never its secret. At most 128 characters. | `actor.session.credential_uid` |
| `actor.credential.type` | enum | yes | The kind of credential. | `auth_protocol` |
| `actor.federation` | object |  | The CI platform's token a service account's was exchanged for. | `actor.idp` |
| `actor.federation.issuer` | string | yes | The CI platform's token issuer. At most 512 characters. | `actor.idp.uid` |
| `actor.federation.jti` | string |  | The id of the CI platform's token. At most 256 characters. | `actor.session.uuid` |
| `actor.federation.subject` | string | yes | The subject of the CI platform's token, such as a repository's pipeline. At most 512 characters. | `actor.user.credential_uid` |
| `actor.groups` | array of string |  | The groups the actor was in when they acted. At most 256. | `actor.user.groups` |
| `actor.provider` | string |  | The auth plugin that signed the actor in. At most 128 characters. | `actor.idp.name` |
| `actor.session` | string |  | The session's id, never its token. At most 128 characters. | `actor.session.uid` |
| `actor.sub` | string |  | Such as user:default/alice. At most 512 characters. | `actor.user.uid` |
| `actor.type` | enum | yes | The kind of actor. | `actor.user.type` |
| `actor.via` | array of object |  | The plugins the action came through, the first the actor called first. At most 16. | `actor.invoked_by` |
| `actor.via.plugin` | string | yes | The plugin's name. At most 128 characters. | `actor.invoked_by` |
| `actor.via.subject` | string |  | The identity the plugin acted as. At most 512 characters. | `unmapped.kigumi.actor.via` |
| `actor.withheld` | array of string |  | Permissions held back from the acting plugin. At most 256. | `unmapped.kigumi.actor.withheld` |
| `changes` | array of object |  | The fields the action changed, as the type declares them. At most 50. | `unmapped.kigumi.changes` |
| `changes.field` | string | yes | The field that changed, dotted for a nested one. At most 128 characters. | `unmapped.kigumi.changes.field` |
| `changes.from` | string, integer, boolean or null, or an array of them |  | Its value before; absent when the field was added. | `unmapped.kigumi.changes.from` |
| `changes.redacted` | `true` |  | The field is sensitive: its values are left out. | `unmapped.kigumi.changes.redacted` |
| `changes.to` | string, integer, boolean or null, or an array of them |  | Its value after; absent when the field was removed. | `unmapped.kigumi.changes.to` |
| `changes.truncated` | `true` |  | The values were too long to keep. | `unmapped.kigumi.changes.truncated` |
| `class` | enum | yes | What the type is about. Written as an OCSF class in OCSF output. | `class_uid` |
| `correlationId` | string |  | Ties the events of one action that spans requests. Matches `^[A-Za-z0-9._:~/-]{1,256}$`. | `metadata.correlation_uid` |
| `data` | object |  | What the type's schema allows. | `unmapped.kigumi.data` |
| `emitter` | object | yes | Who wrote the event. | `metadata.product` |
| `emitter.instance` | string | yes | The replica. At most 128 characters. | `metadata.product.uid` |
| `emitter.name` | string | yes | core, or a plugin's name. At most 64 characters. | `metadata.product.feature.name` |
| `emitter.reporter` | string |  | The plugin that reported the event for the emitter to write; absent for the emitter's own. At most 64 characters. | `api.service.name` |
| `emitter.seq` | integer | yes | The emitter's count of events, without gaps. | `metadata.sequence` |
| `hash` | string | yes | sha256: and the hex SHA-256 of the event's canonical JSON (RFC 8785) without this field. Matches `^sha256:[0-9a-f]{64}$`. | `unmapped.kigumi.hash` |
| `id` | string | yes | A ULID: unique, sorting by time. Matches `^[0-9A-HJKMNP-TV-Z]{26}$`. | `metadata.uid` |
| `outcome` | enum | yes | How the action ended. Denied means refused before it was tried, such as for want of a permission. | `status_id` |
| `prevHash` | empty or string | yes | The hash of the emitter's event before this one, empty for its first. | `unmapped.kigumi.prevHash` |
| `reason` | string |  | Why it was denied or failed, such as permission_denied. At most 64 characters. | `status_code` |
| `request` | object |  | The request the action was made in. | `http_request` |
| `request.durationMs` | integer |  | How long answering took, in milliseconds. | `duration` |
| `request.id` | string |  | The request's X-Request-Id. At most 128 characters. | `http_request.uid` |
| `request.method` | string |  | The HTTP method. At most 16 characters. | `http_request.http_method` |
| `request.route` | string |  | The route pattern, never a path with ids or a query. At most 256 characters. | `http_request.url.path` |
| `request.status` | integer |  | The HTTP status of the answer. | `unmapped.kigumi.request.status` |
| `request.traceId` | string |  | The W3C trace id, to find the request's spans. Matches `^[0-9a-f]{32}$`. | `unmapped.kigumi.request.traceId` |
| `resource` | object |  | What was acted on. | `resources` |
| `resource.id` | string |  | The id of a resource that is not an entity, such as a run's or a token's. At most 256 characters. | `resources.uid` |
| `resource.kind` | string |  | A catalog entity's kind. At most 128 characters. | `resources.labels` |
| `resource.name` | string |  | A catalog entity's name. At most 256 characters. | `resources.name` |
| `resource.namespace` | string |  | A catalog entity's namespace. At most 128 characters. | `resources.namespace` |
| `resource.owner` | string |  | The resource's owner when the action was taken, an entity ref. At most 512 characters. | `resources.owner.uid` |
| `resource.type` | string | yes | Such as entity, plugin, session or run. At most 64 characters. | `resources.type` |
| `schemaVersion` | `1` | yes | The version of this shape. Fields are only added, so a reader of version 1 reads any later event. | `unmapped.kigumi.schemaVersion` |
| `severity` | enum | yes | How much the event matters, the type's or raised for this event, such as for a denial. | `severity_id` |
| `source` | object |  | Where the request came from, as far as core can tell. | `src_endpoint` |
| `source.ip` | string |  | The client's address, shortened or left out as kigumi.yml says. At most 64 characters. | `src_endpoint.ip` |
| `source.userAgent` | string |  | The client's User-Agent. At most 512 characters. | `http_request.user_agent` |
| `time` | RFC 3339 time | yes | When the action ended, UTC. | `time` |
| `type` | string | yes | The kind of event, as a contract or plugin declares it, such as workflow.run.start. At most 128 characters. | `metadata.event_code` |

Values:

- **class**: `authentication`, `authorization`, `account_change`, `entity_management`, `api_activity`, `config_change`.
- **activity**: `create`, `read`, `update`, `delete`, `execute`, `logon`, `logoff`, `other`. Each type declares its activity; events written before types did have none.
- **outcome**: `success`, `failure`, `denied`. Denied means refused before it was tried, such as for want of a permission.
- **severity**: `info`, `low`, `medium`, `high`, `critical`. A writer may raise a type's severity for one event, such as for a denial.
- **actor.type**: `user`, `serviceaccount`, `plugin`, `anonymous`, `system`.
- **actor.credential.type**: `session`, `token`, `cli`, `federation`, `plugin`.

## OCSF output

Exports and sinks can write events as [OCSF](https://schema.ocsf.io) 1.1.0 events instead (format `ocsf`). They are valid in later 1.x versions too. Each event's class is written as:

| class | OCSF class | Activities |
|---|---|---|
| `authentication` | Authentication (3002) | logon: 1 Logon, logoff: 2 Logoff, others: 99 Other |
| `authorization` | API Activity (6003) | create: 1 Create, read: 2 Read, update: 3 Update, delete: 4 Delete, others: 99 Other |
| `account_change` | Account Change (3001) | create: 1 Create, delete: 6 Delete, others: 99 Other |
| `entity_management` | API Activity (6003) | create: 1 Create, read: 2 Read, update: 3 Update, delete: 4 Delete, others: 99 Other |
| `api_activity` | API Activity (6003) | create: 1 Create, read: 2 Read, update: 3 Update, delete: 4 Delete, others: 99 Other |
| `config_change` | API Activity (6003) | create: 1 Create, read: 2 Read, update: 3 Update, delete: 4 Delete, others: 99 Other |

Permission decisions, entity changes and changes to kigumi's configuration are API Activity. It holds who acted, the operation, what it was done to and how it ended in every OCSF version; the closer OCSF classes have no actor in 1.1. A class kigumi adds later is written as API Activity by sinks and exports that do not know it yet.

- **type_uid** is the OCSF class times 100 plus the activity.
- **severity_id**: info 1, low 2, medium 3, high 4, critical 5.
- **status_id**: success 1, else 2 (Failure); a denial also has `status_detail` denied, and `reason` is `status_code`.
- **api.operation** and **metadata.event_code** are the event's `type`, so searches by type work as they do here.
- **unmapped.kigumi** is the event whole, as it was signed. Its `hash` still holds, so a copy in a SIEM can be checked against the log.

## The hash chain

Each writer (`emitter.name` on one replica, `emitter.instance`) numbers its events from 1 (`emitter.seq`) and chains them:

1. `prevHash` is the `hash` of the writer's event before it, or empty for its first.
2. `hash` is `sha256:` and the hex SHA-256 of the event's canonical JSON ([RFC 8785](https://www.rfc-editor.org/rfc/rfc8785)) without its `hash` field.

An edited event no longer matches its hash. A removed or reordered one leaves a gap in `seq` and a `prevHash` that does not match. Events hold integers only, never fractions, so their canonical JSON is the same everywhere.

## Changes

An event of a type that declares changes may list the fields the action changed, with their values before (`from`) and after (`to`):

```json
"changes": [
  { "field": "paused", "from": false, "to": true },
  { "field": "spec.secretRef", "redacted": true }
]
```

- Only the fields the type declares appear; core refuses an event with others.
- A field the type marks sensitive, or one named like a secret, keeps no values: `redacted` says it changed.
- Values are strings, integers, booleans, null or arrays of them. One longer than 1024 bytes as JSON is left out, and `truncated` says so.
- An event lists at most 50 changes.

## How the shape changes

The event's shape only grows, so a SIEM, a sink or a script written today keeps working:

- New fields are optional. A reader ignores fields it does not know.
- No field is renamed, removed or given another type, and no value of an enum is dropped.
- A type is never removed or renamed; one no longer written says so in its description.
- `schemaVersion` stays 1 for as long as this holds.

Tests hold kigumi to this: the schema and the list of types are compared with snapshots of what was published, and a field or type that disappears, or changes its type, fails them.

## Types

### `cdevents.v1`

#### `cdevents.event.create`

A tool or plugin sent events into kigumi, which were taken or refused, each.

- Class `api_activity`, activity `create`, severity `low`.
- Written by the capability's provider for `POST /_kigumi/cap/cdevents.v1/events`.

| Data | Type | What it is |
|---|---|---|
| `accepted` | array of string | The taken events, as `<entity> <type> <id>`, at most 100. |
| `duplicates` | integer | How many were heard before, so nothing new happened. |
| `refused` | object | How many were refused, by why. |

#### `cdevents.webhook.refuse`

Requests to an incoming webhook were refused, such as for a wrong signature or an address it doesn't allow, counted per incoming webhook and address each minute.

- Class `authentication`, activity `other`, severity `medium`.
- Written: Each minute in which an incoming webhook refused requests, one event for each incoming webhook and address.

| Data | Type | What it is |
|---|---|---|
| `address` | string | Where the requests came from. |
| `count` | integer | How many were refused in the minute. |
| `reason` | string | Why, such as a wrong signature. |
| `webhook` | string | The incoming webhook, a full entity ref; none for a path that names none. |

### `cli-login.v1`

#### `cli-login.token.issue`

A command-line login ended in a token, for the person who approved it.

- Class `authentication`, activity `create`, severity `medium`, resource `token`.
- Written by the capability's provider for `POST /_kigumi/cap/cli-login.v1/token`.

| Data | Type | What it is |
|---|---|---|
| `client` | string | The tool and host the person approved, such as kigumi on laptop-7. |
| `scopes` | array of string | The scopes the token holds. |

#### `cli-login.token.revoke`

A command-line tool ended the token it held, such as on kigumi logout.

- Class `authentication`, activity `delete`, severity `low`, resource `token`.
- Written by the capability's provider for `POST /_kigumi/cap/cli-login.v1/logout`.

### Core

#### `core.audit.checkpoint`

Core signed its audit log as it stands, so a change to the events before it is found.

- Class `api_activity`, activity `other`, severity `info`.
- Written: When the log opens and closes, after audit.checkpoint.every events and every audit.checkpoint.interval while events are written.

| Data | Type | What it is |
|---|---|---|
| `hash` | string | The hash of that event, empty for an empty log. |
| `keyId` | string | The id of the Ed25519 key that signed it. |
| `reason` | string | Why it was signed now: recover is the first write after writes failed. |
| `seq` | integer | The seq of the last event it signs, the one before it; 0 for an empty log. |
| `signature` | string | The base64 Ed25519 signature of the emitter, instance, seq and hash. |

#### `core.audit.hold.create`

Someone placed a legal hold: the events it covers are kept, in core's log and in the audit sinks, whatever their retention says, until it is released.

- Class `config_change`, activity `create`, severity `high`, resource `audit-hold`.
- Written by core for `POST /_kigumi/audit/holds`.

| Data | Type | What it is |
|---|---|---|
| `actor` | string | It covers the events of this actor. |
| `correlationId` | string | It covers the events of this action. |
| `from` | string | It covers the events from this time. |
| `id` | string | The hold's id. |
| `reason` | string | Why, as its placer wrote it, such as a case number. |
| `resource` | string | It covers the events on this resource, or on what it owned. |
| `reviewBy` | string | When its placer means to review whether it is still needed. |
| `to` | string | It covers the events before this time. |
| `type` | string | It covers the events of this type, or of the types this prefix ending in * names. |

#### `core.audit.hold.release`

Someone released a legal hold: the events it covered are deleted once past their retention, unless another hold covers them.

- Class `config_change`, activity `update`, severity `high`, resource `audit-hold`.
- Written by core for `POST /_kigumi/audit/holds/{id}/release`.

| Data | Type | What it is |
|---|---|---|
| `heldFor` | string | Why it had been placed. |
| `id` | string | The hold's id. |
| `reason` | string | Why it is released. |

#### `core.audit.prune`

Core deleted the oldest files of its audit log, past audit.retentionDays, so the chain now starts after them.

- Class `api_activity`, activity `delete`, severity `medium`.
- Written: Once the oldest files are past audit.retentionDays, every audit sink has taken their events, a checkpoint signs them and no legal hold covers any of their events. Written before the files are deleted.

| Data | Type | What it is |
|---|---|---|
| `bytes` | integer | How many bytes they held. |
| `files` | integer | How many files were deleted. |
| `fromSeq` | integer | The seq of the first event deleted. |
| `lastHash` | string | The hash of the last event deleted, the prevHash of the first one kept, so verify can tell the gap is this one. |
| `retentionDays` | integer | audit.retentionDays as it was set. |
| `toSeq` | integer | The seq of the last event deleted: the chain now starts at the one after it. |

#### `core.config.load`

Core read kigumi.yml, at start or on a reload, and what it changed: its security settings with their values, the others, which may hold secrets, only named.

- Class `config_change`, activity `update`, severity `medium`.
- Written: When core starts with kigumi.yml, and when it reloads it.

| Data | Type | What it is |
|---|---|---|
| `changed` | array of string | The top-level settings and plugins that changed since the last load, such as plugins.catalog. |
| `configHash` | string | The SHA-256 of kigumi.yml as read, before secrets are filled in. |
| `trustRoot` | array of string | The plugins core trusts to authenticate and decide permissions. |

| Changes | Values | What it is |
|---|---|---|
| any field | left out | A top-level setting or plugin that changed since the last load, such as plugins.catalog; its values may hold secrets, so they are left out. |
| `audit.checkpoint.every` | kept | Events between checkpoints. |
| `audit.checkpoint.interval` | kept | Time between checkpoints. |
| `audit.enabled` | kept | Whether core keeps an audit trail; unset is on. |
| `audit.maxSize` | kept | The most the log may hold. |
| `audit.onFailure` | kept | What an action does when its event cannot be recorded: refuse or continue. |
| `audit.retentionDays` | kept | Days the log keeps events; 0 is unset, the whole log kept. |
| `audit.sensitivePermissions` | kept | Permissions whose granted checks are recorded too. |
| `audit.sinks` | kept | The plugins core sends the log to, each with its maxDelay. |
| `audit.sourceIp` | kept | How much of a caller's address events hold. |
| `auth.credentials.ownerMaxIdle` | kept | How long a credential works while its owner is not seen. |
| `auth.credentials.ownerRefresh` | kept | How often core asks who a credential's owner is now. |
| `auth.sessions.idleTimeout` | kept | How long an unused session lasts. |
| `auth.sessions.maxAge` | kept | How long a session lasts at most. |
| `auth.sessions.maxPerUser` | kept | How many sessions a user may have. |
| `auth.sessions.recentSignIn` | kept | How long a sign-in counts as recent. |
| `auth.unknownUsers` | kept | What users: catalog does with a user who has no User entity. |
| `auth.users` | kept | Where users' groups and profile come from: auth or catalog. |
| `permissions.delegation` | kept | What a plugin takes for a person when nothing says: all or declared. |
| `permissions.pluginAccess` | kept | Whether the permission provider decides who may use each plugin. |
| `permissions.required` | kept | Whether core refuses to run without a permission provider. |
| `plugins.assumeServiceAccounts` | kept | The plugins that may assume the service accounts whose entities name them. |
| `plugins.exportEvents` | kept | The plugins that may hear every event that may leave kigumi, to deliver it outside. |
| `server.contractCheck` | kept | How core holds plugins to the contracts: off, warn or enforce. |
| `server.trustedProxies` | kept | The proxies whose X-Forwarded-For core believes. |

#### `core.config.reload`

Someone had core read kigumi.yml again. Other replicas of core that do it too record it as the system.

- Class `config_change`, activity `update`, severity `medium`.
- Written by core for `POST /_kigumi/config/reload`.

| Data | Type | What it is |
|---|---|---|
| `askedBy` | string | On a replica of core that another replica asked, who asked for it there. |
| `askedOn` | string | The replica of core that was asked first. Its event has the same correlationId. |
| `notDone` | array of string | The replicas of core that did not do it. |
| `othersAsked` | boolean | False when the database was unavailable, so the other replicas were not asked. |

#### `core.database.copy`

Someone copied a plugin's records between its SQLite file and PostgreSQL.

- Class `api_activity`, activity `create`, severity `high`, resource `plugin`.
- Written: After kigumi db copy, one for each plugin. Core records it when it next starts.

| Data | Type | What it is |
|---|---|---|
| `at` | string | When the command ended. |
| `engine` | string | The database they went to: sqlite or postgres. |
| `osUser` | string | The operating system user who ran the command. |
| `records` | integer | How many records. |
| `replaced` | boolean | Whether --replace allowed deleting the records that were there. |

#### `core.database.export`

Someone wrote a plugin's records to a file, password hashes and keys included.

- Class `api_activity`, activity `read`, severity `high`, resource `plugin`.
- Written: After kigumi db export, one for each plugin. Core records it within seconds, or when it next starts.

| Data | Type | What it is |
|---|---|---|
| `at` | string | When the command ended. |
| `engine` | string | The database they are in: sqlite or postgres. |
| `osUser` | string | The operating system user who ran the command. |
| `records` | integer | How many records. |

#### `core.database.import`

Someone put a plugin's records in its database from an export.

- Class `api_activity`, activity `update`, severity `high`, resource `plugin`.
- Written: After kigumi db import, one for each plugin. Core records it when it next starts.

| Data | Type | What it is |
|---|---|---|
| `at` | string | When the command ended. |
| `engine` | string | The database they went to: sqlite or postgres. |
| `osUser` | string | The operating system user who ran the command. |
| `records` | integer | How many records. |
| `replaced` | boolean | Whether --replace allowed deleting the records that were there. |

#### `core.database.migrate`

Someone brought the schema of a plugin's database up to date.

- Class `config_change`, activity `update`, severity `medium`, resource `plugin`.
- Written: After kigumi db migrate changed a schema, or failed to. Core records it within seconds, or when it next starts. A plugin that changes its schema as it starts writes none.

| Data | Type | What it is |
|---|---|---|
| `applied` | integer | How many schema changes ran. |
| `at` | string | When the command ended. |
| `engine` | string | The database: sqlite or postgres. |
| `osUser` | string | The operating system user who ran the command. |

#### `core.database.setup`

Someone made or removed a plugin's schema or logins in PostgreSQL.

- Class `config_change`, activity `update`, severity `medium`, resource `plugin`.
- Written: After kigumi db setup changed something. Core records it within seconds, or when it next starts. What core sets up itself, with database.adminUrlFile, writes none.

| Data | Type | What it is |
|---|---|---|
| `at` | string | When the command ended. |
| `created` | array of string | What was made. |
| `osUser` | string | The operating system user who ran the command. |
| `removed` | array of string | What was removed. |

#### `core.permission.check`

A permission was checked for an actor: every denial, and the grants of audit.sensitivePermissions. Checks asked together are one event per permission and answer.

- Class `authorization`, activity `other`, severity `low`.
- Written: When core, or a plugin through core, asks the permission provider whether an actor holds a permission, and it is denied or the permission is sensitive; the same decision once in 5 minutes. One check names its resource; checks asked together, as a list is filtered, say how many there were instead.

| Data | Type | What it is |
|---|---|---|
| `checks` | integer | How many checks of the permission, asked together, had this answer; absent for one check. |
| `permission` | string | The permission checked, such as workflow.run.start. |
| `provider` | string | The plugin that decided it. |

#### `core.plugin.access`

Core refused a plugin a call its manifest or kigumi.yml does not allow it.

- Class `authorization`, activity `other`, severity `medium`, resource `capability`.
- Written: When a plugin calls a capability, or core API, it did not declare or is not allowed, or asks for a permission it was withheld.

| Data | Type | What it is |
|---|---|---|
| `operation` | string | The operation it called, such as POST /entities/query. |

#### `core.plugin.restart`

Someone restarted a plugin. Other replicas of core that restart it too record it as the system.

- Class `api_activity`, activity `execute`, severity `medium`, resource `plugin`.
- Written by core for `POST /_kigumi/plugins/{name}/restart`.

| Data | Type | What it is |
|---|---|---|
| `askedBy` | string | On a replica of core that another replica asked, who asked for it there. |
| `askedOn` | string | The replica of core that was asked first. Its event has the same correlationId. |
| `notDone` | array of string | The replicas of core that did not do it. |
| `onlyNotReady` | boolean | True when only replicas where the plugin was not ready were to restart it. |
| `othersAsked` | boolean | False when the database was unavailable, so the other replicas were not asked. |
| `replicas` | array of string | The replicas of core that were asked to restart it, when several share a database. |

#### `core.preference.update`

Someone changed their own preferences, such as their time zone.

- Class `account_change`, activity `update`, severity `info`, resource `user`.
- Written by core for `PUT /_kigumi/me/preferences`.

| Data | Type | What it is |
|---|---|---|
| `theme` | string | Their theme now, light or dark; empty when it follows their device. |
| `timezone` | string | Their time zone now, an IANA name; empty when they cleared it. |

#### `core.serviceaccount.assume`

A plugin took a service account's identity, to call capabilities as it or to check what it may do.

- Class `authorization`, activity `logon`, severity `low`, resource `serviceaccount`.
- Written by core for `POST /_kigumi/service-identities`.

| Data | Type | What it is |
|---|---|---|
| `for` | string | The entity the identity is for, as the plugin said, such as the Workflow whose trigger starts a run. |

#### `core.session.end`

An auth plugin ended sessions because their sign-in ended at the identity provider.

- Class `authentication`, activity `logoff`, severity `low`.
- Written by core for `POST /_kigumi/sessions/end`.

| Data | Type | What it is |
|---|---|---|
| `ended` | integer | How many sessions ended. |

#### `core.session.expire`

A session ended by itself: past its lifetime, idle too long, or one of the user's oldest beyond auth.sessions.maxPerUser.

- Class `authentication`, activity `logoff`, severity `info`, resource `session`.
- Written: When core finds a session past its lifetime or its idle time, as the browser next uses it or as core sweeps old sessions, and when a sign-in ends a user's oldest.

| Data | Type | What it is |
|---|---|---|
| `reason` | string | Why it ended: lifetime, idle or limit. |

#### `core.session.revoke`

Someone ended one session, their own or, with core.sessions.manage, another user's.

- Class `authentication`, activity `logoff`, severity `low`, resource `session`.
- Written by core for `DELETE /_kigumi/sessions/{id}`.

#### `core.session.revoke_all`

Someone ended all of a user's sessions, such as when the user leaves.

- Class `account_change`, activity `logoff`, severity `medium`, resource `user`.
- Written by core for `DELETE /_kigumi/sessions`.

| Data | Type | What it is |
|---|---|---|
| `ended` | integer | How many sessions ended. |

#### `core.session.signin`

Someone signed in, or tried to, including signing in again for an action that asks for a recent sign-in.

- Class `authentication`, activity `logon`, severity `low`.
- Written by core for `GET /_kigumi/login/complete`.

| Data | Type | What it is |
|---|---|---|
| `reauth` | boolean | The user signed in again to prove a recent sign-in. |

#### `core.session.signout`

Someone signed out of this browser.

- Class `authentication`, activity `logoff`, severity `info`.
- Written by core for `POST /_kigumi/logout`.

### `registry.v1`

#### `registry.event.create`

A forwarder passed the registry plugin a registry's event, which it took or refused.

- Class `api_activity`, activity `create`, severity `low`.
- Written by the capability's provider for `POST /_kigumi/cap/registry.v1/registries/{registry}/events`.

| Data | Type | What it is |
|---|---|---|
| `duplicate` | boolean | The same push was heard before, so nothing new happened. |
| `event` | string | The event's id, when it was taken. |
| `reason` | string | Why it was refused. |
| `registry` | string | The registry, by its id in the registry plugin's configuration. |
| `repositories` | array of string | The Repositories the push was matched to, full refs. |

#### `registry.webhook.refuse`

Webhooks sent straight to kigumi were refused, such as for a wrong secret, counted per registry and address each minute.

- Class `authentication`, activity `other`, severity `medium`.
- Written: Each minute in which the registry plugin refused webhooks sent straight to it, one event for each registry and address.

| Data | Type | What it is |
|---|---|---|
| `address` | string | Where the webhooks came from. |
| `count` | integer | How many were refused in the minute. |
| `reason` | string | Why, such as a wrong secret. |
| `registry` | string | The registry, by its id in the registry plugin's configuration. |

### `scm.v1`

#### `scm.event.create`

A forwarder passed the scm plugin a git host's webhook, which it took or refused.

- Class `api_activity`, activity `create`, severity `low`.
- Written by the capability's provider for `POST /_kigumi/cap/scm.v1/hosts/{host}/events`.

| Data | Type | What it is |
|---|---|---|
| `duplicate` | boolean | The same change was heard before, so nothing new happened. |
| `event` | string | The event's id, when it was taken. |
| `host` | string | The git host, by its id in the scm plugin's configuration. |
| `reason` | string | Why it was refused, such as a body that is not the host's webhook. |
| `repositories` | array of string | The Repositories the change was matched to, full refs. |

#### `scm.status.create`

A commit status (a check) was reported to the git host on a Repository's commit.

- Class `api_activity`, activity `create`, severity `low`, resource `entity`.
- Written by core for `POST /_kigumi/cap/scm.v1/repositories/{namespace}/{name}/statuses`.

| Data | Type | What it is |
|---|---|---|
| `context` | string | What the status is called on the host. |
| `sha` | string | The commit. |
| `state` | string | pending, success, failure or error. |

#### `scm.webhook.refuse`

Webhooks sent straight to kigumi were refused, such as for a wrong signature, counted per host and address each minute.

- Class `authentication`, activity `other`, severity `medium`.
- Written: Each minute in which the scm plugin refused webhooks sent straight to it, one event for each host and address, so a flood of them is one event a minute.

| Data | Type | What it is |
|---|---|---|
| `address` | string | Where the webhooks came from. |
| `count` | integer | How many were refused in the minute. |
| `host` | string | The git host, by its id in the scm plugin's configuration. |
| `reason` | string | Why, such as a wrong signature or an address the host's allowedAddresses leave out. |

### `secrets.v1`

#### `secrets.secret.discover`

Someone listed a SecretStore's folder, looked up a secret in it or saw the secrets an entity names there, or was refused.

- Class `api_activity`, activity `read`, severity `low`, resource `entity`.
- Written by the capability's provider for `GET /_kigumi/cap/secrets.v1/secrets`.

| Data | Type | What it is |
|---|---|---|
| `entity` | string | The entity whose secrets they looked at. |
| `path` | string | The folder, under the store's path. |
| `reason` | string | Why it was refused. |

### `security-source.v1`

#### `security-source.webhook.refuse`

Webhooks of a security tool were refused, such as for a wrong secret, counted per tool and address each minute.

- Class `authentication`, activity `other`, severity `medium`.
- Written: Each minute in which a provider refused webhooks sent to it, one event for each tool and address.

| Data | Type | What it is |
|---|---|---|
| `address` | string | Where the webhooks came from. |
| `count` | integer | How many were refused in the minute. |
| `reason` | string | Why, such as a wrong secret. |
| `tool` | string | The tool, by its id in the provider's configuration. |

### `token-exchange.v1`

#### `token-exchange.token.exchange`

A CI platform's token was exchanged for a service account's, or refused.

- Class `authentication`, activity `logon`, severity `medium`, resource `serviceaccount`.
- Written by the capability's provider for `POST /_kigumi/cap/token-exchange.v1/exchange`.

| Data | Type | What it is |
|---|---|---|
| `rule` | string | The federation rule of the account that matched. |

### `workflow.v1`

#### `workflow.run.act`

Someone stopped, cancelled, retried, ran again or deleted a run.

- Class `api_activity`, activity `update`, severity `low`, resource `run`.
- Written by core for `POST /_kigumi/cap/workflow.v1/runs/{id}/actions`.
  Its `correlationId` is `$path.id`.

| Data | Type | What it is |
|---|---|---|
| `action` | string | What they did: stop, cancel, retry, rerun or delete. |
| `entity` | string | The Workflow the run belongs to. |

#### `workflow.run.decide`

Someone approved or rejected a run's step that waited for a person.

- Class `api_activity`, activity `update`, severity `medium`, resource `run`.
- Written by core for `POST /_kigumi/cap/workflow.v1/runs/{id}/waits/{step}`.
  Its `correlationId` is `$path.id`.

| Data | Type | What it is |
|---|---|---|
| `decision` | string | approve or reject. |
| `entity` | string | The entity the run was seen through. |
| `reason` | string | Why, as the person gave it. |
| `step` | string | The waiting step's id. |

#### `workflow.run.start`

Someone, or a trigger, started a run of a Workflow.

- Class `api_activity`, activity `execute`, severity `low`, resource `entity`.
- Written by core for `POST /_kigumi/cap/workflow.v1/workflows/{namespace}/{name}/runs`.
  Its `correlationId` is `$response.runId`.

| Data | Type | What it is |
|---|---|---|
| `cause` | string | The id of the event that started it, such as the scm.v1 event of a push. |
| `runId` | string | The run's id. |
| `trigger` | string | The Workflow's trigger that started it, by name, for a run a repository change started. |

## Operations not audited

Every operation that changes something is audited, or says here why not.

| Operation | Why not |
|---|---|
| `POST /_kigumi/cap/audit-sink.v1/events` | Core sends events its log already holds; sending them is not an action of its own. |
| `POST /_kigumi/cap/auth.v1/authenticate` | Core asks the auth plugin to check credentials during a sign-in; core.session.signin records how the sign-in ended. |
| `POST /_kigumi/cap/auth.v1/logout` | Core tells the auth plugin of a sign-out; core.session.signout or core.session.revoke records it. |
| `POST /_kigumi/cap/auth.v1/session` | Asks whether a session the auth plugin keeps is still valid; it changes nothing. |
| `POST /_kigumi/cap/auth.v1/user` | Reads a user's identity; it changes nothing. |
| `POST /_kigumi/cap/catalog.v1/check` | Checks entity files before someone commits them; it reads and changes nothing. |
| `POST /_kigumi/cap/catalog.v1/entities/query` | A query sent as a POST for its size; it reads entities and changes nothing. |
| `POST /_kigumi/cap/catalog.v1/repositories/lookup` | A lookup sent as a POST for the size of its paths; it reads entities and changes nothing. |
| `POST /_kigumi/cap/cdevents.v1/hooks/{namespace}/{name}` | A tool's own delivery, sent on as the incoming webhook's service account: refused deliveries are counted as cdevents.webhook.refuse, and the events it makes name their incoming webhook (via).
 |
| `POST /_kigumi/cap/cli-login.v1/start` | Starts a login a person must still approve; cli-login.token.issue records the token it ends in. |
| `POST /_kigumi/audit` | Plugins report audit events here; each event it takes is itself recorded. |
| `POST /_kigumi/events` | Plugins publish hints that something changed; the change itself is audited where it was made. |
| `POST /_kigumi/login/tickets` | The auth plugin hands core a sign-in it made; core.session.signin records it as the browser completes it. |
| `POST /_kigumi/telemetry/browser/v1/{signal}` | Browsers send their telemetry, which changes nothing. |
| `POST /_kigumi/cap/diagram.v1/render` | Draws a diagram from its source; it changes nothing. |
| `POST /_kigumi/cap/entity-defaults.v1/defaults` | Works out the defaults of entities a source read; it changes nothing itself. |
| `DELETE /_kigumi/cap/entity-status.v1/entities/{kind}/{namespace}/{name}` | Plugins clear the status they reported; it is not a change anyone made to the entity. |
| `PUT /_kigumi/cap/entity-status.v1/entities/{kind}/{namespace}/{name}` | Plugins report the status they observe, often many times a minute; it is not a change anyone made to the entity. |
| `POST /_kigumi/cap/entity-validator.v1/validate` | Checks entities against rules; it changes nothing. |
| `POST /_kigumi/cap/fact-source.v1/facts/query` | A read sent as a POST for its size; it changes nothing. |
| `POST /_kigumi/cap/inbox.v1/inbox/dismiss` | A user dismisses their own notifications; it is theirs alone and changes nothing shared. |
| `POST /_kigumi/cap/inbox.v1/inbox/read` | A user marks their own notifications read; it is theirs alone and changes nothing shared. |
| `POST /_kigumi/cap/notify-channel.v1/deliveries` | The notifications plugin hands a channel a notification to deliver; the channel's metrics count deliveries. |
| `POST /_kigumi/cap/notify-channel.v1/preview` | Shows how a notification would look, without sending it. |
| `POST /_kigumi/cap/notify.v1/notifications` | Plugins send notifications of what happened, which is audited where it happened. |
| `POST /_kigumi/cap/permission.v1/authorize` | Decides permission checks; core records them as core.permission.check. |
| `PUT /_kigumi/config` | Core pushes each plugin its settings from kigumi.yml; core.config.load records the configuration they come from. |
| `POST /_kigumi/cap/registry.v1/images/relate` | A read sent as a POST for its size; it changes nothing. |
| `POST /_kigumi/cap/registry.v1/images/resolve` | A read sent as a POST for its size; it changes nothing. |
| `POST /_kigumi/cap/registry.v1/registries/{registry}/hooks` | The registry's own delivery: a run it starts is audited as workflow.run.start, and refused deliveries are counted as registry.webhook.refuse.
 |
| `POST /_kigumi/cap/scm.v1/hosts/{host}/hooks` | The git host's own delivery: a run it starts is audited as workflow.run.start, and refused deliveries are counted as scm.webhook.refuse.
 |
| `POST /_kigumi/cap/secret-store.v1/check` | Checks proposed SecretStores against the connection's limits; it changes nothing and asks no backend. |
| `POST /_kigumi/cap/secret-store.v1/locations` | A read sent as a POST for its size; it answers where secrets are kept, never a value. |
| `POST /_kigumi/cap/secret-store.v1/lookup` | A read sent as a POST for its size; it answers names and dates, never a value. |
| `POST /_kigumi/cap/security-source.v1/findings/query` | A read sent as a POST for its size; it changes nothing. |
| `POST /_kigumi/cap/security-source.v1/tools/{tool}/hooks` | The tool's own hint that it scanned something, which changes nothing in kigumi. Refused ones are counted as security-source.webhook.refuse.
 |
| `POST /_kigumi/cap/signin-observer.v1/signins` | Core tells observers of a sign-in that core.session.signin already records. |
| `POST /_kigumi/cap/software-source.v1/software/query` | A read sent as a POST for its size; it changes nothing. |
