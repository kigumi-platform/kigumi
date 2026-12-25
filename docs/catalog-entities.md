<!-- Made from spec/catalog's entity.yml, kinds/*.yml and examples/*.yaml by `go test ./catalog -update` in spec/. Edit those, not this file. -->

# Catalog entities

What a kigumi catalog entity holds: the contract between the catalog, which reads entity files such as `catalog-info.yaml`, and everything that reads entities from it. The schemas are [entity.yml](../spec/catalog/entity.yml), for what every kind shares, and [kinds/](../spec/catalog/kinds), one for each built-in kind's `spec`. Each kind below starts with a whole document that has every field, from [examples/](../spec/catalog/examples), checked against the schemas. A catalog may load other kinds as well, each a group's, such as permission-rbac's `Policy` in `rbac.kigumi` (see [other kinds](#other-kinds)).

Fields the schemas do not name are allowed and kept as written. Backstage files (`apiVersion: backstage.io/v1alpha1` or `v1beta1`) are read as they are; kigumi's own is `kigumi/v1`.

```yaml
apiVersion: kigumi/v1
kind: Component
metadata:
  name: payments
spec:
  owner: dev
```

In an editor with the YAML language server, such as VS Code's or JetBrains' YAML support, `kigumi catalog schema > catalog.schema.json` and a first line of `# yaml-language-server: $schema=./catalog.schema.json` give completion, these descriptions on hover and errors as you type. `kigumi catalog schema --kind Component` gives the schema of one kind's entities, for tools that work with one kind. `kigumi catalog validate` checks what a schema cannot, such as the kinds a ref or an entity selector names and names given twice; with `--server`, also what the plugins that own a kind check, such as a selector's `filter`.

## Every entity

Every entity, of any kind, has these.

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
| `apiVersion` | one of `kigumi/v1`, `backstage.io/v1alpha1`, `backstage.io/v1beta1` | The kind's group and version: `kigumi/v1` for a built-in kind (Backstage's `backstage.io/v1alpha1` and `v1beta1` are read as they are), or the group/version of another kind's schema, such as `rbac.kigumi/v1`. Required. |
| `kind` | text | A built-in kind, such as `Component` (see the kinds), or a kind of the group apiVersion names, such as `Policy`. Required. |
| `metadata` | mapping | Its name and what describes it, the same for every kind. Required. |
| `spec` | mapping | What its kind says of it; each built-in kind's fields are in `kinds/<kind>.yml`. |

### metadata

| Field | Type | Description |
|---|---|---|
| `name` | name | Lowercase letters, digits, '.', '_' and '-', 1-64 characters, starting and ending with a letter or digit. Required. |
| `namespace` | name | Its namespace; `default` when left out. |
| `title` | text | The name to show; pages add the name when the two differ by more than letter case. |
| `description` | text | What it is, in a sentence or two. |
| `labels` | mapping of text | Values to select and filter by, such as `env: prod`. |
| `annotations` | mapping of text | Text values. Keys starting with `kigumi/` are kigumi's own, each with the meaning its schema gives it. |
| `tags` | list of text | Words to find it by. |
| `links` | list of links | Links to what is outside the catalog, such as the repository or a dashboard, in order. |
| `access` | any | Permissions the entity grants itself, kept as written for the `permission.v1` provider to read. permission-rbac reads a list of `{role, permissions}`. |

### metadata.links

Each link:

| Field | Type | Description |
|---|---|---|
| `url` | text | An http or https URL, with no user name or password. Required. |
| `title` | text | What to show, at most 200 characters; the URL's host when left out. |
| `icon` | text | A kigumi icon, such as `git-branch`; `link` when left out. |
| `type` | text | What the link is, such as `repo` or `dashboard`, at most 64 characters. |

### metadata.annotations

Annotations are free-form text. These, with keys starting `kigumi/`, are kigumi's own:

| Field | Type | Description |
|---|---|---|
| `kigumi/created-by` | text | The user who created the entity, as a user ref such as `user:default/alice`, written by the workflow that created it. |
| `kigumi/created-with` | text | The Workflow that created the entity, as a ref such as `workflow:default/new-service`. |
| `kigumi/managed-by` | text | Who keeps the entity. `signin`: catalog-source-signins lists the user from their sign-ins, and core takes such a User as no entity. |
| `kigumi/idp-group.<plugin>` | text | On a Group: the ids of the provider's groups that are this group, comma-separated, as the auth plugin `<plugin>` hands them over. |
| `kigumi/synced-at.<plugin>` | time (RFC 3339) | When the plugin `<plugin>` last synced the entity. |
| `kigumi/idp-subject.<plugin>` | text | The account's id at the identity provider of the auth plugin `<plugin>`. |
| `kigumi/labels.<plugin>` | text | The labels the workflow engine plugin `<plugin>` finds the entity's runs by, and gives the runs started for it, in place of those its rule for the entity's kind makes, as comma-separated key=value pairs such as `service=legacy-receipts`: for an entity the rule does not fit, such as one whose engine name differs. Only the keys it names are replaced. |

## Kinds

Each built-in kind, with the fields its entities have under `spec`.

