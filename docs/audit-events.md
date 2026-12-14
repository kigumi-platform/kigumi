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
    "name": "deploy-api"
  },
  "source": {
    "ip": "192.0.2.0",
    "userAgent": "Mozilla/5.0"
  },
  "request": {
    "id": "b7c2d1",
    "traceId": "4bf92f3577b34da6a3ce929d0e0e4736",
    "method": "POST",
    "route": "/_kigumi/cap/workflow.v1/workflows/{namespace}/{name}/runs"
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
  "hash": "sha256:d90e78199cd5578096f02625db734b7ef1fedbd7c61e55cf533314638d1d0ac9"
}
```

## Fields

Each field maps to an attribute of the [Open Cybersecurity Schema Framework](https://schema.ocsf.io) (OCSF), so a SIEM can map events one to one.

| Field | OCSF |
|---|---|
| `actor` | `actor` |
| `actor.credential` | `actor.session` |
| `actor.credential.id` | `actor.session.credential_uid` |
| `actor.credential.type` | `auth_protocol` |
| `actor.federation` | `actor.idp` |
| `actor.federation.issuer` | `actor.idp.uid` |
| `actor.federation.jti` | `actor.session.uuid` |
| `actor.federation.subject` | `actor.user.credential_uid` |
| `actor.groups` | `actor.user.groups` |
| `actor.provider` | `actor.idp.name` |
| `actor.session` | `actor.session.uid` |
| `actor.sub` | `actor.user.uid` |
| `actor.type` | `actor.user.type` |
| `actor.via` | `actor.invoked_by` |
| `actor.via.plugin` | `actor.app_name` |
| `actor.via.subject` | `actor.app_uid` |
| `actor.withheld` | `unmapped.withheld` |
| `class` | `class_name` |
| `data` | `unmapped` |
| `emitter` | `metadata.product` |
| `emitter.instance` | `metadata.product.uid` |
| `emitter.name` | `metadata.product.name` |
| `emitter.reporter` | `metadata.reporter.name` |
| `emitter.seq` | `metadata.sequence` |
| `hash` | `unmapped.hash` |
| `id` | `metadata.uid` |
| `outcome` | `status` |
| `prevHash` | `unmapped.prev_hash` |
| `reason` | `status_code` |
| `request` | `http_request` |
| `request.id` | `http_request.uid` |
| `request.method` | `http_request.http_method` |
| `request.route` | `http_request.url.path` |
| `request.traceId` | `trace.uid` |
| `resource` | `resources` |
| `resource.id` | `resources.uid` |
| `resource.kind` | `resources.labels` |
| `resource.name` | `resources.name` |
| `resource.namespace` | `resources.namespace` |
| `resource.type` | `resources.type` |
| `schemaVersion` | `metadata.version` |
| `severity` | `severity` |
| `source` | `src_endpoint` |
| `source.ip` | `src_endpoint.ip` |
| `source.userAgent` | `http_request.user_agent` |
| `time` | `time` |
| `type` | `activity_name` |

Values:

- **class**: `authentication`, `authorization`, `account_change`, `entity_management`, `api_activity`, `config_change`.
- **outcome**: `success`, `failure`, `denied`. Denied means refused before it was tried, such as for want of a permission.
- **severity**: `info`, `low`, `medium`, `high`, `critical`. A writer may raise a type's severity for one event, such as for a denial.
- **actor.type**: `user`, `serviceaccount`, `plugin`, `anonymous`, `system`.
- **actor.credential.type**: `session`, `token`, `cli`, `federation`, `plugin`.

## The hash chain

Each writer (`emitter.name` on one replica, `emitter.instance`) numbers its events from 1 (`emitter.seq`) and chains them:

1. `prevHash` is the `hash` of the writer's event before it, or empty for its first.
2. `hash` is `sha256:` and the hex SHA-256 of the event's canonical JSON ([RFC 8785](https://www.rfc-editor.org/rfc/rfc8785)) without its `hash` field.

An edited event no longer matches its hash. A removed or reordered one leaves a gap in `seq` and a `prevHash` that does not match. Events hold integers only, never fractions, so their canonical JSON is the same everywhere.

## Types

### `cli-login.v1`

#### `cli-login.token.issue`

A command-line login ended in a token, for the person who approved it.

- Class `authentication`, severity `medium`, resource `token`.
- Written by the capability's provider for `POST /_kigumi/cap/cli-login.v1/token`.

| Data | Type | What it is |
|---|---|---|
| `client` | string | The tool and host the person approved, such as kigumi on laptop-7. |
| `scopes` | array of string | The scopes the token holds. |

#### `cli-login.token.revoke`

A command-line tool ended the token it held, such as on kigumi logout.

- Class `authentication`, severity `low`, resource `token`.
- Written by the capability's provider for `POST /_kigumi/cap/cli-login.v1/logout`.

### Core

#### `core.audit.checkpoint`

Core signed its audit log as it stands, so a change to the events before it is found.

- Class `api_activity`, severity `info`.
- Written: When the log opens and closes, after audit.checkpoint.every events and every audit.checkpoint.interval while events are written.

| Data | Type | What it is |
|---|---|---|
| `hash` | string | The hash of that event, empty for an empty log. |
| `keyId` | string | The id of the Ed25519 key that signed it. |
| `reason` | string | Why it was signed now: recover is the first write after writes failed. |
| `seq` | integer | The seq of the last event it signs, the one before it; 0 for an empty log. |
| `signature` | string | The base64 Ed25519 signature of the emitter, instance, seq and hash. |

#### `core.config.load`

Core read kigumi.yml, at start or on a reload, and what it changed.

- Class `config_change`, severity `medium`.
- Written: When core starts with kigumi.yml, and when it reloads it.

| Data | Type | What it is |
|---|---|---|
| `changed` | array of string | The top-level settings and plugins that changed since the last load, such as plugins.catalog. |
| `configHash` | string | The SHA-256 of kigumi.yml as read, before secrets are filled in. |
| `trustRoot` | array of string | The plugins core trusts to authenticate and decide permissions. |

#### `core.permission.check`

A permission was checked for an actor: every denial, and the grants of audit.sensitivePermissions. Checks asked together are one event per permission and answer.

- Class `authorization`, severity `low`.
- Written: When core, or a plugin through core, asks the permission provider whether an actor holds a permission, and it is denied or the permission is sensitive; the same decision once in 5 minutes. One check names its resource; checks asked together, as a list is filtered, say how many there were instead.

| Data | Type | What it is |
|---|---|---|
| `checks` | integer | How many checks of the permission, asked together, had this answer; absent for one check. |
| `permission` | string | The permission checked, such as workflow.run.start. |
| `provider` | string | The plugin that decided it. |

#### `core.plugin.access`

Core refused a plugin a call its manifest or kigumi.yml does not allow it.

- Class `authorization`, severity `medium`, resource `capability`.
- Written: When a plugin calls a capability, or core API, it did not declare or is not allowed, or asks for a permission it was withheld.

| Data | Type | What it is |
|---|---|---|
| `operation` | string | The operation it called, such as POST /entities/query. |

#### `core.plugin.restart`

Someone restarted a plugin.

- Class `api_activity`, severity `medium`, resource `plugin`.
- Written by core for `POST /_kigumi/plugins/{name}/restart`.

#### `core.serviceaccount.assume`

A plugin took a service account's identity, to call capabilities as it or to check what it may do.

- Class `authorization`, severity `low`, resource `serviceaccount`.
- Written by core for `POST /_kigumi/service-identities`.

#### `core.session.end`

An auth plugin ended sessions because their sign-in ended at the identity provider.

- Class `authentication`, severity `low`.
- Written by core for `POST /_kigumi/sessions/end`.

| Data | Type | What it is |
|---|---|---|
| `ended` | integer | How many sessions ended. |

#### `core.session.expire`

A session ended by itself: past its lifetime, idle too long, or one of the user's oldest beyond auth.sessions.maxPerUser.

- Class `authentication`, severity `info`, resource `session`.
- Written: When core finds a session past its lifetime or its idle time, as the browser next uses it or as core sweeps old sessions, and when a sign-in ends a user's oldest.

| Data | Type | What it is |
|---|---|---|
| `reason` | string | Why it ended: lifetime, idle or limit. |

#### `core.session.revoke`

Someone ended one session, their own or, with core.sessions.manage, another user's.

- Class `authentication`, severity `low`, resource `session`.
- Written by core for `DELETE /_kigumi/sessions/{id}`.

#### `core.session.revoke_all`

Someone ended all of a user's sessions, such as when the user leaves.

- Class `account_change`, severity `medium`, resource `user`.
- Written by core for `DELETE /_kigumi/sessions`.

| Data | Type | What it is |
|---|---|---|
| `ended` | integer | How many sessions ended. |

#### `core.session.signin`

Someone signed in, or tried to, including signing in again for an action that asks for a recent sign-in.

- Class `authentication`, severity `low`.
- Written by core for `GET /_kigumi/login/complete`.

| Data | Type | What it is |
|---|---|---|
| `reauth` | boolean | The user signed in again to prove a recent sign-in. |

#### `core.session.signout`

Someone signed out of this browser.

- Class `authentication`, severity `info`.
- Written by core for `POST /_kigumi/logout`.

### `token-exchange.v1`

#### `token-exchange.token.exchange`

A CI platform's token was exchanged for a service account's, or refused.

- Class `authentication`, severity `medium`, resource `serviceaccount`.
- Written by the capability's provider for `POST /_kigumi/cap/token-exchange.v1/exchange`.

| Data | Type | What it is |
|---|---|---|
| `rule` | string | The federation rule of the account that matched. |

### `workflow.v1`

#### `workflow.run.act`

Someone stopped, cancelled, retried, ran again or deleted a run.

- Class `api_activity`, severity `low`, resource `run`.
- Written by core for `POST /_kigumi/cap/workflow.v1/runs/{id}/actions`.

| Data | Type | What it is |
|---|---|---|
| `action` | string | What they did: stop, cancel, retry, rerun or delete. |
| `entity` | string | The Workflow the run belongs to. |

#### `workflow.run.start`

Someone, or a trigger, started a run of a Workflow.

- Class `api_activity`, severity `low`, resource `entity`.
- Written by core for `POST /_kigumi/cap/workflow.v1/workflows/{namespace}/{name}/runs`.

| Data | Type | What it is |
|---|---|---|
| `runId` | string | The run's id. |

#### `workflow.trigger.suspend`

Someone paused or resumed a Workflow's trigger, such as its schedule.

- Class `entity_management`, severity `medium`, resource `entity`.
- Written by core for `PUT /_kigumi/cap/workflow.v1/workflows/{namespace}/{name}/triggers/{id}/suspended`.

| Data | Type | What it is |
|---|---|---|
| `suspended` | boolean | True when paused, false when resumed. |
| `trigger` | string | The trigger's id. |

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
| `POST /_kigumi/cap/inbox.v1/inbox/dismiss` | A user dismisses their own notifications; it is theirs alone and changes nothing shared. |
| `POST /_kigumi/cap/inbox.v1/inbox/read` | A user marks their own notifications read; it is theirs alone and changes nothing shared. |
| `POST /_kigumi/cap/notify-channel.v1/deliveries` | The notifications plugin hands a channel a notification to deliver; the channel's metrics count deliveries. |
| `POST /_kigumi/cap/notify-channel.v1/preview` | Shows how a notification would look, without sending it. |
| `POST /_kigumi/cap/notify.v1/notifications` | Plugins send notifications of what happened, which is audited where it happened. |
| `POST /_kigumi/cap/permission.v1/authorize` | Decides permission checks; core records them as core.permission.check. |
| `PUT /_kigumi/config` | Core pushes each plugin its settings from kigumi.yml; core.config.load records the configuration they come from. |
| `POST /_kigumi/cap/signin-observer.v1/signins` | Core tells observers of a sign-in that core.session.signin already records. |
