<!-- Made from spec/catalog's schemas, examples/*.yaml and readme_test.go by `go test ./catalog -update` in spec/. Edit those, not this file. -->

# Entity selectors

Describes a set of catalog entities. Every field is optional, and an empty selector matches every entity.

- **Several fields** must all hold.
- **Several values in one field:** any of them is enough. The pairs of `labels`, `annotations` and `fields` are the exception: all must hold.
- **A field the entity has no value for** never matches, not even with `*`.
- **A pattern** is a glob over the whole value: `*` matches any run of characters, and nothing else is special.
- **Limits:** 50 values in a list and 256 characters in a string, unless the field gives its own. No other fields are allowed.

This one selects the production services written in Go:

```yaml
kinds: [component]
types: [service]
lifecycles: [production]
tags: [go]
```

You meet selectors in plugins' config (`match`), in a Workflow's `targets` and in the catalog's API. The schema is [selector.yml](../../spec/catalog/selector.yml), for YAML or JSON.

## Fields

| Field | Type | Description |
|---|---|---|
| `kinds` | list of kinds | Kinds the entity may be, such as `component` or `outgoingwebhook.notify.kigumi`. Matched exactly, in any letter case. |
| `types` | list of patterns | Patterns of `spec.type`, such as `service` or `web-*`. Letter case does not matter. |
| `lifecycles` | list of patterns | Patterns of `spec.lifecycle`, such as `production`. Letter case does not matter. |
| `tiers` | list of tiers | Tiers of the environment the entity is in. For an Environment, its own `tier`. Matched exactly. |
| `namespaces` | list of patterns | Patterns of the entity's namespace, such as `team-*`. Letter case matters. |
| `names` | list of patterns | Patterns of the entity's name, such as `payments-*`. Letter case matters. |
| `tags` | list of patterns | Patterns of the entity's tags, such as `go` or `pci-*`. One tag that matches one pattern is enough. Letter case matters. |
| `labels` | mapping of patterns | Label keys, each with the pattern its value must match, such as `env: prod*`. The entity needs every key. |
| `annotations` | mapping of patterns | Annotation keys, each with the pattern its value must match, such as `kigumi/created-by: user:*`. Matched as `labels` are. |
| `owners` | list of refs (`group`, `me`, `my-groups`) | Who owns the entity: the refs in its `ownedBy` relations. A ref without a kind is a group, and without a namespace is in `default`. |
| `systems` | list of refs (`system`) | Systems the entity is directly part of: the refs in its `partOf` relations. A ref without a kind is a system, and without a namespace is in `default`. |
| `environments` | list of refs (`environment`) | Environments the entity is in: the refs in its `inEnvironment` relations. A ref without a kind is an environment, and without a namespace is in `default`. |
| `within` | list of refs (any kind, named) | Entities that contain the entity, at any depth, such as `domain:commerce`. The entity itself does not match. |
| `relations` | list of mappings | Relations the entity must have, up to 50. Every item must hold. |
| `fields` | mapping of patterns | Paths into the entity, each with the pattern the value there must match, such as `spec.region: "eu-*"`. Up to 20. |
| `problems` | one of `none`, `no-errors` | `none` matches an entity without problems, `no-errors` one without problems of severity error. The catalog's validators find the problems. |
| `groupDepth` | integer | How many levels of parent groups `my-groups` also takes. At most 5. |
| `not` | list of selectors | Selectors that exclude: an entity that matches any of them does not match. Up to 20, and none may have a `not` of its own. |
| `filter` | CEL text | A CEL expression that must be true, for what the other fields can't express. It is applied to the entities they select. At most 2000 characters. |

**`kinds`**

A kind without a group is a built-in kind first, else the one loaded group's that has it, as in the catalog.

**`labels`**

`"*"` means any value, so the label only has to be there. Keys are matched exactly, and letter case matters in both.

**`owners`**

Two words stand for the user making the request:

