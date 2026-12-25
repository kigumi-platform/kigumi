# Permissions

Your plugin asks whether someone can do something. A permission plugin, such as `permission-rbac`, answers from the operator's policies.

## Check a permission

Declare your permissions, and use `permission.v1` when it is installed:

```yaml
optional: [permission.v1]
permissions:
  - name: hello.greetings.read
    description: See the greetings
  - name: hello.greetings.manage
    description: Change the greetings everyone sees
    implies: [hello.greetings.read]
```

Then ask, with the identity of the person. In Go:

```go
az := &authz.Client{Core: os.Getenv("KIGUMI_CORE"), Token: os.Getenv("KIGUMI_TOKEN")}
ok, err := az.Allowed(ctx, r.Header.Get("X-Kigumi-Identity"), authz.Check{Permission: "hello.greetings.manage"})
if err != nil || !ok {
	// 403
}
```

In other languages, see the [contract](../../spec/capabilities/permission.v1/openapi.yml). If the check fails, refuse.

### Checks about an entity

Name the catalog entity by its ref, as the check's resource or as `{"ref": "component:default/receipts"}` in its context. You don't have to read it first: the permission plugin reads it itself.

To read an entity in full for your own use, ask `catalog.v1` with `full=true`. The catalog answers all of it or `403 incomplete`. A plain read leaves out what you can't see.

## Name a permission

A name is `<plugin>.<resource>.<verb>`, such as `notifications.admin.silences.read`. Build it from the plugin's configured name, so that a second instance gets its own.

The verbs are `read`, `discover`, `create`, `update`, `delete`, `manage`, `start`, `stop` and `use`.

- **`implies`:** what holding it also gives, such as `read` for `manage`. Name only your own permissions on the same resource, and no circles.
- **`resource`:** the type it is checked on, such as `catalog-entity`. Leave it out for a permission that is about nothing in particular.

You can declare at most 64. Names that start with `core.` or `plugin.` are core's.

## Permissions of a contract

Some permissions mean the same for every provider of a capability, so the contract declares them (`x-kigumi-permissions`):

- `workflow.run.start` of `workflow.v1`
- `catalog.entity.read` of `catalog.v1`
- `deployment-source.history.read` of `deployment-source.v1`

One policy then covers every workflow engine. Providers check these without declaring them. A manifest that declares one, or one named for another plugin, doesn't load.

## Mistakes fail closed

`GET /_kigumi/permissions` lists every permission there is. Core denies a check of any other, whatever the policies allow:

```json
{"allow": false, "reason": "undeclared-permission"}
```

Core logs it and counts it in `kigumi_permission_undeclared_total`, so you notice a typo.

## Delegation

When you forward a person's identity, the provider acts for that person. `delegation` says what you need to do for them, as an app asks for scopes:

```yaml
requires: [catalog.v1, workflow.v1]
delegation:
  catalog.v1: [catalog.entity.read, catalog.entity.discover]
  workflow.v1: [workflow.run.read, workflow.log.read]
```

This plugin can show runs but can't start one, whatever the person can do. That limits the damage if the plugin is ever compromised.

- **Not listed permissions** are withheld. Every check of one is denied with the reason `withheld`, also in calls the provider makes further on.
- **Implied permissions** come with the ones you list.
- **An empty list** takes none.
- **A capability you leave out** keeps all its permissions. With `permissions.delegation: declared` in kigumi.yml, it gets none.

So list every capability you call for people, with what you need and no more. The status page shows what is withheld from each plugin, and `kigumi_permission_withheld_total` counts the denials.

Operators can narrow this with `plugins[].delegation`, never widen it.

Two limits:

- Delegation only takes away. The provider still checks the person's own rights.
- It covers the contract's permissions. The provider enforces its own ones itself.

What a plugin does [as itself](capabilities.md#who-you-call-as) is decided by the policies that name it.
