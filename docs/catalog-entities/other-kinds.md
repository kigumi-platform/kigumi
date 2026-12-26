<!-- Made from spec/catalog's schemas, examples/*.yaml and readme_test.go by `go test ./catalog -update` in spec/. Edit those, not this file. -->

# Other kinds

Fifteen [kinds](../catalog-entities.md#kinds) are built in. A plugin or an organization can add its own, such as permission-rbac's `Policy`.

**Before you add a kind,** check whether a built-in one fits. A database is a `Resource` with the `type` `database`: every field that names resources can name it, with nothing to load.

## Use one

Each added kind belongs to a **group**, as in Kubernetes. The group is a DNS name its owner has, such as `acme.com`. kigumi's own plugins use `*.kigumi`. Two groups may each have a `Policy`, and a catalog loads both.

A document gives the group and version in `apiVersion`:

```yaml
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: guard, namespace: kigumi-system}
spec: {}
```

### Load it

The plugin that reads the kind ships its schema. permission-rbac's are in its `schemas/` folder.

| Where | How |
|---|---|
| The catalog | The catalog plugin's `extraKindSchemas`. It then checks the kind's entities, and makes relations from their ref fields. |
| CI | `kigumi catalog validate --extra-kind-schemas <dir>` |
| Editors | `kigumi catalog schema --extra-kind-schemas <dir>`. Add `--kind ticket` for one kind. |

`kigumi catalog schema --server <url>` prints the schema that a running kigumi applies.

### Name it in a ref

Write the kind with its group: `ticket.tickets.acme.com:default/t-1`. The catalog always answers it that way.

In a file you can leave the group out, as in `ticket:t-1`. The catalog then takes the first of these:

1. the built-in kind of that name
2. the kind of that name in the group of the schema or document the ref is written in
3. the kind of the one loaded group that has it

When several groups have it, the ref is a problem that names the choices. So installing another group's kind never changes what a group's own files mean.

## Add one

A kind is a JSON Schema of its `spec`, in YAML or JSON. Write one schema for each version:

```yaml
x-kigumi-kind: Ticket
x-kigumi-api-version: tickets.acme.com/v1
type: object
required: [queue]
properties:
  queue: { type: string, description: Where the tickets go. }
  owner:
    $ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/ref"
    x-kigumi-default-kind: group
    x-kigumi-allowed-kinds: [group, user]
    x-kigumi-relation: ownedBy
    x-kigumi-inverse-relation: ownerOf
```

| Keyword | Meaning |
|---|---|
| `x-kigumi-kind` | The kind. |
| `x-kigumi-api-version` | Its group and version. |
| `x-kigumi-icon` | The [icon](#icon-and-colour) of its entities. |
| `x-kigumi-ref-targets` | Built-in or other kinds' fields that [may name it](#let-other-kinds-name-it). |

The schema can use its own `$defs`, and the [shared shapes](../catalog-entities.md#shared-shapes) by their URL, as `owner` does above.

### Ref fields

A field with `x-kigumi-default-kind` holds refs, like `owner` of a built-in kind. It holds one ref, or a list when it is an array or `$defs/refs`.

| Keyword | Meaning |
|---|---|
| `x-kigumi-default-kind` | The kind of a ref that names none. |
| `x-kigumi-allowed-kinds` | The kinds its refs may name. Without it, any. |
| `x-kigumi-relation` | The relation it makes from the entity. |
| `x-kigumi-inverse-relation` | The relation it makes back. |
| `x-kigumi-ref-literals` | Reserved values that are not refs, such as `["*"]` for everyone. They are kept as written and make no relation. A literal must not read as a ref. |

A ref field can be at any depth: in a mapping, in each item of a list of mappings, in each value of a map (`additionalProperties`), or in the schema's own `$defs`. A policy's `routes[].activeDuring` is one. Problems and relations name the place, such as `spec.routes[1].activeDuring`.

### Let other kinds name it

A built-in kind's ref fields take only the kinds they allow. With `x-kigumi-ref-targets`, your kind asks to be allowed too:

```yaml
x-kigumi-kind: Database
x-kigumi-api-version: data.acme.com/v1
x-kigumi-ref-targets:
  component: [dependsOn]
  resource: [dependsOn]
```

A component can now depend on `database:payments-db`, and gets the usual relations. Where your kind isn't loaded, that ref is a problem, like any ref to a kind that isn't allowed.

You can name fields of any kind. Each must have `x-kigumi-allowed-kinds`: a field that allows any kind takes yours already.

### Icon and colour

Choose one of kigumi's icons, such as `x-kigumi-icon: shield`. They are listed in `spec.Icons` and drawn in ui-shell's docs/icons. Another name is an error when the schema loads. Without an icon, the entities show a plain dot.

You can't choose the colour. The catalog gives each group one of a few muted colours, never a built-in kind's. A group's kinds share it, and their icons tell them apart.

The operator can set both, by kind or by group, with `kindStyles` in the catalog's config.
