# Concepts

The ideas behind kigumi, each explained once. Read it top to bottom in five minutes, or come back for a word you don't know.

## Core and plugins

**Core** is one program, `kigumi`. It has no features of its own that people would notice. It starts plugins, sends each request to the right one, and tells that plugin who is asking.

A **plugin** is a separate program that adds one thing: sign-in, the catalog, workflows, the look of the pages. You list the ones you want in **`kigumi.yml`**. If a plugin crashes, core starts it again, and the others keep working.

## Capabilities

Plugins work together without knowing each other. A **capability** is a named contract, such as `catalog.v1` for reading the catalog. One plugin **provides** it, and others ask core for it by that name.

So you can swap a plugin for another that provides the same capability. The workflow page doesn't care whether Dagu or another engine runs the workflow: both provide `workflow.v1`.

When a plugin **requires** a capability that nobody provides, core shows it as `degraded` and names what is missing. The plugin joins in once a provider is there.

## The catalog

The **catalog** lists what your company runs. Each thing in it is an **entity**, described in a small YAML file:

```yaml
apiVersion: kigumi/v1
kind: Component
metadata:
  name: receipts
spec:
  type: service
  owner: dev
  system: shop
```

- The **kind** says what sort of thing it is. A `Component` is a piece of software, a `Group` is a team, and there are [more](catalog-entities.md#kinds).
- The **owner** is the group responsible for it. Much of kigumi follows ownership: who can read an entity, and who is told when something fails.
- A **ref** is an entity's address: `component:default/receipts` is the kind, the namespace and the name. Where the kind is clear, `receipts` is enough.
- A **namespace** keeps names apart. Without one, an entity is in `default`.
- A **relation** links two entities, such as `ownedBy` or `dependsOn`. The catalog makes relations from the fields you fill in. [How kinds connect](catalog-entities.md#how-kinds-connect) draws them.
- A **source** is a plugin that brings entities in, such as from git. The catalog merges all sources, and changes nothing in them.

A **selector** describes a set of entities, such as "production services of the shop domain". You meet selectors in settings, policies and workflows, always in [the same form](catalog-entities/selectors.md).

## Who is asking

Someone proves who they are with a **sign-in plugin**: a password, your company's single sign-on, or an API token. Core then gives each plugin a signed **identity** with every request. It holds who is asking and which groups they are in.

There are three kinds:

| Identity | Who it is | Example |
|---|---|---|
| `user:` | A person | `user:default/alice` |
| `serviceaccount:` | A machine, such as a pipeline, owned by a team | `serviceaccount:default/release-bot` |
| `plugin:` | A plugin acting for itself | `plugin:default/scm` |

## Permissions

A **permission** is one thing someone can do, such as `catalog.entity.read` or `workflow.run.start`. Plugins ask about permissions. A permission plugin, usually `permission-rbac`, answers from your **policies**:

- A **role** is a set of permissions.
- A **role binding** gives a role to people or groups, for everything or only for some entities.
- A **deny** rule always wins.

With a permission plugin, nothing is allowed until a policy allows it. Without one, everyone who can sign in can do everything.

You will also see **Limited** in the catalog. It marks an entity you can find but not read: you see its name and owner, so you know who to ask.

### Trust root

Three sorts of plugins decide who everyone is and what they can do: those for sign-in, permissions and the catalog. Together they are the **trust root**. You confirm each one with `trustRoot: true`, because a bad one could let anyone in.

## Workflows

A **Workflow** is a task that people start from a form, such as creating a service or restarting one. It is an entity too, so it has an owner and permissions.

An **engine**, such as Dagu, does the work. kigumi shows the form, checks who can start it, and shows the **run** with its logs. A **trigger** starts a run without anyone pressing a button, for example on a push.

## Events and the audit log

They sound alike, but serve different readers.

- An **event** tells plugins that something changed, such as an entity. It is a hint that keeps pages and plugins up to date. Losing one does no harm.
- An **audit event** records who did what, for the people who must answer that later. It goes to a log that shows if someone changed it.

## See also

- [Architecture](architecture.md): how these parts work together, in diagrams
- [Getting started](getting-started.md): meet most of them in a portal of your own