| Kind | What it is |
|---|---|
| [Component](#component) | Software that is built, deployed and owned, such as a service, a website or a library. |
| [Instance](#instance) | A component or resource as it runs in one environment, such as payments in production. |
| [API](#api) | A boundary between components, what one offers and others call. |
| [Resource](#resource) | Something a component needs to run but nobody here builds, such as a database, a bucket, a queue or a cluster. |
| [Environment](#environment) | A place software runs, such as production in Europe or a team's staging. |
| [System](#system) | Components, APIs and resources that together provide one capability. |
| [Domain](#domain) | A business area that groups systems. |
| [Group](#group) | A team, department or other set of people. |
| [User](#user) | A person. |
| [ServiceAccount](#serviceaccount) | A non-human identity, such as a CI pipeline or a bot, that a team owns. |
| [Workflow](#workflow) | Something people can start: a form, then a run in a workflow engine. |
| [Documentation](#documentation) | A set of documentation pages, such as a guide, a runbook or decision records. |
| [Schedule](#schedule) | When something applies, such as business hours, an on-call rotation's quiet hours, a maintenance window or a team's holidays: recurring `intervals`, in Alertmanager's time interval grammar, one-off `periods` and `recurrences` that count from a start, such as every two weeks, in `timezone`. |
| [Repository](#repository) | Where code, configuration, images or charts are kept: a git repository, an OCI repository of a registry, or a Helm chart repository. |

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
| `type` | text | What it is, by convention, not from a fixed set. Such as `service`, `website`, `library`, `worker`, `cli`, `job`. |
| `lifecycle` | text | Where it is in its life, by convention, not from a fixed set. Such as `experimental`, `production`, `deprecated`. |
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`). |
| `environment` | ref (`environment`) | The environment it runs in, when it runs in one only. One that runs in several has an Instance in each, which names its environment, and leaves this out. |
| `system` | ref (`system`) | The system it belongs to. |
| `subcomponentOf` | ref (`component`) | The component it is part of, as in Backstage, such as a worker of a service. It names its own system: it is not taken from the parent. |
| `dependsOn` | list of refs (`component` or `resource`) | Components or resources it needs; write `resource:<name>` for a resource. |
| `providesApis` | list of refs (`api`) | APIs it serves. |
| `consumesApis` | list of refs (`api`) | APIs it calls. |
| `repositories` | list of mappings | The repositories it is kept in, each with the folder that holds it in a repository that holds more, such as a monorepo. |

### Instance

A component or resource as it runs in one environment, such as payments in production. The component holds what is true everywhere, such as its owner, system and APIs; the instance holds what differs by environment, such as what it depends on there. It is inside what it is an instance of, so it is in that one's system and domain. Its type and owner are those of what it is an instance of unless it names its own.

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
```

In `spec`:

| Field | Type | Description |
|---|---|---|
| `type` | text | What it is, as a component's or resource's type: `service`, `database`. Left out, the type of what it is an instance of, which it is unless it differs. Not how or where it runs, such as a cluster or a function: that is not a type. Such as `service`, `website`, `worker`, `database`. |
| `instanceOf` | ref (`component` or `resource`) | The component or resource it is one deployment of; write `resource:<name>` for a resource. Required. |
| `environment` | ref (`environment`) | The environment it runs in. One instance of a component in each. Required. |
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`), when not the owner of what it is an instance of, which it is otherwise. |
| `dependsOn` | list of refs (`instance`, `component` or `resource`) | What it needs in its environment: other instances, or components and resources that have none; write `resource:<name>` for a resource. |
| `repositories` | list of mappings | The repositories its configuration for its environment is kept in, such as a folder of a GitOps repository. |

### API

A boundary between components, what one offers and others call. Components link it with `providesApis` and `consumesApis`.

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
| `type` | text | What it is, by convention, not from a fixed set. Such as `openapi`, `asyncapi`, `graphql`, `grpc`. |
| `lifecycle` | text | Where it is in its life, by convention, not from a fixed set. Such as `experimental`, `production`, `deprecated`. |
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`). |
| `system` | ref (`system`) | The system it belongs to. |
| `definition` | text or mapping | The API's definition, such as an OpenAPI document, inline as text or as a mapping. |
| `repositories` | list of mappings | The repositories its definition is kept in, each with the folder that holds it in a repository that holds more. |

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
| `type` | text | What it is, by convention, not from a fixed set. Such as `database`, `s3-bucket`, `queue`, `cluster`. |
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`). |
| `environment` | ref (`environment`) | The environment it runs in, when it runs in one only. One that runs in several has an Instance in each, which names its environment, and leaves this out. |
| `system` | ref (`system`) | The system it belongs to. |
| `dependsOn` | list of refs (`component` or `resource`) | Components or resources it needs, such as the cluster a database runs on. |
| `repositories` | list of mappings | The repositories its definition is kept in, such as its infrastructure code, each with the folder that holds it in a repository that holds more. |

### Environment

A place software runs, such as production in Europe or a team's staging. Components and resources name it with `environment`; it does not list them. Its `tier` says what class of place it is, from a fixed set, so policies and plugins tell production from the rest by tier, never by name: prod-eu and prod-jp are both production.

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
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`). Required. |
| `tier` | one of `production`, `staging`, `testing`, `development`, `other` | What class of place it is. `other` is any that is none of these, such as a sandbox; finer detail, such as a region, goes in labels. Required. |

### System

Components, APIs and resources that together provide one capability. Members name it with `system`; it does not list them. A large system is made of subsystems, each a system that names it with `subsystemOf`.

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
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`). |
| `domain` | ref (`domain`) | The domain it belongs to. |
| `subsystemOf` | ref (`system`) | The system it is part of, such as a payments engine of a core banking system. It names its own owner and domain: neither is taken from the parent. |
| `repositories` | list of mappings | The repositories the whole system is kept in, each with the folder that holds it in a repository that holds more. |

### Domain

A business area that groups systems. Systems name it with `domain`; domains nest with `subdomainOf`, as in Backstage, the subdomain naming the domain it is part of.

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
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`). |
| `subdomainOf` | ref (`domain`) | The domain it is part of. |

### Group

A team, department or other set of people. Groups nest with `parent`; membership is declared on the group (`members`), on the user (`memberOf`) or both. Backstage's `children` is not read: the child names its parent.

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
| `type` | text | What it is, by convention, not from a fixed set. Such as `team`, `department`, `organization`. |
| `profile` | profile | How the User or Group is shown, with `displayName`, `email`, `picture`, an image URL, and `timezone`. |
| `parent` | ref (`group`) | The group it is part of. |
| `members` | list of refs (`user`) | Its members. |

### User

A person. With `auth.users: catalog`, core takes a signed-in user's groups from their `memberOf` relations and their name and email from `profile`.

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
| `profile` | profile | How the User or Group is shown, with `displayName`, `email`, `picture`, an image URL, and `timezone`. |
| `memberOf` | list of refs (`group`) | The groups the user is in. |

### ServiceAccount

A non-human identity, such as a CI pipeline or a bot, that a team owns. It is never a person and never signs in: it acts with API tokens its team's members make for it, as `serviceaccount:<namespace>/<name>`. It may do what its groups (`memberOf`) may do, and what policies grant it by name. Declaring it in the catalog is what creates it: removing it, or its owner, stops every token it has.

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
| `type` | text | What it is, by convention, not from a fixed set. Such as `ci`, `bot`, `integration`. |
| `owner` | ref (`group`) | The team responsible for it, whose members manage its tokens. Required. |
| `memberOf` | list of refs (`group`) | The groups it is in, whose access it gets. Its owner is not one unless listed. |
| `assumableBy` | list of text | The plugins, by name, that may act as it for work its team runs, such as `workflows`, which starts a Workflow trigger's runs as the account the trigger names. It takes both keys: a plugin listed here, its owner's, and one kigumi.yml lets assume accounts (`plugins[].assumeServiceAccounts`), the operator's. Each time a plugin takes its identity, the audit log keeps what for. Leave it out for none. |
| `federation` | list of mappings | Which machines may act as it without a stored secret: tokens their own platform signed, such as a GitHub Actions job's ID token, that the provider of token-exchange.v1 exchanges for a short-lived token of this account. Each rule names an issuer the provider accepts and the claims a token must have, all of them; a token any rule accepts may be exchanged. Claims are matched whole, a `*` standing for any run of characters, and a list matches any of its values. Keep them narrow, to one repository and branch or environment: whoever can get the platform to sign a matching token acts as the account. The provider may require some claims in every rule and pins others for every token of an issuer. |

#### ServiceAccount: federation

Each item of `spec.federation`:

| Field | Type | Description |
|---|---|---|
| `name` | name | What the rule is for, shown with the tokens it gives and in the provider's logs. |
| `issuer` | text | The issuer, as its tokens' `iss` claim says it, exactly. Such as `https://token.actions.githubusercontent.com`. Required. |
| `claims` | mapping | The claims a token must have, by name. Required. |
| `maxLifetimeMinutes` | integer | The longest a token it gives lasts, within the provider's own limit. |
| `scopes` | list of text | The plugins its tokens may read or write, as an API token's scopes (such as `catalog:read`); all when left out. |
| `permissions` | list of text | The only permissions its tokens may be allowed; any the account may have when left out. |

### Workflow

Something people can start: a form, then a run in a workflow engine. The form's fields come from the engine; `steps` only arranges them into pages.

```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata:
  name: restart-service
spec:
  type: operations                   # what the Workflows page groups by
  owner: platform
  engine: workflow-dagu              # the engine plugin, by its name in kigumi.yml
  workflow: restart-service          # its name in the engine, such as a Dagu DAG
  repositories:                      # where its definition is kept
    - {repository: platform-workflows, path: dags/restart-service.yaml}
  targets:                           # the entities it can be started from
    - kinds: [component]
      types: [service]
      annotations: {acme.com/restartable: "*"}
      not:
        - kinds: [component]
          annotations: {acme.com/frozen: "true"}
  prefill:                           # form fields filled from that entity
    SERVICE: "{name}"
    ENVIRONMENT: "{spec.environment}"
  fields:                            # what kigumi adds to the engine's fields
    ENVIRONMENT:
      entity: {kinds: [environment]} # takes an Environment, checked as the user
      requires: workflows.field.use   # and one they hold this permission on
    NOTIFY:
      entity: {kinds: [user, group]}
      multiple: true
    TEAM:
      entity:                        # a group the user is a member of
        kinds: [group]
        relations: [{type: hasMember, targets: [me]}]
    SERVICE:
      entity: {kinds: [component]}
      where:                        # for each run: those of the picked TEAM,
        owners: ["{values.TEAM}"]    # in the system the run is for
        systems: ["{spec.system}"]
    REGION:
      picker:                        # any picker.v1 picker, checked as the user
        source: picker-static/regions
        params: {cloud: "{spec.cloud}"}   # of the entity the run is for
    WINDOW:
      picker: {name: maintenance-window}  # a named picker of kigumi.yml
  labels:                            # labels of its runs, if the engine takes them
    service: "{name}"
    reason: "{values.REASON}"
  suspend:                           # skip its scheduled runs; people may still start it
    enabled: false
    reason: Paused for the payments migration, INC-1234
    until: "2026-12-01T09:00:00+09:00"
  steps:                             # the form's pages
    - title: What
      fields: [SERVICE, ENVIRONMENT]
    - title: Why
      fields: [REASON, NOTIFY, TEAM, REGION, WINDOW]
---
# A deploy: one Workflow for every environment, started on the component.
# Its runs are deployments of the component's instance in the Environment
# picked, with the version and commit the run had.
apiVersion: kigumi/v1
kind: Workflow
metadata:
  name: deploy-service
spec:
  type: cicd
  owner: platform
  engine: workflow-dagu
  workflow: deploy-service
  targets:
    - {kinds: [component], types: [service]}
  prefill:
    SERVICE: "{name}"
  fields:
    ENVIRONMENT:
      entity: {kinds: [environment]}
  deployment:                        # its runs are deployments (deployment-source-workflows)
    version: VERSION                 # the field holding the version deployed
    revision: GIT_SHA                # and the commit, when it is one apart
    environment: ENVIRONMENT         # the Environment deployed to: the run is its instance there's
---
# A build: one run for each service a push to main changes, in the
# monorepo they share; and a check of each pull request, reported back.
apiVersion: kigumi/v1
kind: Workflow
metadata:
  name: build-service
spec:
  type: cicd
  owner: platform
  engine: workflow-dagu
  workflow: build-service
  targets:
    - {kinds: [component], types: [service]}
  triggers:                          # runs kigumi starts when a repository changes
    - name: build-on-main
      serviceAccount: ci-builder     # who the runs start as, owned by the same team
      repository:
        fromTargets: true            # the targets' repositories, at their folders
        push:
          branches: {include: [main, release/*], exclude: [release/old-*]}
          paths: {include: ["services/**"], exclude: ["**/*.md"]}
        onUnknownPaths: run          # a push too big to list its files still runs
        skipMarkers: default         # [skip ci], [ci skip], ***NO_CI***
      target: matchedEntities        # one run per service whose folder changed
      fanOut: {max: 20}
      concurrency: {policy: queue, key: ref+entity}
      with:                          # form fields from the change
        BRANCH: "{trigger.ref}"
        SERVICE: "{name}"
    - name: check-pull-requests
      serviceAccount: ci-builder
      repository:
        ref: acme-platform
        pullRequest:
          branches: {include: [main], exclude: [legacy]}
          paths: {include: ["services/**"], exclude: ["docs/**"]}
          actions: [opened, synchronize, reopened, ready_for_review, labeled]
          labels: {include: ["ci:*"], exclude: [do-not-build]}
          drafts: skip
          forks: approve             # a fork's code waits for someone to approve it
        tag:
          tags: {include: ["v*"], exclude: ["v0.*"]}
        skipMarkers: {markers: ["[no build]"]}
      when: '!trigger.actor.endsWith("[bot]")'   # CEL, on top of the rest
      debounce: 30s                  # a burst of pushes starts one run
      rateLimit: {perMinute: 30}
      concurrency: {policy: cancelPrevious}
      reportStatus: {enabled: true, context: kigumi/check}   # a check on the commit
    - name: deploy-on-image
      serviceAccount: ci-builder
      repository:
        ref: acme-platform-images    # a Repository of type oci
        image:
          tags: {include: ["v*"], exclude: ["*-rc*"]}
      with:
        IMAGE: "{trigger.digest}"
    - name: verify-after-deploy
      serviceAccount: ci-builder
      event:                         # a tool's delivery event (cdevents.v1)
        types: [service.deployed]
        entities: {kinds: [component], within: [group:default/dev]}
      when: 'trigger.environment == "production"'
      with:
        SERVICE: "{trigger.entity}"
    - name: release-after-build
      serviceAccount: ci-builder
      workflowRun:                   # chain: when a run of build-service ends
        workflow: build-service
        statuses: [succeeded]
      # an approval before it deploys is a step of the engine's workflow,
      # such as a Dagu approval gate: the run waits there, kigumi shows it
```

In `spec`:

| Field | Type | Description |
|---|---|---|
| `type` | text | A short id the Workflows page groups by, such as `cicd` or `scaffold`. |
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`). |
| `engine` | text | The plugin that runs it, a `workflow.v1` provider, by its name in `kigumi.yml`. Required. |
| `workflow` | text | Its name in the engine, such as a Dagu DAG. Required. |
| `targets` | list of selectors | The entities it can be started from, in their Workflows tab, each an entity selector (see Entity selectors); an entity any of them selects has the workflow. An entry with `tiers`, `problems`, `me`, `my-groups` or a `filter` is asked of the catalog, as the user looking at the entity, which applies all of it; if the catalog cannot answer, it selects nothing. Without it, it shows on the Workflows page only. |
| `prefill` | mapping of text | Form fields filled from the entity it is started from, field name to template, such as `"{name}"` or `"{labels.env}"`; fields are `name`, `namespace`, `kind`, `spec.<field>`, `labels.<key>` and `annotations.<key>`. |
| `labels` | mapping of text | Labels for its runs, if the engine takes them, as templates with the fields of prefill, `{values.<field>}` for the form's values and `{entities.<field>.<path>}` for a field of the entity an entity field holds, as the user starting the run sees it. |
| `fields` | mapping | What kigumi adds to the engine's form fields, by field name. An `entity` field takes catalog entities: the form suggests those its `entity` selector selects, as the user may read them (`me` and `my-groups` are the user starting the run), and the engine asks the catalog, as that user, about each value, refusing one they may not read or the selector does not select, hands the run its full ref (`kind:namespace/name`, comma-separated when `multiple`), and adds it to what workflow.run.start is checked with. The field must be text in the engine. An entity field may also have `requires`, a permission name such as `workflows.field.use`: the user must hold it on each entity they pick, checked as them with the entity as the resource (its ref, in full) and the context `workflow`, this Workflow in full, `field`, the field's name, and `target`, the entity the run is for in full, left out when there is none. The form shows an entity they do not hold it on as one they cannot pick, and the engine refuses it when the run starts and when it is retried or run again; an engine that cannot ask permission.v1 refuses the run. A `picker` field takes the values of any picker.v1 picker, such as a region or a branch: the form draws that picker, and the engine asks its provider, as the user starting the run, to name each value (picker.v1 lookup), refusing one it answers as missing or not offered, and the run when the provider cannot answer. |
| `suspend` | mapping | Stops its scheduled runs, as a Kubernetes CronJob's suspend does: runs a schedule starts are skipped, while people may still start it. It is configuration, reviewed as the rest of the Workflow is; to stop a schedule now, as in an incident, pause it on the Workflow's page instead. kigumi does not change the engine for it: the run's gate step (kigumi workflow gate, see the workflows plugin) skips the run, so a Workflow whose engine runs no gate step is not suspended. After `until` its runs are no longer skipped, and the Workflow's status says to remove it. |
| `deployment` | mapping | Its runs are deployments: what the entity a run is for has live, and its history, on the entity's Deployments tab and for whatever else reads deployment-source.v1, through deployment-source-workflows. A run that succeeded deployed its version, live until a later one succeeds. Each is a parameter of the run, by its field name; an engine reports the ones asked for (workflow.v1 listRuns params). Only runs this Workflow's targets could be started for count, so a run labelled for another team's entity is not taken for its deployment. |
| `steps` | list of mappings | The pages of the form, each with a `title` and its `fields`. Without it, one page; fields in no step go on a last page. |
| `repositories` | list of mappings | The repositories its definition is kept in, each with the folder that holds it in a repository that holds more. |
| `triggers` | list of triggers | What starts its runs when something changes: a repository (a push, a pull request or a tag, filtered by branch and by the files changed, or an image pushed), another Workflow's run that ended, or a delivery event a tool sent, such as a service deployed. kigumi starts these runs itself, through the engine, when the scm plugin hears of the change from the git host, directly or through a forwarder such as Argo Events, or when a tool's event is taken in (cdevents.v1). Each run starts as the trigger's `serviceAccount` and goes through the run gate as any run does, so `suspend` and policies on workflow.run.start hold for it. A schedule is not one of these: it stays the engine's. |

#### Workflow: steps

Each item of `spec.steps`:

| Field | Type | Description |
|---|---|---|
| `title` | text | The page's title. |
| `fields` | list of text | The form's fields on the page, by their names in the engine. Required. |

#### Workflow: triggers

Each item of `spec.triggers`:

| Field | Type | Description |
|---|---|---|
| `name` | text | Its id, unique in the Workflow, in its decisions and its runs' trigger. Required. |
| `serviceAccount` | ref (`serviceaccount`) | Who its runs start as, a ServiceAccount the Workflow's owner also owns, whose `assumableBy` names the workflows plugin, which kigumi.yml lets assume accounts. It needs workflow.run.start on the Workflow, and to read the Repository and every entity a run is for; a trigger whose account lacks any of these starts nothing, and the Workflow's status says why. Required. |
| `workflowRun` | mapping | Start a run when a run of another Workflow ends, to chain them: build, then deploy. The service account needs workflow.run.read on that Workflow. Not with `repository` or `event`. |
| `event` | mapping | Start a run when a tool sends a delivery event about an entity, such as a service deployed or an incident detected, whichever tool it is (cdevents.v1, sent as CDEvents or through an IncomingWebhook). The service account needs cdevents.event.read on the entity, and to read it; an event about any other entity starts nothing. Not with `repository` or `workflowRun`. |
| `repository` | mapping | Which repository and which changes to it. At least one of `push`, `pullRequest` and `tag`, for a git Repository, or `image`, for an oci one; a kind of change it leaves out starts nothing. Not with `workflowRun` or `event`. |
| `when` | text | A CEL expression that must be true for a run to start, on top of the rest, such as `!trigger.actor.endsWith("[bot]")` or `trigger.files.exists(f, f.endsWith(".sql"))`. It has `trigger`, the change (event, ref, sha, actor, files, and for pull requests number, title, labels, source, draft; for workflowRun, run, workflow and status; for event, entity, outcome, name, environment, artifactId, url and data, the event's data in full), and `entity`, the entity the run is for, with matchedEntities, or the one an event is about. An expression that fails to run starts nothing, and the decision says why. |
| `debounce` | text | Wait this long after a change before starting, such as 2m: a newer change in the meantime, with the same concurrency key, replaces it, so a burst of pushes starts one run. 5s to 1h. |
| `rateLimit` | mapping | The most runs it starts in a minute; past it, changes start nothing and the Workflow's status says so. A guard against a loop or a flood, 30 when left out. |
| `target` | one of `workflow`, `matchedEntities` | workflow (the default): one run for the change. matchedEntities: one run for each entity its `targets` select whose repository folder holds a changed file, the deepest folder taking a file, as `kigumi catalog affected` answers; the run is for that entity. With `event`, one run for the entity the event is about, when its `targets` select it. |
| `fanOut` | mapping | For matchedEntities, the most runs one change starts; over it, none start and the Workflow's status says why. |
| `concurrency` | mapping | What happens when a change comes while a run it started for the same key is still going. queue (the default): the newer waits, and of several waiting only the newest runs. cancelPrevious: the older is stopped, where the engine can stop runs, else queued. allow: both run. The key is ref, the branch or tag; entity, the entity the run is for; or ref+entity. For an event, ref is the entity with the event's type, environment and name, so a deploy to staging never holds back one to production. |
| `with` | mapping of text | Values for the form's fields, field name to template. A template has the fields of `prefill`, of the entity the run is for or an event is about, and `{trigger.<field>}`: ref, the branch or tag's short name; sha, the commit; before, the commit before a push; repository, the Repository's ref; event, push, pullRequest, tag, image, workflowRun or a delivery event's type; number, a pull request's; actor, the git host's or registry's login of who pushed; for an image, tag, digest and image (`oci://<host>/<path>`); for a delivery event, entity, outcome, name, environment, artifactId, url, repositoryUrl and description. What a tool sent is its own text: quote it in the workflow's scripts. The run also gets all of them as KIGUMI_TRIGGER, one JSON object, where the workflow asks for it. |
| `reportStatus` | mapping | Report each run to the git host as a commit status (a check), pending when it starts, then success or failure. The scm plugin needs a credential that may write statuses on that host. |

#### Workflow: triggers.event

`spec.triggers[].event`:

| Field | Type | Description |
|---|---|---|
| `types` | list of text | The events, by what happened. Required. |
| `entities` | selector | Only events about entities this selector selects, as the service account reads them, such as `{kinds: [component], within: [group:default/dev]}`. Required, unless `target` is matchedEntities, when the Workflow's `targets` select them. |

#### Workflow: triggers.repository

`spec.triggers[].repository`:

| Field | Type | Description |
|---|---|---|
| `ref` | ref (`repository`) | The Repository. |
| `fromTargets` | boolean | The repositories of the entities its `targets` select, each at the folders they name: a change starts a run only when it touches one of their folders, for the monorepo shared by many services. Needs `targets` and `target: matchedEntities`. |
| `push` | mapping | Pushes to branches. |
| `pullRequest` | mapping | Pull requests (merge requests), opened or updated. |
| `image` | mapping | Images pushed to an oci Repository, which the registry plugin hears of from the registry. Needs `ref`, and is not with `push`, `pullRequest`, `tag` or `target: matchedEntities`. A run gets the tag and digest in `{trigger.tag}` and `{trigger.digest}`; deploy by the digest, which a tag pushed again cannot change. |
| `tag` | mapping | Tags pushed. |
| `onUnknownPaths` | one of `run`, `skip` | What to do when the files changed are not known in full, such as a push too big for the git host to list: run (the default), as if the paths matched, or skip. |
| `skipMarkers` | `default`, `none` or a mapping with `markers` | Commit messages that skip the run: default, the usual `[skip ci]`, `[ci skip]` and `***NO_CI***`; none; or your own list. The newest commit's message is read when the change is heard of and never kept. |

#### Workflow: triggers.repository.push

`spec.triggers[].repository.push`:

| Field | Type | Description |
|---|---|---|
| `branches` | globs | The branches, by short name such as `main` or `release/*`. |
| `paths` | globs | The files changed, relative to the repository's root; a push that changes none of them starts nothing. |

#### Workflow: triggers.repository.pullRequest

`spec.triggers[].repository.pullRequest`:

| Field | Type | Description |
|---|---|---|
| `branches` | globs | The branches they would merge into, by short name. |
| `paths` | globs | The files the pull request changes, relative to the repository's root. |
| `actions` | list of text | What happened to it; opened, synchronize (new commits) and reopened when left out. ready_for_review is a draft marked ready; labeled and unlabeled, a label added or removed. |
| `labels` | globs | Its labels: with `include`, one of its labels must match; with `exclude`, none may. Such as include `ci:full`, or exclude `do-not-build`. |
| `drafts` | one of `skip`, `run` | Whether draft pull requests start runs; skip when left out. |
| `forks` | one of `ignore`, `approve` | Pull requests from forks run code nobody in the team reviewed: ignore starts nothing for them (the default); approve waits until someone who may approve runs of the Workflow, not the pull request's author, approves each. |

#### Workflow: triggers.repository.tag

`spec.triggers[].repository.tag`:

| Field | Type | Description |
|---|---|---|
| `tags` | globs | The tags, by short name such as `v*`. |

### Documentation

A set of documentation pages, such as a guide, a runbook or decision records. The pages stay where they are written; the entity says where they are and what they document.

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
| `type` | text | What it is, by convention, not from a fixed set. Such as `guide`, `runbook`, `reference`, `adr`. |
| `lifecycle` | text | Where it is in its life, by convention, not from a fixed set. Such as `experimental`, `production`, `deprecated`. |
| `owner` | ref (`group` or `user`) | Who keeps it up to date, a group or a user (`user:<name>`). |
| `source` | text | Where the pages are, as `<scheme>:<location>` for the docs source of that scheme, such as `fs:handbook/payments` or `git:https://github.com/acme/payments#docs`. Required. |
| `documents` | list of refs (`component` or any kind) | What it documents; write `system:<name>` and so on for other kinds. Without it, it is about no entity in particular. |
| `siblings` | list of mappings | Other documentation next to this one, such as a repository checked out beside it, that relative links leave the source for: a link whose path, from the source's folder, is `path` or under it goes to the page of that Documentation at the rest of the path, as a `doc:` link does, and shows as text to a reader who may not read it. The longest `path` that matches wins. Other links that leave the source lead nowhere. |
| `repositories` | list of mappings | The repositories its pages are kept in, each with the folder that holds them in a repository that holds more. |

#### Documentation: siblings

Each item of `spec.siblings`:

| Field | Type | Description |
|---|---|---|
| `path` | text | Where the other documentation is, from the source's folder, starting with `..`, such as `../payments-api`. Such as `../payments-api`. Required. |
| `doc` | ref (`documentation`) | The Documentation at `path`. Required. |

### Schedule

When something applies, such as business hours, an on-call rotation's quiet hours, a maintenance window or a team's holidays: recurring `intervals`, in Alertmanager's time interval grammar, one-off `periods` and `recurrences` that count from a start, such as every two weeks, in `timezone`. It is active when any interval, period or occurrence is. Plugins read it by ref, such as a notification policy that mutes during it; kigumi ships no holiday data, so holidays are periods, written by hand or loaded from a calendar feed.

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
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`). Required. |
| `timezone` | text | The IANA time zone its times and dates are in. Such as `Asia/Tokyo`, `Europe/Stockholm`, `UTC`. Required. |
| `type` | text | What kind of schedule it is, which plugins may group it by, such as a calendar showing holidays apart from business hours. Any name; these are the usual ones. Such as `business-hours`, `holidays`, `maintenance`, `freeze`, `on-call`. |
| `intervals` | list of mappings | Recurring times, as Alertmanager's time intervals: each matches when all the fields it has match, a field it leaves out matching always. A range is `start:end`, both included, or one value. |
| `periods` | list of mappings | One-off times, such as holidays or a maintenance window. `start` and `end` are each a date, `2027-01-01`, or a time, `2027-01-01T22:00`, in `timezone` unless it says its offset. A date as `end` is included to the end of its day; a time is not. Without `end`, a date `start` is that one day. |
| `recurrences` | list of mappings | Repeating times that count from a start, which `intervals` cannot say: every other day, every two weeks, the last Friday of each month, every quarter from a date. Each occurrence is at `start`'s time of day and as long as `start` to `end`, by the clock in `timezone`, so a summer time change moves no occurrence. Occurrences fall every `every` units from `start`'s, on the days in each unit that the fields it has keep, from `start` on. A unit with no field saying which days takes `start`'s: weeks its weekday, months its day of the month, years its month and day. |

#### Schedule: intervals

Each item of `spec.intervals`:

| Field | Type | Description |
|---|---|---|
| `times` | list of mappings | Times of day, each from `start` (included) to `end` (not), as `HH:MM`, `end` up to `24:00`. A range never crosses midnight: `22:00`-`06:00` is two, `22:00`-`24:00` and `00:00`-`06:00`. |
| `weekdays` | list of text | Days of the week, such as `monday:friday` or `saturday`. |
| `daysOfMonth` | list of text or integers | Days of the month, 1 to 31, or counted back from its last day, -1 to -31, such as `1:5`, `15` or `-3:-1`. |
| `months` | list of text or integers | Months, by name or 1 to 12, such as `january:march` or `12`. |
| `years` | list of text or integers | Years, such as `2027` or `2027:2030`. |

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
| `start` | text | A date, `2027-01-01`, or a time, `2027-01-01T22:00`, with its offset or in `timezone`. Required. |
| `end` | text | A date, `2027-01-01`, or a time, `2027-01-01T22:00`, with its offset or in `timezone`. |
| `title` | text | What it is, such as `New Year's Day`. |

#### Schedule: recurrences

Each item of `spec.recurrences`:

| Field | Type | Description |
|---|---|---|
| `every` | mapping | How often: one unit, with how many of it, such as `{weeks: 2}`. Weeks run Monday to Sunday. Required. |
| `weekdays` | list of text | The days of the week it is on, such as `friday` or `monday:friday`. |
| `nth` | list of integers | Which of each weekday in its month, with `weekdays` and every months or years: 1 to 5, or -1 to -5 counted back from the month's end, so `weekdays: [friday]` with `nth: [-1]` is the last Friday. |
| `daysOfMonth` | list of text or integers | Days of the month it is on, 1 to 31, or counted back from its last day, -1 to -31, such as `1`, `1:5` or `-1`. |
| `months` | list of text or integers | Months it is on, by name or 1 to 12, such as `march` or `1:3`. |
| `start` | text | When it starts, a date or a time as a period's: units count from it and no occurrence is before it; a time gives each its time of day, a date makes each whole days. Required. |
| `end` | text | When the first time, from `start`, ends, as a period's end, which makes each occurrence as long: a date is included to the end of its day. Without it, a date `start` is one day; a time `start` needs it. At most 366 days. |
| `until` | text | The last day or time an occurrence may start, a date included to its end. Not with `count`. |
| `count` | integer | How many occurrences there are, before `except` takes any out. Not with `until`. |
| `except` | list of text | Days it is not on, though it would be, such as a holiday week, by the date an occurrence starts. |
| `title` | text | What it is, such as `Release freeze`. |

### Repository

Where code, configuration, images or charts are kept: a git repository, an OCI repository of a registry, or a Helm chart repository. Components, APIs, resources and others name the repositories they are kept in, with the folder for a repository that holds several. kigumi only declares it: tools act on it with their own access, and its credentials are named here by where they are kept, never written.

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
    read: {store: vault, key: repos/payments, property: token}
    write: {store: vault, key: repos/payments-deploy, property: token}
    webhook: {store: vault, key: repos/payments, property: webhookSecret}   # git only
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
    read: {store: vault, key: registries/ghcr, property: pull-token}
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
| `type` | one of `git`, `oci`, `helm` | What kind of repository it is: `git`, `oci` (an OCI registry's repository, such as container images) or `helm` (a Helm chart repository served over HTTPS). Required. |
| `url` | text | Where it is, and what it is known by: no two repositories have the same. For git, its https URL, the page or the clone URL, such as `https://github.com/acme/payments`; for helm, its https or `oci://` URL; for oci, `oci://` and the registry's host and repository, such as `oci://ghcr.io/acme/payments`. Never with a user name or password. Such as `https://github.com/acme/payments`, `oci://ghcr.io/acme/payments`. Required. |
| `sshUrl` | text | For git, its SSH clone URL, for tools that clone with an SSH key, such as `git@github.com:acme/payments.git`: of the same repository as `url`. Such as `git@github.com:acme/payments.git`. |
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`). Required. |
| `purpose` | text | What it holds, by convention, not from a fixed set. Such as `source`, `gitops`, `images`, `charts`, `config`, `docs`. |
| `lifecycle` | text | Where it is in its life, by convention, as a component's. `archived` is one that changes no more: what starts from its changes leaves it out. Who uses a `deprecated` one is warned. Such as `production`, `deprecated`, `archived`. |
| `defaultBranch` | text | For git, the branch changes are made to, such as `main`. Such as `main`. |
| `credentials` | mapping | Where the credentials tools use with it are kept, by store and key, never the credentials: `read` to read it, `write` to change it and, for git, `webhook`, the secret its host signs the events it sends with. |

### Other kinds

A kind that is not built in is a group's, as in Kubernetes: the plugin or organization that owns it names it with a group, a DNS name it owns (`acme.com`; `*.kigumi` for kigumi's own plugins), such as permission-rbac's `Policy` in `rbac.kigumi`. Two groups may each have a `Policy`; a catalog loads both. Its documents say the group and version in `apiVersion`:

```yaml
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: guard, namespace: kigumi-system}
spec: {}
```

The kind brings a schema: a JSON Schema of its `spec`, in YAML or JSON, naming the kind with `x-kigumi-kind` and its group and version with `x-kigumi-api-version`, one schema for each version. It may use the shared shapes below by their URL, such as `https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/ref`, and its own `$defs`. The plugin that reads the kind ships it; permission-rbac's are in its `schemas/`.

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

A field with `x-kigumi-default-kind` holds refs, as a built-in kind's `owner` does: one, or a list when it is an array or `$defs/refs`. It may be at any depth: in a mapping, or in each item of a list of mappings, such as a policy's `routes[].activeDuring`, the schema's own `$defs` followed; problems and relations name the place, such as `spec.routes[1].activeDuring`. It names the kind of a ref without one, `x-kigumi-allowed-kinds` the kinds its refs may name (any when left out), and `x-kigumi-relation` and `x-kigumi-inverse-relation` the relations it makes, from the entity and back. A field may also hold reserved values that are not refs, declared with `x-kigumi-ref-literals`, such as `["*"]` for everyone: kept as written, making no relation. A literal must not read as a ref.

Another kind's ref field names only the kinds it allows, built-in ones for a built-in kind. A kind may ask to be named there too, with `x-kigumi-ref-targets`: the ref fields of each kind that may name it, beyond their `x-kigumi-allowed-kinds`. The field must have `x-kigumi-allowed-kinds`; a field that allows any kind names it already.

```yaml
x-kigumi-kind: Database
x-kigumi-api-version: data.acme.com/v1
x-kigumi-ref-targets:
  component: [dependsOn]
  resource: [dependsOn]
```

A component may then depend on `database:payments-db`, its relations made as for any other target. Without the kind loaded, the ref is a problem, as any ref to a kind not allowed. Before adding a kind for something a built-in kind already is, such as a database, consider a `Resource` with its `type`: every field that names resources names it, with nothing to load.

A kind names the icon that shows its entities with `x-kigumi-icon`, one of kigumi's icons (`spec.Icons`, drawn in ui-shell's docs/icons), such as `x-kigumi-icon: shield`; any other name is an error when the schema loads. Without it, its entities show a plain dot. The colour is not the kind's to choose: the catalog gives each group one of a few muted colours, so a group's kinds share a colour and their icons tell them apart, and a group's kinds never take a built-in kind's colour. The operator may set either, by kind or by group, in the catalog's config (`kindStyles`).

A ref names such a kind with its group: `ticket.tickets.acme.com:default/t-1`, and that is how a catalog answers it, whatever else is installed. A file may leave the group out, `ticket:t-1`: a built-in kind's name means the built-in kind, then a kind of the group of the schema or document it is written in, then the kind of the one loaded group that has it; when several do, the ref is a problem that names the choices. So installing another group's kind never changes what a group's own files mean.

`kigumi catalog validate --extra-kind-schemas <dir>` loads the kinds of the schemas in `<dir>` and checks their entities against them, and `kigumi catalog schema --extra-kind-schemas <dir>` adds them for editors (`--kind ticket` for one). The catalog plugin loads them with `extraKindSchemas`: their ref fields make relations and its check operation checks their entities against them; `kigumi catalog schema --server <url>` prints the schema a running kigumi applies.

## Shared shapes

What several kinds' fields hold.

### Refs

An entity ref, `kind:namespace/name`, or a short form the field completes: `name`, `namespace/name` or `kind:name`. A kind that is not built in is named with its group, `policy.rbac.kigumi:name`, or without while no other loaded group has a kind of its name. Letter case does not matter. A field that holds refs says which kinds its refs may name, such as `ref (group or user)`: the first is the kind of a ref without one, and a ref to another kind is left out, with an error.

### repositories

The repositories it is kept in, each a Repository and, in a repository that holds more than it, the folder it is in. Each item of a kind's `spec.repositories`, such as a Component's:

| Field | Type | Description |
|---|---|---|
| `repository` | ref (`repository`) | The Repository. Required. |
| `path` | text | The folder it is in, relative to the repository's root, such as `services/payments`: no leading `/`, no `.` or `..` and no empty part. Left out, the whole repository. Such as `services/payments`. |

```yaml
spec:
  repositories:
    - repository: payments          # repository:<name>
      path: services/payments-api   # the folder it is in; left out, the whole repository
    - repository: payments-gitops
```

### secretRef

Where a secret is kept, never the secret: the store a secret-store provider names, the key in it and, for a key that holds several values, the one meant. A field that names a secret, such as a Repository's `spec.credentials.read`, holds one; another kind's schema names it by its URL, `https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/secretRef`, and the catalog finds it as it finds a built-in kind's.

| Field | Type | Description |
|---|---|---|
| `store` | text | The secret store, such as `vault`. Required. |
| `key` | text | The secret's key in the store, such as `repos/payments`. Required. |
| `property` | text | The value in the key, for a key that holds several, such as `token`. |

A secret itself is never written in the catalog. An entity with what looks like one anywhere in it, such as a private key, a GitHub, GitLab or Slack token, an AWS access key or a password in a URL, is not loaded, so it is not shown, kept in history or sent on; the problem names the field, never the value. Remove it from the file, rotate it, and name where it is kept instead.

### globs

Names matched by globs: `*` matches within one part between `/`, `**` any number of parts, `?` one character and `[abc]` one of those. A name matches when it matches an `include` (any, when there is none) and no `exclude`. A Workflow trigger's branches, tags and paths are globs:

| Field | Type | Description |
|---|---|---|
| `include` | list of text | The globs a name must match one of; any name, when left out. |
| `exclude` | list of text | The globs no name may match, even one an include matches. |

Each of these is checked against the matcher every plugin uses:

| Glob | Name | Matches | |
|---|---|---|---|
| `main` | `main` | yes | a name matches itself |
| `main` | `Main` | no | case counts |
| `release/*` | `release/1.2` | yes | `*` is any text within one part |
| `release/*` | `release/1.2/hotfix` | no | but not past a `/` |
| `services/**` | `services/payments/main.go` | yes | `**` is any number of parts |
| `services/**` | `services` | yes | none included |
| `**/*.md` | `README.md` | yes | so `**/` matches at the root too |
| `**/*.md` | `docs/guides/setup.md` | yes |  |
| `services/*/Dockerfile` | `services/payments/Dockerfile` | yes |  |
| `services/*/Dockerfile` | `services/payments/api/Dockerfile` | no | `*` is one part |
| `v?.*` | `v1.4` | yes | `?` is one character |
| `v[0-9]*` | `v12` | yes | `[0-9]` is one of a range |
| `v[!0]*` | `v0.9` | no | `[!0]` is any but those |
| `*.go` | `cmd/main.go` | no | a glob matches the whole path, from the root |

### profile

The `profile` of a User or Group:

| Field | Type | Description |
|---|---|---|
| `displayName` | text | The name to show. |
| `email` | text | The email address. |
| `picture` | text | An image URL. |
| `timezone` | text | The IANA time zone what is sent to them is written in: for a User, unless they chose one themselves; for a Group, what goes to the group as a whole, such as its email address, never its members' own. A zone name, not an offset. Such as `Europe/Berlin`. |

## Entity selectors

The schema is [selector.yml](../spec/catalog/selector.yml), for YAML or JSON.

Describes a set of catalog entities. Every field is optional and an empty selector matches every entity. Every field given must hold (AND); within one field any of its values may hold (OR), except the pairs of `labels`, `annotations` and `fields`, which must all hold. An entity that has no value for a field matches no pattern on it, not even `*`. A pattern is a glob: `*` matches any run of characters and nothing else is special, matched against the whole value. A selector may hold up to 50 values in each list, 256 characters in each string, and has no other fields than these.

| Field | Type | Description |
|---|---|---|
| `kinds` | list of kinds | Kinds the entity may be, such as `component` or `outgoingwebhook.notify.kigumi`. Matched exactly and without regard to letter case. A kind without a group resolves as the catalog does: a built-in kind first, else the one loaded group that has it. |
| `types` | list of patterns | Patterns of the entity's `spec.type`, such as `service` or `web-*`. Matched as a glob without regard to letter case. |
| `lifecycles` | list of patterns | Patterns of the entity's `spec.lifecycle`, such as `production`. Matched as a glob without regard to letter case. |
| `tiers` | list of tiers | Tiers of the environment the entity is in: its own `tier` when it is an Environment, else that of the Environment it is in. Matched exactly. |
| `namespaces` | list of patterns | Patterns of the entity's namespace, such as `team-*`. Matched as a glob, with letter case. |
| `names` | list of patterns | Patterns of the entity's name, such as `payments-*`. Matched as a glob, with letter case. |
| `tags` | list of patterns | Patterns of the entity's tags, such as `go` or `pci-*`. The entity needs one tag that matches one pattern. Matched as a glob, with letter case. |
| `labels` | mapping of patterns | Label keys and the pattern each one's value must match, such as `env: prod*`. The entity needs every key, with a matching value; `"*"` means any value, so the label only has to be there. Keys are matched exactly and values as a glob, both with letter case. |
| `annotations` | mapping of patterns | Annotation keys and the pattern each one's value must match, such as `kigumi/created-by: user:*`. Matched as `labels` are. |
| `owners` | list of refs (`group`, `me`, `my-groups`) | Refs of the entities that own the entity, those its `ownedBy` relations name. A ref without a kind is a group, and without a namespace is in `default`. `me` is the user making the request, and `my-groups` the groups the user is a direct member of, widened by `groupDepth`; both are taken from the caller's verified identity, so a selector that uses them matches nothing when there is no user. Write `group:default/me` for a group that is called me. |
| `systems` | list of refs (`system`) | Refs of the systems the entity is directly part of, those its `partOf` relations name, so a subsystem too but not what is in it. A ref without a kind is a system, and without a namespace is in `default`. |
| `environments` | list of refs (`environment`) | Refs of the environments the entity is in, those its `inEnvironment` relations name. A ref without a kind is an environment, and without a namespace is in `default`. |
| `within` | list of refs (any kind, named) | Refs of the entities the entity is inside, at any depth: those its chain of containment reaches, followed to the top however deep. That chain is its `partOf` relations (`domain`, `system`, `subdomainOf`, `subsystemOf`, `subcomponentOf`), its `childOf` ones (a group's `parent`) and its `instanceOf` one (an Instance's), so `domain:commerce` takes its subdomains, their systems, subsystems and components, their subcomponents and every instance of them. Not the entity itself. Each ref names its kind, such as `domain:commerce`, and without a namespace is in `default`. Only the catalog knows the chain: where it is not asked, a selector with it matches nothing. |
| `relations` | list of mappings | Relations the entity must have: each item holds when the entity has a relation of its `type` to one of its `targets`, such as `hasMember`, `dependsOn`, `memberOf` or `childOf`. Each item must hold. Up to 50 items. |
| `fields` | mapping of patterns | Dotted paths into the entity and the pattern the value there must match, such as `spec.region: eu-*`. A path starts with `metadata` or `spec`. The value, whether text, number or boolean, is read as text and matched as a glob, with letter case; `"*"` means any value, so the field only has to be there. Write a pattern in quotes, so YAML does not read it as a number or boolean. Up to 20 paths. |
| `problems` | one of `none`, `no-errors` | `none` matches an entity that has no problems, `no-errors` one that has no problems of severity error, as the catalog's validators found them. |
| `groupDepth` | integer | How far `my-groups` reaches. 0, the default, is the groups the user is a direct member of; a larger number also takes their parent groups, up to that many `childOf` steps. At most 5. |
| `not` | list of selectors | Selectors that exclude: an entity that matches any of them does not match. Up to 20, and none may have `not` itself. |
| `filter` | CEL text | A CEL expression that must give true, for entities the other fields select. It reads `entity`, the entity as catalog.v1 answers it (`apiVersion`, `kind`, `metadata`, `spec` and `relations`) and as the user making the request may see it, so a field a closed catalog hides from them is not there, and `user`, `{ref, groups}` of the verified caller, the groups as `my-groups` takes them, widened by `groupDepth`; `user` is null when the caller has no verified user, such as a guest, so write `user != null && ...` where that matters. It has CEL's standard functions and strings extension, `ref` and `tier`, as guides/expressions.md lists them. It fails closed: an expression that errors for an entity, such as a missing field, that costs more than 10000, or that does not give a bool, selects nothing of that entity, and is not an error for the query. One that does not compile, or gives another type than bool, is refused as an invalid selector. It may be in an entry of `not`. It is for selectors in a request's or a file's body; the query-string form of a selector has no filter, so that a link cannot bring CEL. An evaluator that cannot apply it, such as one without the user's view of an entity, refuses the selector. At most 2000 characters. |

### relations

Each item of `relations`:

| Field | Type | Description |
|---|---|---|
| `type` | text | The relation's type, such as `hasMember`. Matched exactly, with letter case. Required. |
| `targets` | list of full refs, `me` or `my-groups` | Refs the relation may point to, as full refs with their kind, such as `user:default/alice`, or `me` or `my-groups` as for `owners`. Up to 50, and at least one. Required. |

### Examples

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