- `me` is the user.
- `my-groups` is the groups they are a direct member of. `groupDepth` adds parent groups.

Both come from the caller's verified identity. When there is no user, a selector that uses them matches nothing.

For a group that is named me, write `group:default/me`.

**`systems`**

A subsystem of the system matches too, but not what is in the subsystem. Use `within` for that.

**`within`**

`domain:commerce` takes its subdomains, their systems and subsystems, the components in them, their subcomponents and every instance of them.

Three relations say what contains what:

- `partOf`, from `domain`, `system`, `subdomainOf`, `subsystemOf` and `subcomponentOf`
- `childOf`, from a group's `parent`
- `instanceOf`, from an Instance

Each ref names its kind. Without a namespace it is in `default`.

Only the catalog can follow the whole chain. Where the catalog is not asked, a selector with `within` matches nothing.

**`relations`**

An item holds when the entity has a relation of its `type`, such as `hasMember`, `dependsOn`, `memberOf` or `childOf`, to one of its `targets`.

**`fields`**

A path starts with `metadata` or `spec` and has dots between its parts.

The value may be text, a number or a boolean. It is matched as text, and letter case matters.

`"*"` means any value, so the field only has to be there.

Write patterns in quotes, so YAML does not read them as numbers or booleans.

**`groupDepth`**

0, the default, is only the groups the user is a direct member of. Each level is one `childOf` step up.

**`filter`**

It can use:

- `entity`: the entity as catalog.v1 answers it, with `apiVersion`, `kind`, `metadata`, `spec` and `relations`. It is what the user making the request may see, so a field that a closed catalog hides from them is missing.
- `user`: `{ref, groups}` of the verified caller, with the same groups as `my-groups`. It is `null` when there is no verified user, such as for a guest, so write `user != null && ...` where that matters.
- CEL's standard functions and strings extension, and kigumi's `ref` and `tier`. kigumi-plugins' guides/expressions.md lists them.

It fails closed. An entity is not selected when the expression fails for it, such as on a missing field, costs more than 10000, or doesn't give a bool. That is no error for the query.

An expression that does not compile, or whose type is not bool, is refused as an invalid selector.

You can use it in a file or a request's body, also in an entry of `not`. The query-string form of a selector has no filter, so that a link can't bring CEL.

Something that can't apply a filter, such as for lack of the user's view of the entity, refuses the selector.

### relations

Each item of `relations`:

| Field | Type | Description |
|---|---|---|
| `type` | text | The relation's type, such as `hasMember`. Matched exactly, with letter case. Required. |
| `targets` | list of full refs, `me` or `my-groups` | What the relation may point to, 1 to 50: full refs such as `user:default/alice`, or `me` or `my-groups` as in `owners`. Required. |

## Examples

Each of these is checked against the schema.

```yaml
kinds:
  - component
types:
  - service
lifecycles:
  - production
```

```yaml
kinds:
  - component
  - api
owners:
  - my-groups
groupDepth: 1
```

```yaml
kinds:
  - environment
tiers:
  - production
  - staging
```

```yaml
namespaces:
  - "team-*"
tags:
  - go
  - "pci-*"
labels:
  env: "prod*"
  tier: "*"
```

```yaml
kinds:
  - component
relations:
  - type: dependsOn
    targets:
      - "resource:default/payments-db"
problems: no-errors
```

```yaml
kinds:
  - resource
fields:
  spec.region: "eu-*"
systems:
  - billing
environments:
  - prod-eu
```

```yaml
kinds:
  - group
relations:
  - type: hasMember
    targets:
      - me
```

```yaml
kinds:
  - component
within:
  - "domain:commerce"
lifecycles:
  - production
```

```yaml
kinds:
  - component
owners:
  - me
not:
  - lifecycles:
      - deprecated
  - tags:
      - archived
```

```yaml
annotations:
  "kigumi/created-by": "user:*"
names:
  - "payments-*"
filter: "entity.metadata.name.startsWith('pay')"
```
