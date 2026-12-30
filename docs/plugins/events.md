# Events

An event tells others that something changed, so they can react at once instead of asking every few seconds. Core passes events between plugins and to browsers.

**An event is a hint.** It says "look again", not what the new state is. Whoever hears it asks the owner, who checks their access as usual. A lost, repeated or late event then does no harm.

For something that must happen exactly once, make an API call instead. `notify.v1` with a `dedupeKey` is one.

## Publish

Declare the event type:

```yaml
events:
  publishes:
    - type: hello.greeting.changed.v1
      description: A greeting changed
      schema:
        type: object
        properties: { id: { type: string } }
```

Save the change first, then publish:

```http
POST {KIGUMI_CORE}/_kigumi/events
Authorization: Bearer <your token>

{"events": [{"type": "hello.greeting.changed.v1", "subject": "greeting:default/hi", "data": {"id": "hi"}}]}
```

Core answers `202`. It fills in `source` with your name, `id` and `time` when you leave them out, and a `resourceversion` that only goes up.

- **Names:** `<your plugin>.<words>.v<N>`. A change that breaks readers is a new version. Keep publishing the old one until they have moved.
- **Data:** at most 16 KiB, and it must match your `schema`. Without a schema, an event carries no data.
- **Batches:** up to 500 events, all or none.
- **Limits:** at most 32 types. Too many events is `429` with `Retry-After` (`server.events.publishRate`).
- **Not declared:** `403 event_type_not_declared`.

Don't let publishing hold up the change itself. If it fails, watchers catch up the next time they list.

### Types that belong to a contract

Some capabilities declare event types (`x-kigumi-events`), such as `workflow.run.changed.v1` of `workflow.v1`. Every provider publishes the same type, and a watcher subscribes once to hear them all. `source` says which one it was.

Name them in your manifest. Only a provider of the capability can:

```yaml
events:
  provides: [workflow.run.changed.v1]
```

Use your own types for what is only yours, such as updates for your own pages.

### Events for browsers

With `visibility: browser`, the people an event names hear it in their open pages. Name them in `to`, with full refs of users, groups or service accounts.

Browsers get the event without `data`. They do see its other fields, such as the subject. So put nothing there that the subject's page would not show. Pages listen with `shell.events`.

## Watch

Say what you want to hear, at most 32 types. A prefix ends in `.*`:

```yaml
events:
  subscribes: [catalog.*]
```

To miss nothing, follow this order:

1. **Get the current position:** `GET /_kigumi/events?limit=0` answers a `resourceVersion`.
2. **List** the owner's state.
3. **Watch from that position:** `GET /_kigumi/events?watch=true&resourceVersion=<v>`. You get Server-Sent Events, with data. `types=` narrows them.
4. **After a disconnect,** watch again from the last version you had.
5. **On `410 gone`,** start again from step 1. Your position is too old, or core restarted without a database.

What to expect:

- Core ends every stream after about 10 minutes. Reconnect.
- Every 25 seconds a bookmark moves your position on, even when nothing happens.
- Handle each event so that doing it twice changes nothing. Several replicas of core can each report the same change of a plugin's status.
- List again from time to time anyway. Whatever you missed then fixes itself.

In Go, the SDK does this in two parts. `events.Informer` lists, watches, reconnects and lists again. `controller` handles each changed thing by its key, and tries again when that fails.

## Let events leave kigumi

Operators can send events to outside tools, through a plugin they allow to export (`plugins[].exportEvents`). `notify-webhook` is one: teams choose events with an `EventSubscription`. Only types marked with `export` go out:

```yaml
permissions:
  - name: hello.greeting.read
    description: See a greeting
    resource: catalog-entity
events:
  publishes:
    - type: hello.greeting.changed.v1
      description: A greeting changed; subject is its entity
      schema: { type: object, properties: { editors: { type: array, items: { type: string } } } }
      export:
        entities: subject
        refs: [data.editors]
        permission: hello.greeting.read
```

| Field | Meaning |
|---|---|
| `entities` | What the event is about: `subject`, or `data.<field>` with one ref or a list. |
| `refs` | Other refs in the data. |
| `permission` | What a receiver must hold on one of the entities. Default: `catalog.entity.read`. |

`permission` is your own or a contract's, checked on catalog entities.

**What a receiver gets:** the event, if it holds the permission. Refs it can't read are left out. **All other data goes out as it is,** so mark a type only when its data is fine for everyone with that permission.

Entities and refs must be full refs, such as `component:default/receipts`; core answers `400` to any other. An event about no entity is taken but never delivered. Subscribers are told to read their state again instead.

Contracts mark their types the same way. These can leave today:

- the catalog's entity changes
- `workflow.run.changed.v1`
- `deployment-source.deployment.changed.v1`
- `scorecard.result.changed.v1`
- `scm.*`, `registry.push.v1` and `cdevents.*`

An exporting plugin watches with `exportable=true`. It gets every event of these types with data, without subscribing. Any other caller gets `403`.

## See what is going on

- **`kigumi events watch`** shows your events as they happen, or every event with `--all`.
- **`kigumi events types`,** or `GET /_kigumi/event-types`, lists every type with its schema, subscribers and `export`.
- **`GET /_kigumi/events/watchers`** shows who watches and how far behind they are.
- **`kigumi_events_*`** metrics count events, refusals, watchers and lag.

People need `core.events.watch` for the types, the watchers and every event (`all=true`).

Core keeps only recent events (`server.events`), so they are not a record of what happened. Use [audit events](audit.md) for that.
