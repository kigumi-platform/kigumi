<!-- Made from spec/catalog's schemas, examples/*.yaml and readme_test.go by `go test ./catalog -update` in spec/. Edit those, not this file. -->

# Catalog entities

An entity is one thing in the catalog, such as a service, a team or a database. You describe it in a YAML file, such as `catalog-info.yaml`, next to your code:

```yaml
apiVersion: kigumi/v1
kind: Component
metadata:
  name: payments
spec:
  owner: dev
```

This page is the reference of every field. Each kind starts with an example that has all of its fields.

- [Every entity](#every-entity): the fields all kinds share
- [Kinds](#kinds): what each kind is for, its `spec`, and [how they connect](#how-kinds-connect)
- [Workflow](catalog-entities/workflow.md): its form, triggers and deployments
- [Entity selectors](catalog-entities/selectors.md): how to describe a set of entities
- [Other kinds](catalog-entities/other-kinds.md): how to use or add a kind that is not built in
- [Shared shapes](#shared-shapes): refs, repositories, secrets and profiles

Good to know:

- Fields the schemas don't name are allowed, and kept as written.
- Backstage files (`apiVersion: backstage.io/v1alpha1` or `v1beta1`) are read as they are. kigumi's own is `kigumi/v1`.
- The schemas are [entity.yml](../spec/catalog/entity.yml), for what every kind shares, and [kinds/](../spec/catalog/kinds), one for each kind's `spec`. The examples are in [examples/](../spec/catalog/examples), checked against them.

## Check your files

**In your editor.** You get completion, these descriptions on hover, and errors as you type. It needs the YAML language server, such as in the YAML support of VS Code or JetBrains.

1. Run `kigumi catalog schema > catalog.schema.json`.
2. Put this on the first line of your file: `# yaml-language-server: $schema=./catalog.schema.json`

For a tool that works with one kind, `kigumi catalog schema --kind Component` prints the schema of that kind alone.

**In CI.** `kigumi catalog validate` also finds what a schema can't:

- a ref or an entity selector that names a kind it can't
- a name given twice
- with `--server`, what the plugins that own a kind check, such as a selector's `filter`

## Every entity

```yaml
# What every entity has, shown on a Component: apiVersion, kind and
# metadata are the same for every kind; spec is the kind's own.
apiVersion: kigumi/v1
kind: Component
metadata:
  name: payments-api                 # required; unique in its namespace and kind
  namespace: default                 # default when left out
  title: Payments API                # the name to show
  description: Takes card payments and refunds.
  labels:                            # to select and filter by
    env: prod
  annotations:                       # text; kigumi/... keys are kigumi's own
    kigumi/created-with: workflow:default/new-service
    acme.com/cost-center: "4711"
  tags: [payments, java]             # words to find it by
  links:
    - url: https://github.com/acme/payments-api
      title: Repository              # default the URL's host
      icon: git-branch               # a kigumi icon; default link
      type: repo
  access:                            # permissions it grants roles on itself, as permission-rbac reads it
    - role: everyone
      permissions: [catalog.entity.read]
spec:
  type: service
  lifecycle: production
  owner: payments
```

| Field | Type | Description |
|---|---|---|
| `apiVersion` | one of `kigumi/v1`, `backstage.io/v1alpha1`, `backstage.io/v1beta1` | The kind's group and version: `kigumi/v1` for a built-in kind, or that of another kind's schema, such as `rbac.kigumi/v1`. Required. |
| `kind` | text | A built-in kind, such as `Component`, or a kind of the group in apiVersion, such as `Policy`. Required. |
| `metadata` | mapping | Its name and what describes it. The same fields for every kind. Required. |
| `spec` | mapping | The fields of its kind. Those of each built-in kind are in `kinds/<kind>.yml`. |

**`apiVersion`**

Backstage's `backstage.io/v1alpha1` and `backstage.io/v1beta1` are read as they are.

### metadata

| Field | Type | Description |
|---|---|---|
| `name` | name | 1 to 64 lowercase letters, digits, `.`, `_` and `-`. It starts and ends with a letter or digit. Required. |
| `namespace` | name | Its namespace. Without it, `default`. |
| `title` | text | The name to show. Pages add `name` when the two differ by more than letter case. |
| `description` | text | What it is, in a sentence or two. |
| `labels` | mapping of text | Values to select and filter by, such as `env: prod`. |
| `annotations` | mapping of text | Free-form text values. Keys that start with `kigumi/` are kigumi's own, and each has a fixed meaning. |
| `tags` | list of text | Words to find it by. |
| `links` | list of links | Links to things outside the catalog, such as a dashboard. Shown in this order. |
| `access` | any | Permissions the entity grants itself. |

**`access`**

The catalog keeps them as written, for the `permission.v1` provider to read. permission-rbac reads a list of `{role, permissions}`.

### metadata.links

Each link:

| Field | Type | Description |
|---|---|---|
| `url` | text | An http or https URL, without a user name or password. Required. |
| `title` | text | What to show, at most 200 characters. Without it, the URL's host. |
| `icon` | text | A kigumi icon, such as `git-branch`. Without it, `link`. |
| `type` | text | What the link is, such as `repo` or `dashboard`. At most 64 characters. |

### metadata.annotations

Annotations are free-form text. Keys that start with `kigumi/` are kigumi's own:

| Field | Type | Description |
|---|---|---|
| `kigumi/created-by` | text | The user who created the entity, such as `user:default/alice`. The workflow that created it writes this. |
| `kigumi/created-with` | text | The Workflow that created the entity, such as `workflow:default/new-service`. |
| `kigumi/managed-by` | text | Who keeps the entity up to date. |
| `kigumi/idp-group.<plugin>` | text | On a Group: which of the identity provider's groups are this group. Give their ids, separated by commas, as the auth plugin `<plugin>` hands them over. |
| `kigumi/synced-at.<plugin>` | time (RFC 3339) | When the plugin `<plugin>` last synced the entity. |
| `kigumi/idp-subject.<plugin>` | text | The account's id at the identity provider of the auth plugin `<plugin>`. |
| `kigumi/labels.<plugin>` | text | Labels that identify the entity in the tool of the plugin `<plugin>`, as comma-separated pairs such as `service=legacy-receipts`. |
| `kigumi/project.<plugin>` | text | The key of the project that has the entity's code in the code quality or security tool of the plugin `<plugin>`, such as SonarQube. |
| `kigumi/app.<plugin>` | text | What the deploy tool of the plugin `<plugin>` calls the entity, such as an Argo CD application's name. |

**`kigumi/managed-by`**

`signin` means catalog-source-signins lists the user from their sign-ins. Core treats such a User as having no entity.

**`kigumi/labels.<plugin>`**

The plugin of a workflow engine finds the entity's runs by them, and adds them to the runs it starts for it. That of a metrics system finds the entity's metrics.

Use it when the plugin's rule for the entity's kind doesn't fit, such as when the tool has another name for it. Only the keys you give replace those of the rule.

**`kigumi/project.<plugin>`**

Use it when the plugin's rule for the entity's kind doesn't fit, such as for a project made before the rule was. It never reaches further than the rule allows.

**`kigumi/app.<plugin>`**

Use it when the plugin's rule for the entity's kind doesn't fit, such as for an application named before the rule was made. It never reaches further than the rule allows.

## Kinds

| Kind | What it is |
|---|---|
| [Component](#component) | Software that is built, deployed and owned, such as a service, a website or a library. |
| [Instance](#instance) | A component or resource as it runs in one environment, such as payments in production. |
| [API](#api) | A boundary between components: what one offers and others call. |
| [Resource](#resource) | Something a component needs to run but nobody here builds, such as a database, a bucket, a queue or a cluster. |
| [Environment](#environment) | A place where software runs, such as production in Europe or a team's staging. |
| [System](#system) | Components, APIs and resources that together provide one capability. |
| [Domain](#domain) | A business area that groups systems. |
| [Group](#group) | A team, department or other set of people. |
| [User](#user) | A person. |
| [ServiceAccount](#serviceaccount) | A non-human identity that a team owns, such as a CI pipeline or a bot. |
| [Workflow](#workflow) | Something people can start: a form, then a run in a workflow engine. |
| [Documentation](#documentation) | A set of documentation pages, such as a guide, a runbook or decision records. |
| [Schedule](#schedule) | When something applies, such as business hours, on-call quiet hours, a maintenance window or a team's holidays. |
| [Repository](#repository) | Where code, configuration, images or charts are kept: a git repository, an OCI repository in a registry, or a Helm chart repository. |
| [SecretStore](#secretstore) | A team's place in a secret backend, such as a folder in Vault. |

A catalog can load more: see [other kinds](#other-kinds).

### How kinds connect

An arrow goes from the entity whose file has the field to the one it names. Software, and where it belongs:

```mermaid
flowchart TB
    documentation("<b>Documentation</b>"):::docs
    instance("<b>Instance</b><br/>as it runs"):::plugin
    component("<b>Component</b><br/>software"):::plugin
    environment("<b>Environment</b>"):::data
    api("<b>API</b>"):::plugin
    resource("<b>Resource</b><br/>such as a database"):::data
    repository("<b>Repository</b>"):::ext
    system("<b>System</b>"):::core
    domain("<b>Domain</b>"):::core

    documentation -- "documents" --> component
    instance -- "instanceOf" --> component
    instance -- "inEnvironment" --> environment
    component -- "usesRepository" --> repository
    component -- "providesApi<br/>consumesApi" --> api
    component -- "dependsOn" --> resource
    component -- "partOf" --> system
    api -- "partOf" --> system
    resource -- "partOf" --> system
    system -- "partOf" --> domain

    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef docs fill:#0d94881f,stroke:#0d9488,stroke-width:1.5px
    classDef data fill:#64748b1f,stroke:#64748b,stroke-width:1.5px
    classDef ext fill:#64748b14,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3
```

People, and what runs for them. A group can own any entity except users and other groups:

```mermaid
flowchart TB
    workflow("<b>Workflow</b>"):::workflow
    user(["<b>User</b>"]):::user
    serviceaccount("<b>ServiceAccount</b><br/>such as CI"):::signin
    secretstore("<b>SecretStore</b>"):::data
    group("<b>Group</b><br/>a team"):::core

    workflow -- "runsAs" --> serviceaccount
    workflow -- "usesSecretStore" --> secretstore
    user -- "memberOf" --> group
    serviceaccount -- "ownedBy<br/>memberOf" --> group
    secretstore -- "ownedBy<br/>sharedWith" --> group

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef signin fill:#db27771f,stroke:#db2777,stroke-width:1.5px
    classDef workflow fill:#16a34a1f,stroke:#16a34a,stroke-width:1.5px
    classDef data fill:#64748b1f,stroke:#64748b,stroke-width:1.5px
```

Every relation the built-in kinds make. Fill in the field on one side, and the catalog shows the relation on both. The last column is its name on the other entity.

| Relation | From | Field | To | On the other side |
|---|---|---|---|---|
| `ownedBy` | All except Group, User | `owner` | Group, User | `ownerOf` |
| `inEnvironment` | Component, Instance, Resource | `environment` | Environment | `environmentOf` |
| `partOf` | Component, API, Resource, System, Domain | `system`, `subcomponentOf`, `domain`, `subsystemOf`, `subdomainOf` | System, Component, Domain | `hasPart` |
| `dependsOn` | Component, Instance, Resource | `dependsOn` | Component, Resource, Instance | `dependencyOf` |
| `providesApi` | Component | `providesApis` | API | `apiProvidedBy` |
| `consumesApi` | Component | `consumesApis` | API | `apiConsumedBy` |
| `usesRepository` | Component, Instance, API, Resource, System, Workflow, Documentation | `repositories[].repository` | Repository | `repositoryOf` |
| `usesSecretStore` | Component, Instance, Workflow, Repository | `secretPaths[].store`, `secrets{}.store`, `credentials.read.store`, `credentials.write.store`, `credentials.webhook.store` | SecretStore | `secretStoreOf` |
| `instanceOf` | Instance | `instanceOf` | Component, Resource | `hasInstance` |
| `childOf` | Group | `parent` | Group | `parentOf` |
| `hasMember` | Group | `members` | User | `memberOf` |
| `memberOf` | User, ServiceAccount | `memberOf` | Group | `hasMember` |
| `runsAs` | Workflow | `triggers[].serviceAccount` | ServiceAccount | `runsFor` |
| `triggeredBy` | Workflow | `triggers[].workflowRun.workflow`, `triggers[].repository.ref` | Workflow, Repository | `triggers` |
| `documents` | Documentation | `documents` | Any kind | `documentedBy` |
| `linksTo` | Documentation | `siblings[].doc` | Documentation | `linkedFrom` |
| `sharedWith` | SecretStore | `sharedWith` | Group | `usesSharedStore` |

### Component

Software that is built, deployed and owned, such as a service, a website or a library.

```yaml
apiVersion: kigumi/v1
kind: Component
metadata:
  name: payments-api
spec:
  type: service                      # service, website, library, worker, cli, job, ...
  lifecycle: production              # experimental, production, deprecated, ...
  owner: payments                    # a group, or user:<name>
  system: payments                   # system:<name>
  environment: prod-eu               # environment:<name>; left out when it runs everywhere
  dependsOn: [resource:payments-db, component:fraud-check]
  providesApis: [payments-v1]        # api:<name>
  consumesApis: [ledger-v2]
  repositories:                      # where it is kept
    - repository: payments           # repository:<name>
      path: services/payments-api    # the folder it is in; left out, the whole repository
  secretPaths:                       # where its secrets are; better on its instances if they differ
    - {store: payments-shared, path: payments-api}
---
apiVersion: kigumi/v1
kind: Component
metadata:
  name: payments-retry-worker
spec:
  type: worker
  owner: payments
  system: payments
  subcomponentOf: payments-api       # component:<name>, the one it is part of
```

In `spec`:

| Field | Type | Description |
|---|---|---|
| `type` | text | What it is. Any value is allowed. Examples: `service`, `website`, `library`, `worker`, `cli`, `job`. |
| `lifecycle` | text | Its stage of life. Any value is allowed. Examples: `experimental`, `production`, `deprecated`. |
| `owner` | ref (`group` or `user`) | Who is responsible for it: a group, or a user written `user:<name>`. |
| `environment` | ref (`environment`) | The environment it runs in, when there is only one. If it runs in several, leave this out and declare an Instance in each. |
| `system` | ref (`system`) | The system it belongs to. |
| `subcomponentOf` | ref (`component`) | The component it is part of, such as the service a worker belongs to. It does not take the parent's system: name its own. |
| `dependsOn` | list of refs (`component` or `resource`) | Components or resources it needs. Write `resource:<name>` for a resource. |
| `providesApis` | list of refs (`api`) | APIs it serves. |
| `consumesApis` | list of refs (`api`) | APIs it calls. |
| `repositories` | list of mappings | The repositories it is kept in. Give a `path` for one that also holds other things, such as a monorepo. |
| `secretPaths` | list of mappings | The folders its secrets are kept in, when they are the same everywhere. If they differ by environment, declare them on its instances. |

### Instance

A component or resource as it runs in one environment, such as payments in production.

The component holds what is true everywhere, such as its owner, system and APIs. The instance holds what differs by environment, such as what it depends on there.

It is inside what it is an instance of, so it is in the same system and domain. It has the same type and owner, unless it names its own.

```yaml
apiVersion: kigumi/v1
kind: Instance
metadata:
  name: payments-api-prod-eu         # by convention <component>-<environment>
spec:
  type: service                      # left out, the type of payments-api
  instanceOf: payments-api           # required; component:<name>, or resource:<name>
  environment: prod-eu               # required; environment:<name>
  owner: payments-oncall             # left out, the owner of payments-api
  dependsOn: [payments-db-prod-eu]   # instance:<name>; component: or resource: for one without instances
  repositories:                      # its configuration for prod-eu
    - repository: payments-gitops
      path: apps/payments-api/prod-eu
  secretPaths:                       # every secret in the folder is its own
    - store: payments-prod           # secretstore:<name>
      path: payments-api
```

In `spec`:

| Field | Type | Description |
|---|---|---|
| `type` | text | What it is, as a component's or resource's type. Leave it out unless it differs from what it is an instance of. How or where it runs, such as a cluster or a function, is not a type. Examples: `service`, `website`, `worker`, `database`. |
| `instanceOf` | ref (`component` or `resource`) | The component or resource it is one deployment of. Write `resource:<name>` for a resource. Required. |
| `environment` | ref (`environment`) | The environment it runs in. Declare one instance of a component for each environment. Required. |
| `owner` | ref (`group` or `user`) | Who is responsible for it: a group, or a user written `user:<name>`. Leave it out unless it differs from the owner of what it is an instance of. |
| `dependsOn` | list of refs (`instance`, `component` or `resource`) | What it needs in its environment: other instances, or components and resources that have no instances. Write `component:<name>` or `resource:<name>` for those. |
| `repositories` | list of mappings | The repositories its configuration for this environment is kept in, such as a folder of a GitOps repository. |
| `secretPaths` | list of mappings | The folders its secrets for this environment are kept in. |

### API

A boundary between components: what one offers and others call. Components link it with `providesApis` and `consumesApis`.

```yaml
apiVersion: kigumi/v1
kind: API
metadata:
  name: payments-v1
spec:
  type: openapi                      # openapi, asyncapi, graphql, grpc, ...
  lifecycle: production
  owner: payments
  system: payments
  repositories:
    - {repository: payments, path: services/payments-api/openapi}
  definition: |                      # inline text, or a mapping
    openapi: 3.1.0
    info: {title: Payments, version: 1.0.0}
    paths: {}
```

In `spec`:

| Field | Type | Description |
|---|---|---|
| `type` | text | What it is. Any value is allowed. Examples: `openapi`, `asyncapi`, `graphql`, `grpc`. |
| `lifecycle` | text | Its stage of life. Any value is allowed. Examples: `experimental`, `production`, `deprecated`. |
| `owner` | ref (`group` or `user`) | Who is responsible for it: a group, or a user written `user:<name>`. |
| `system` | ref (`system`) | The system it belongs to. |
| `definition` | text or mapping | The API's definition, such as an OpenAPI document, as text or as a mapping. |
| `repositories` | list of mappings | The repositories its definition is kept in. Give a `path` for one that also holds other things. |

### Resource

Something a component needs to run but nobody here builds, such as a database, a bucket, a queue or a cluster.

```yaml
apiVersion: kigumi/v1
kind: Resource
metadata:
  name: payments-db
spec:
  type: database                     # database, s3-bucket, queue, cluster, ...
  owner: payments
  system: payments
  environment: prod-eu               # environment:<name>; left out when it runs everywhere
  dependsOn: [resource:shared-cluster]
  repositories:                      # its infrastructure code
    - {repository: infrastructure, path: databases/payments}
```

In `spec`:

| Field | Type | Description |
|---|---|---|
| `type` | text | What it is. Any value is allowed. Examples: `database`, `s3-bucket`, `queue`, `cluster`. |
| `owner` | ref (`group` or `user`) | Who is responsible for it: a group, or a user written `user:<name>`. |
| `environment` | ref (`environment`) | The environment it runs in, when there is only one. If it runs in several, leave this out and declare an Instance in each. |
| `system` | ref (`system`) | The system it belongs to. |
| `dependsOn` | list of refs (`component` or `resource`) | Components or resources it needs, such as the cluster a database runs on. |
| `repositories` | list of mappings | The repositories its definition is kept in, such as its infrastructure code. Give a `path` for one that also holds other things. |

### Environment

A place where software runs, such as production in Europe or a team's staging.

Components and resources name it with `environment`. It does not list them.

Policies and plugins tell production from the rest by `tier`, never by name: prod-eu and prod-jp are both production.

```yaml
apiVersion: kigumi/v1
kind: Environment
metadata:
  name: prod-eu
  labels:
    region: eu-north-1               # finer detail goes in labels
spec:
  owner: platform                    # required
  tier: production                   # required; production, staging, testing, development, other
```

In `spec`:

| Field | Type | Description |
|---|---|---|
| `owner` | ref (`group` or `user`) | Who is responsible for it: a group, or a user written `user:<name>`. Required. |
| `tier` | one of `production`, `staging`, `testing`, `development`, `other` | What class of place it is. `other` is for any that is none of these, such as a sandbox. Put finer detail, such as a region, in labels. Required. |

### System

Components, APIs and resources that together provide one capability.

They name it with `system`. It does not list them.

A large system is made of subsystems. Each is a system that names it with `subsystemOf`.

```yaml
apiVersion: kigumi/v1
kind: System
metadata:
  name: payments
spec:
  owner: payments
  domain: commerce                   # domain:<name>
  repositories:
    - repository: payments           # a monorepo with the whole system
---
apiVersion: kigumi/v1
kind: System
metadata:
  name: card-processing
spec:
  owner: card-team
  domain: commerce
  subsystemOf: payments              # system:<name>, the one it is part of
  repositories:
    - {repository: payments, path: services/card-processing}
```

In `spec`:

| Field | Type | Description |
|---|---|---|
| `owner` | ref (`group` or `user`) | Who is responsible for it: a group, or a user written `user:<name>`. |
| `domain` | ref (`domain`) | The domain it belongs to. |
| `subsystemOf` | ref (`system`) | The system it is part of, such as the core banking system a payments engine belongs to. It takes neither owner nor domain from the parent: name its own. |
| `repositories` | list of mappings | The repositories the whole system is kept in. Give a `path` for one that also holds other things. |

### Domain

A business area that groups systems.

Systems name it with `domain`. Domains nest with `subdomainOf`, as in Backstage: the subdomain names the domain it is part of.

```yaml
apiVersion: kigumi/v1
kind: Domain
metadata:
  name: commerce
spec:
  owner: commerce-leads
---
apiVersion: kigumi/v1
kind: Domain
metadata:
  name: checkout
spec:
  owner: checkout-leads
  subdomainOf: commerce              # domain:<name>
```

In `spec`:

| Field | Type | Description |
|---|---|---|
| `owner` | ref (`group` or `user`) | Who is responsible for it: a group, or a user written `user:<name>`. |
| `subdomainOf` | ref (`domain`) | The domain it is part of. |

### Group

A team, department or other set of people.

Groups nest with `parent`. You can declare members on the group (`members`), on the user (`memberOf`) or both.

Backstage's `children` is not read: the child names its parent.

```yaml
apiVersion: kigumi/v1
kind: Group
metadata:
  name: payments
spec:
  type: team                         # team, department, organization, ...
  profile:
    displayName: Payments
    email: payments@acme.com
    picture: https://acme.com/teams/payments.png
    timezone: Asia/Tokyo
  parent: engineering                # its parent group
  members: [alice, bob]              # users
```

In `spec`:

| Field | Type | Description |
|---|---|---|
| `type` | text | What it is. Any value is allowed. Examples: `team`, `department`, `organization`. |
| `profile` | profile | How a User or Group is shown: its name, email address, picture and time zone. |
| `parent` | ref (`group`) | The group it is part of. |
| `members` | list of refs (`user`) | Its members. |

### User

A person.

With `auth.users: catalog`, core takes a signed-in user's groups from their `memberOf` relations, and their name and email from `profile`.

```yaml
apiVersion: kigumi/v1
kind: User
metadata:
  name: alice
spec:
  profile:
    displayName: Alice Andersson
    email: alice@acme.com
    picture: https://acme.com/people/alice.png
    timezone: Europe/Berlin
  memberOf: [payments]               # groups
```

In `spec`:

| Field | Type | Description |
|---|---|---|
| `profile` | profile | How a User or Group is shown: its name, email address, picture and time zone. |
| `memberOf` | list of refs (`group`) | The groups the user is in. |

### ServiceAccount

A non-human identity that a team owns, such as a CI pipeline or a bot.

It never signs in. It acts as `serviceaccount:<namespace>/<name>`, with API tokens that its team's members make for it.

It may do what its groups (`memberOf`) may do, and what policies grant it by name.

Declaring it in the catalog creates it. Removing it, or its owner, stops all its tokens.

```yaml
apiVersion: kigumi/v1
kind: ServiceAccount
metadata:
  name: payments-ci
spec:
  type: ci                           # ci, bot, integration, ...
  owner: payments                    # required; a group
  memberOf: [deployers]              # groups whose permissions it has
  assumableBy: [workflows]           # plugins that may run its team's work as it
  federation:                        # CI jobs that may act as it, no stored secret
    - name: deploy-main
      issuer: https://token.actions.githubusercontent.com
      claims:                        # all must match; * is any run, a list any value
        repository: acme/payments
        ref: refs/heads/main
        environment: [staging, production]
      maxLifetimeMinutes: 30         # within the provider's limit
      scopes: ["*:write"]            # as an API token's; all when left out
      permissions: [workflow.run.start, workflow.run.read]
```

In `spec`:

| Field | Type | Description |
|---|---|---|
| `type` | text | What it is. Any value is allowed. Examples: `ci`, `bot`, `integration`. |
| `owner` | ref (`group`) | The team responsible for it. Its members manage the account's tokens. Required. |
| `memberOf` | list of refs (`group`) | The groups it is in, whose access it gets. Its owner is not one of them unless you list it. |
| `assumableBy` | list of text | The plugins, by name, that may act as this account for its team. Without it, none. |
| `federation` | list of mappings | Which machines may act as this account without a stored secret, such as a GitHub Actions job. |

**`assumableBy`**

For example, `workflows` starts the runs of a Workflow's trigger as the account the trigger names.

It takes two approvals: the owner's, by listing the plugin here, and the operator's, in kigumi.yml (`plugins[].assumeServiceAccounts`).

Each time a plugin takes the identity, the audit log keeps what for.

**`federation`**

The machine's platform signs a token for it, such as a GitHub Actions ID token. The provider of token-exchange.v1 exchanges that for a short-lived token of this account.

Each rule names an issuer that the provider accepts and the claims a token must have. A token needs every claim of a rule, and one rule is enough.

The provider may require some claims in every rule, and may pin others for every token of an issuer.

Keep rules narrow, to one repository and one branch or environment. Whoever can get the platform to sign a matching token acts as the account.

#### ServiceAccount: federation

Each item of `spec.federation`:

| Field | Type | Description |
|---|---|---|
| `name` | name | What the rule is for. Shown with the tokens it gives and in the provider's logs. |
| `issuer` | text | The issuer, exactly as in its tokens' `iss` claim. Examples: `https://token.actions.githubusercontent.com`. Required. |
| `claims` | mapping | The claims a token must have, by name. A list accepts any of its values. Required. |
| `maxLifetimeMinutes` | integer | How long a token it gives may last, within the provider's own limit. |
| `scopes` | list of text | The plugins its tokens may read or write, as an API token's scopes, such as `catalog:read`. Without it, all. |
| `permissions` | list of text | The only permissions its tokens can have. Without it, any the account has. |

**`claims`**

The whole value must match. `*` stands for any run of characters.

### Workflow

Something people can start: a form, then a run in a workflow engine.

The engine gives the form's fields. `steps` only arranges them into pages.

Its fields have a page of their own: [Workflow](catalog-entities/workflow.md).

### Documentation

A set of documentation pages, such as a guide, a runbook or decision records.

The pages stay where they are written. The entity tells where they are and what they document.

```yaml
apiVersion: kigumi/v1
kind: Documentation
metadata:
  name: payments-handbook
spec:
  type: guide                        # guide, runbook, reference, adr, ...
  lifecycle: production
  owner: payments
  source: git:https://github.com/acme/payments#docs   # required; <scheme>:<location>
  documents: [payments-api, system:payments]           # components unless a kind is given
  siblings:                                            # where relative links out of the source go
    - path: ../payments-api                            # from the source's folder
      doc: payments-api-guide                          # documentation unless a kind is given
  repositories:
    - {repository: payments, path: docs}
```

In `spec`:

| Field | Type | Description |
|---|---|---|
| `type` | text | What it is. Any value is allowed. Examples: `guide`, `runbook`, `reference`, `adr`. |
| `lifecycle` | text | Its stage of life. Any value is allowed. Examples: `experimental`, `production`, `deprecated`. |
| `owner` | ref (`group` or `user`) | Who keeps it up to date: a group, or a user written `user:<name>`. |
| `source` | text | Where the pages are, as `<scheme>:<location>`, such as `fs:handbook/payments` or `git:https://github.com/acme/payments#docs`. Required. |
| `documents` | list of refs (`component` or any kind) | What it documents. For another kind than a component, write it in the ref, such as `system:<name>`. Without it, it is about no entity in particular. |
| `siblings` | list of mappings | Other documentation that relative links in these pages lead to, such as a repository checked out next to this one. |
| `repositories` | list of mappings | The repositories its pages are kept in. Give a `path` for one that also holds other things. |

**`source`**

The docs source of that scheme fetches them.

**`siblings`**

A link leaves the source when its path starts with `..`, such as `../payments-api/setup.md`. When that path is a sibling's `path` or under it, the link opens the rest of the path in the sibling's Documentation, as a `doc:` link does.

- When several match, the longest `path` wins.
- A reader who may not read that Documentation sees plain text.
- Any other link that leaves the source leads nowhere.

#### Documentation: siblings

Each item of `spec.siblings`:

| Field | Type | Description |
|---|---|---|
| `path` | text | Where the other documentation is, from this source's folder. It starts with `..`, such as `../payments-api`. Required. |
| `doc` | ref (`documentation`) | The Documentation at `path`. Required. |

### Schedule

When something applies, such as business hours, on-call quiet hours, a maintenance window or a team's holidays.

It has three kinds of times, all in `timezone`:

- `intervals` repeat by the calendar, such as every weekday, in the grammar of Alertmanager's time intervals.
- `periods` happen once.
- `recurrences` count from a start, such as every two weeks.

The schedule is active when any of them is.

Plugins read it by ref, such as a notification policy that mutes during it.

kigumi ships no holiday data. Holidays are periods, written by hand or loaded from a calendar feed.

```yaml
apiVersion: kigumi/v1
kind: Schedule
metadata:
  name: payments-business-hours
spec:
  owner: payments                    # required
  timezone: Asia/Tokyo               # required; IANA
  type: business-hours               # business-hours, holidays, maintenance, freeze, on-call, ...
  intervals:                         # recurring, as Alertmanager's time intervals
    - weekdays: ["monday:friday"]
      times: [{start: "09:00", end: "18:00"}]
      daysOfMonth: ["1:25", -1]
      months: ["january:november", 12]
      years: ["2027:2030"]
  periods:                           # one-off
    - start: "2027-01-01"
      title: New Year's Day
    - start: "2027-02-03T22:00"
      end: "2027-02-04T02:00"
      title: Database upgrade
  recurrences:                       # counted from a start
    - every: {weeks: 2}
      weekdays: [friday]
      start: "2027-01-08T15:00"      # the first time; each is at its time of day
      end: "2027-01-09T00:00"        # and as long as it
      until: "2027-12-31"            # or count
      except: ["2027-04-30"]
      title: Release freeze
    - every: {months: 1}
      weekdays: [saturday]
      nth: [-1]                      # the last Saturday
      start: "2027-01-01T22:00"
      end: "2027-01-02T02:00"
      title: Maintenance window
    - every: {years: 1}
      months: [march, september]
      daysOfMonth: [-1]
      start: "2027-01-01"
      count: 6
      title: Half-year close
    - every: {days: 2}
      start: "2027-01-01"
      count: 3
```

In `spec`:

| Field | Type | Description |
|---|---|---|
| `owner` | ref (`group` or `user`) | Who is responsible for it: a group, or a user written `user:<name>`. Required. |
| `timezone` | text | The IANA time zone its times and dates are in. Examples: `Asia/Tokyo`, `Europe/Stockholm`, `UTC`. Required. |
| `type` | text | What kind of schedule it is. Any name is allowed. Plugins may group by it, such as a calendar that shows holidays apart from business hours. Examples: `business-hours`, `holidays`, `maintenance`, `freeze`, `on-call`. |
| `intervals` | list of mappings | Times that repeat by the calendar, such as weekdays from 9 to 18. |
| `periods` | list of mappings | Times that happen once, such as holidays or a maintenance window. |
| `recurrences` | list of mappings | Times that repeat counted from a start, such as every two weeks or the last Friday of each month. |

**`intervals`**

An interval matches when all the fields you give match. A field you leave out always matches.

A range is `start:end` with both ends included, or a single value.

**`periods`**

`start` and `end` are each a date, `2027-01-01`, or a time, `2027-01-01T22:00`. They are in `timezone` unless the time has its own offset.

A date as `end` is included, to the end of that day. A time as `end` is not included.

Without `end`, a `start` that is a date means that one day.

**`recurrences`**

Use them for what `intervals` can't express: every other day, or every quarter from a date.

`start` and `end` give the first occurrence. The others have the same time of day and length by the clock in `timezone`, so summer time does not move them.

`every` says how often, counted in units from `start`. `weekdays`, `nth`, `daysOfMonth` and `months` choose the days within each unit.

If you choose no days, `start` decides:

- weeks: its weekday
- months: its day of the month
- years: its month and day

#### Schedule: intervals

Each item of `spec.intervals`:

| Field | Type | Description |
|---|---|---|
| `times` | list of mappings | Times of day, each from `start` up to but not including `end`, as `HH:MM`. `end` can be `24:00`. |
| `weekdays` | list of text | Days of the week, such as `monday:friday` or `saturday`. |
| `daysOfMonth` | list of text or integers | Days of the month, 1 to 31, such as `1:5` or `15`. Negative numbers count back from the last day, so `-3:-1` is the last three. |
| `months` | list of text or integers | Months, by name or number, such as `january:march` or `12`. |
| `years` | list of text or integers | Years, such as `2027` or `2027:2030`. |

**`times`**

A range can't cross midnight. Write `22:00` to `06:00` as two: `22:00` to `24:00`, and `00:00` to `06:00`.

#### Schedule: intervals.times

Each item of `spec.intervals.times`:

| Field | Type | Description |
|---|---|---|
| `start` | text | A time of day, `HH:MM`. Required. |
| `end` | text | A time of day, `HH:MM`. Required. |

#### Schedule: periods

Each item of `spec.periods`:

| Field | Type | Description |
|---|---|---|
| `start` | text | A date, `2027-01-01`, or a time, `2027-01-01T22:00`. In `timezone`, unless the time has its own offset. Required. |
| `end` | text | A date, `2027-01-01`, or a time, `2027-01-01T22:00`. In `timezone`, unless the time has its own offset. |
| `title` | text | What it is, such as `New Year's Day`. |

#### Schedule: recurrences

Each item of `spec.recurrences`:

| Field | Type | Description |
|---|---|---|
| `every` | mapping | How often: one unit and how many of it, such as `{weeks: 2}`. Weeks run Monday to Sunday. Required. |
| `weekdays` | list of text | Days of the week it is on, such as `friday` or `monday:friday`. |
| `nth` | list of integers | Which of the `weekdays` in the month: 1 to 5, or -1 to -5 counted back from the month's end. |
| `daysOfMonth` | list of text or integers | Days of the month it is on, 1 to 31, such as `1` or `1:5`. Negative numbers count back from the last day, so `-1` is the last. |
| `months` | list of text or integers | Months it is on, by name or number, such as `march` or `1:3`. |
| `start` | text | When it starts, as a date or a time. No occurrence is before it, and units count from it. Required. |
| `end` | text | When the first occurrence ends, which sets the length of all of them. At most 366 days. |
| `until` | text | The last day or time an occurrence may start. A date is included, to its end. Not with `count`. |
| `count` | integer | How many occurrences there are, counted before `except` removes any. Not with `until`. |
| `except` | list of text | Dates it skips, such as a holiday week. Give the date an occurrence starts. |
| `title` | text | What it is, such as `Release freeze`. |

**`nth`**

For the last Friday, give `weekdays: [friday]` and `nth: [-1]`. It needs `weekdays` and an `every` in months or years.

**`start`**

A time gives every occurrence its time of day. A date makes each one whole days.

**`end`**

A date is included, to the end of that day.

Without it, a `start` that is a date lasts one day. A `start` that is a time needs an `end`.

### Repository

Where code, configuration, images or charts are kept: a git repository, an OCI repository in a registry, or a Helm chart repository.

Components, APIs, resources and others name the repositories they are kept in, with the folder when a repository holds several.

kigumi only declares a repository. Tools act on it with their own access. The entity names where its credentials are kept, never the credentials.

```yaml
apiVersion: kigumi/v1
kind: Repository
metadata:
  name: payments
spec:
  type: git                          # required; git, oci or helm
  url: https://github.com/acme/payments          # required; what it is known by
  sshUrl: git@github.com:acme/payments.git       # git only; the same repository
  owner: payments                    # required; a group, or user:<name>
  purpose: source                    # source, gitops, images, charts, config, docs, ...
  lifecycle: production              # archived: changes start nothing; deprecated: users are warned
  defaultBranch: main                # git only
  credentials:                       # where they are kept, never the credentials
    read: {store: payments-prod, key: repos/payments, property: token}
    write: {store: payments-prod, key: repos/payments-deploy, property: token}
    webhook: {store: payments-prod, key: repos/payments, property: webhookSecret}   # git only
---
apiVersion: kigumi/v1
kind: Repository
metadata:
  name: payments-images
spec:
  type: oci
  url: oci://ghcr.io/acme/payments   # oci://, the registry and the repository
  owner: payments
  purpose: images
  credentials:
    read: {store: payments-prod, key: registries/ghcr, property: pull-token}
---
apiVersion: kigumi/v1
kind: Repository
metadata:
  name: acme-charts
spec:
  type: helm
  url: https://charts.acme.com       # https, or oci:// for charts in a registry
  owner: platform
  purpose: charts
```

In `spec`:

| Field | Type | Description |
|---|---|---|
| `type` | one of `git`, `oci`, `helm` | What kind of repository it is: `git`, `oci` (in an OCI registry, such as container images) or `helm` (a Helm chart repository over HTTPS). Required. |
| `url` | text | Where it is, and what kigumi finds it by, such as when a git host reports a push. Examples: `https://github.com/acme/payments`, `oci://ghcr.io/acme/payments`. Required. |
| `sshUrl` | text | For git, the SSH clone URL of the same repository as `url`. For tools that clone with an SSH key. Examples: `git@github.com:acme/payments.git`. |
| `owner` | ref (`group` or `user`) | Who is responsible for it: a group, or a user written `user:<name>`. Required. |
| `purpose` | text | What it holds. Any value is allowed. Examples: `source`, `gitops`, `images`, `charts`, `config`, `docs`. |
| `lifecycle` | text | Its stage of life. Any value is allowed. Examples: `production`, `deprecated`, `archived`. |
| `defaultBranch` | text | For git, the branch changes are made to, such as `main`. |
| `credentials` | mapping | Where the credentials for it are kept, by store and key. Never the credentials themselves. |

**`url`**

- **git:** the https URL of its page or clone URL, such as `https://github.com/acme/payments`.
- **oci:** `oci://`, then the registry's host and the repository, such as `oci://ghcr.io/acme/payments`.
- **helm:** its https or `oci://` URL.

Never put a user name or password in it.

**`lifecycle`**

`archived` means it no longer changes, so its changes start nothing. People who use a `deprecated` one are warned.

**`credentials`**

- `read`: to read it.
- `write`: to change it.
- `webhook`: for git, the secret its host signs its events with.

### SecretStore

A team's place in a secret backend, such as a folder in Vault.

Entities name the store and a key in it, and tools read the value there with their own access. kigumi shows which secrets are there and how they are. It never reads a value.

The team declares the store. The platform's administrators decide in kigumi.yml which connections there are, and which paths each team can use.

```yaml
apiVersion: kigumi/v1
kind: SecretStore
metadata:
  name: payments-prod
spec:
  owner: payments                    # required; the group whose secrets these are
  sharedWith: [checkout]             # groups whose entities can use it too
  connection: vault                  # required; a connection in kigumi.yml
  path: teams/payments/prod          # where the store starts
  parameters:                        # what else the backend needs; defaults come from the connection
    mount: secret
    role: kigumi-payments
```

In `spec`:

| Field | Type | Description |
|---|---|---|
| `owner` | ref (`group`) | The group whose secrets these are. Its entities can use the store. Required. |
| `sharedWith` | list of refs (`group`) | Other groups whose entities can use the store too. It does not let them list what is in it. |
| `connection` | text | The connection to the backend, by its name in kigumi.yml. Examples: `vault`. Required. |
| `path` | text | Where in the backend the store starts, such as `teams/payments/prod`. A key is found under it. |
| `parameters` | mapping of text | What else the backend needs, by name, such as Vault's `mount` and `role`. The connection has defaults, and limits what a store can choose. Never a credential. |

**`path`**

It has no leading `/`, no `.` or `..` and no empty part.

### Other kinds

Plugins and organizations can add kinds of their own, such as permission-rbac's `Policy`. [Other kinds](catalog-entities/other-kinds.md) explains how to use one and how to add one.

## Shared shapes

Several kinds have fields of these shapes.

### Refs

An entity's address: `kind:namespace/name`.

You can write a short form, `name`, `namespace/name` or `kind:name`, and the field completes it.

A kind that is not built in is written with its group, such as `policy.rbac.kigumi:name`. You can leave the group out while no other loaded group has a kind of that name.

Letter case does not matter.

The tables show which kinds a field may name, such as `ref (group or user)`. The first is the kind of a ref that names none. A ref to another kind is left out, with an error.

### repositories

The repositories it is kept in. Give a `path` for one that also holds other things.

```yaml
spec:
  repositories:
    - repository: payments          # repository:<name>
      path: services/payments-api   # the folder it is in; left out, the whole repository
    - repository: payments-gitops
```

| Field | Type | Description |
|---|---|---|
| `repository` | ref (`repository`) | The Repository. Required. |
| `path` | text | The folder it is in, from the repository's root, such as `services/payments`. Without it, the whole repository. |

**`path`**

It has no leading `/`, no `.` or `..` and no empty part.

### secretRef

Where a secret is kept, never the secret itself.

It names the store, the key in it and, when the key holds several values, which one. A field can only name a store its owner can use: its own, or one shared with it.

| Field | Type | Description |
|---|---|---|
| `store` | ref (`secretstore`) | The SecretStore it is in. Required. |
| `key` | text | The secret's key under the store's path, such as `github` or `receipts/database`. Required. |
| `property` | text | Which value of the key, when it holds several, such as `token`. |

A field that names a secret holds one, such as a Repository's `spec.credentials.read`. In your own kind's schema, use its URL, `https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/secretRef`. The catalog then finds it as in a built-in kind.

**Never write a secret in the catalog.** An entity that seems to hold one is not loaded. So it is not shown, kept in history or sent on. The catalog looks everywhere in the entity for such things as:

- a private key
- a GitHub, GitLab or Slack token
- an AWS access key
- a password in a URL

The problem names the field, never the value. Remove the secret from the file, rotate it, and name where it is kept instead.

### secretPaths

Where its secrets are kept, by folder. Every secret in the folder counts as its own, so a new one needs no change here.

It can only name a store its owner can use: its own, or one shared with it.

```yaml
spec:
  secretPaths:
    - store: payments-prod         # secretstore:<name>
      path: payments-api
```

| Field | Type | Description |
|---|---|---|
| `store` | ref (`secretstore`) | The SecretStore they are in. Required. |
| `path` | text | The folder, under the store's path, such as `receipts`. Required. |

**`path`**

It has no leading `/`, no `.` or `..` and no empty part.

### profile

The `profile` of a User or Group:

| Field | Type | Description |
|---|---|---|
| `displayName` | text | The name to show. |
| `email` | text | The email address. |
| `picture` | text | An image URL. |
| `timezone` | text | The IANA time zone for what is sent to them. Examples: `Europe/Berlin`. |

**`timezone`**

A User's own choice in their settings comes first.

A Group's is for what goes to the group as a whole, such as its email address. Its members keep their own.

Give a zone name, not an offset.

## Entity selectors

A selector describes a set of entities, such as `{kinds: [component], tags: [go]}`. Its fields and examples are in [Entity selectors](catalog-entities/selectors.md).
