# Recording audit events

The audit trail records who did what. Core records most of it for you: when a call it passes on changes something, the capability's contract says what to record. You record what only your plugin sees, such as a token it made.

[Audit events](../audit-events.md) lists every type and every field.

## Record an event

Declare the type in your manifest:

```yaml
audit:
  types:
    - type: auth-token.token.create
      description: An API token was made.
      class: authentication
      severity: medium
      activity: create
      resource: token
      schema:
        type: object
        additionalProperties: false
        properties:
          scopes: { type: array, items: { type: string }, description: The scopes it holds. }
```

Then post it to core:

```http
POST {KIGUMI_CORE}/_kigumi/audit
Authorization: Bearer <your token>

{"events": [{
  "type": "auth-token.token.create",
  "outcome": "success",
  "resource": {"type": "token", "id": "tok_7f3a"},
  "data": {"scopes": ["*:read"]},
  "correlationId": "tok_7f3a",
  "identity": "<the X-Kigumi-Identity of the request>",
  "requestId": "<its X-Request-Id>"
}]}
```

- **Who did it:** pass the `identity` core sent with the request. Core checks it and records that person. Without one, your plugin is the actor. You can't name anyone else.
- **What belongs together:** give events of one action the same `correlationId`, such as a run's id.
- **How it ended:** `status` and `durationMs` say how the request was answered.
- **Which types:** your own, which start with your plugin's name, and those of the capabilities you provide.

### When recording fails

`503 audit_unavailable` means the trail can't take events now.

- **The action must be recorded:** record first, and refuse the action on a `503`.
- **Otherwise:** try again later.

The Go SDK's `audit` package does both. A batch of up to 100 events is recorded whole or not at all. Each plugin can record 600 events a minute; past that, core answers `429` with `Retry-After`.

### Say what changed

A type can declare the fields it reports changes of:

```yaml
    - type: auth-token.token.rename
      description: An API token was renamed.
      class: account_change
      severity: low
      activity: update
      resource: token
      changes:
        name: { description: The token's name. }
```

The event then carries them:

```json
"changes": [{"field": "name", "from": "ci", "to": "ci-deploy"}]
```

Fill this in only when you know the old value. Core takes only declared fields. For a field marked `sensitive: true`, or named like a secret, it records that it changed but not the values.

## Choose a type

- **`activity`:** what happens to the resource: `create`, `read`, `update`, `delete`, `execute`, `logon`, `logoff` or `other`. Security tools match on it, for rules such as "every delete".
- **`schema`:** closed, with `additionalProperties: false`. No passwords, tokens, keys or cookies, only their ids.

## Audit in a contract

This part is for people who write contracts in `spec/`. Types are declared in `x-kigumi-audit-types` and named like permissions, such as `workflow.run.start`. Core's own start with `core.`.

Every operation that is not a `GET` must have one of these:

- **`x-kigumi-audit`:** the type it is recorded as.
- **`x-kigumi-audit-exempt`:** why it is not recorded.

```yaml
post:
  operationId: startRun
  x-kigumi-audit:
    type: workflow.run.start
    emitter: core
    resource: { type: entity, kind: Workflow, namespace: $path.namespace, name: $path.name }
    data: { runId: $body.id }
    correlation: $response.runId
```

- **`emitter`:** `core` records it as it passes the call on. With `provider`, the provider reports it.
- **Values:** a literal, or a top-level field of `$path`, `$query`, `$body` or `$response`.
- **`data`:** only fields the type's schema has.
- **`resource.owner`:** optional, the entity that owns the resource.

Tests in `spec/` fail when an operation has neither, when it names a field the call doesn't have, or when nothing records a type.
