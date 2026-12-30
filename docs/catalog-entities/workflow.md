<!-- Made from spec/catalog's schemas, examples/*.yaml and readme_test.go by `go test ./catalog -update` in spec/. Edit those, not this file. -->

# Workflow

Something people can start: a form, then a run in a workflow engine.

The engine gives the form's fields. `steps` only arranges them into pages.

```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata: {name: restart-service}
spec:
  owner: platform
  engine: workflow-dagu         # the engine plugin, by its name in kigumi.yml
  workflow: restart-service     # its name in the engine
  targets:                      # people can start it from a service's page
    - {kinds: [component], types: [service]}
  prefill:
    SERVICE: "{name}"
```

[Examples](#examples) at the end show every field: a form, a deploy, and a build with triggers.

## spec

| Field | Type | Description |
|---|---|---|
| `type` | text | A short id that the Workflows page groups by, such as `cicd` or `scaffold`. |
| `owner` | ref (`group` or `user`) | Who is responsible for it: a group, or a user written `user:<name>`. |
| `engine` | text | The plugin that runs it: a `workflow.v1` provider, by its name in `kigumi.yml`. Required. |
| `workflow` | text | Its name in the engine, such as a Dagu DAG. Required. |
| `targets` | list of selectors | The entities people can start it from, on their Workflows tab. One matching selector is enough. Without it, only the Workflows page shows it. |
| `prefill` | mapping of text | Form fields to fill in from the entity the run is started from, by field name, such as `SERVICE: "{name}"`. |
| `labels` | mapping of text | Labels for its runs, if the engine takes them. Each value is a template. |
| `fields` | mapping | What kigumi adds to the engine's form fields, by field name. |
| `suspend` | mapping | Stops the runs a schedule starts, like `suspend` of a Kubernetes CronJob. People can still start it. |
| `deployment` | mapping | Makes its runs count as deployments: which version an entity has live, and its history. |
| `steps` | list of mappings | The pages of the form. Without it, there is one page. Fields in no step go on a last page. |
| `repositories` | list of mappings | The repositories its definition is kept in. Give a `path` for one that also holds other things. |
| `secrets` | mapping | The secrets its runs need, by the name a step finds them under. A run gets where each one is kept, never its value. The step reads it there with its own access. |
| `triggers` | list of triggers | Starts runs when something changes: a repository, another Workflow's run, or something a tool reports. |

**`targets`**

Each item is an entity selector. When one has `tiers`, `problems`, `me`, `my-groups` or a `filter`, the catalog applies it for the user looking at the entity. If the catalog can't answer, that selector matches nothing.

**`prefill`**

A template can use `{name}`, `{namespace}`, `{kind}`, `{spec.<field>}`, `{labels.<key>}` and `{annotations.<key>}`.

**`labels`**

A template can use:

- the fields of `prefill`
- `{values.<field>}`: a value from the form
- `{entities.<field>.<path>}`: a field of the entity picked in an entity field, as the user starting the run sees it

**`fields`**

An `entity` field takes catalog entities, and a `picker` field takes the values of any picker, such as regions. The form offers the choices. The engine checks each value again, as the user starting the run.

The field must be text in the engine.

**`suspend`**

This is configuration, reviewed like the rest of the Workflow. To stop a schedule at once, such as in an incident, pause it in the engine. The Workflow's page then shows it as paused.

kigumi changes nothing in the engine. The run's gate step (`kigumi workflow gate`) skips the run, so this has no effect in a workflow without that step. The workflows plugin's README explains the gate.

**`deployment`**

They show on the entity's Deployments tab, and to anything else that reads deployment-source.v1. deployment-source-workflows provides them.

- A run that succeeded deployed its version. It is live until a later run succeeds.
- Each field here names a form field, whose value the run had. The engine reports it with the run (`params` of workflow.v1 listRuns).
- Only runs for entities that `targets` select count. A run labelled for another team's entity is not its deployment.

**`secrets`**

It can only name stores the Workflow's owner can use. Who starts the run makes no difference.

**`triggers`**

- `repository`: a push, a pull request or a tag, filtered by branch and by the files changed. Or an image pushed.
- `workflowRun`: a run of another Workflow ended.
- `event`: a tool sent a delivery event, such as a service deployed.

kigumi starts these runs through the engine. It hears of repository changes from the scm plugin, directly from the git host or through a forwarder such as Argo Events. Tools' events come in through cdevents.v1.

Each run starts as the trigger's `serviceAccount` and passes the run gate, as every run does. So `suspend` and policies on workflow.run.start apply to it.

Schedules are not triggers. They stay in the engine.

## Form pages

Each item of `spec.steps`:

| Field | Type | Description |
|---|---|---|
| `title` | text | The page's title. |
| `fields` | list of text | The form's fields on the page, by their names in the engine. Required. |

## Form fields

Each value of `spec.fields`:

| Field | Type | Description |
|---|---|---|
| `picker` | mapping | Takes the values of a picker instead of entities. Name the picker with `name` or `source`. |
| `entity` | selector | The entities the field takes: an entity selector with `kinds`. A ref without a kind takes the first one. |
| `multiple` | boolean | Whether the field takes several entities or values. The run gets them separated by commas. |
| `requires` | text | A permission the user must hold on each entity they pick, such as `workflows.field.use`. It decides which entities a person may use here, apart from which they may read. |
| `discover` | boolean | Also offers entities the user may find but not read, such as a repository they ask access to. |
| `where` | mapping | Narrows the entities for each run, from the entity the run is for or from other fields. The field takes what both `entity` and `where` select. |
| `maxItems` | integer | How many entities or values a `multiple` field takes. Without it, 10. |

**`picker`**

The form shows the picker. When a run starts, is retried or is run again, the engine asks the picker's provider about each value, as the user starting the run (picker.v1 lookup). It refuses a value the provider answers as missing or not offered. If the provider can't answer, it refuses the run.

The provider must support lookup. Not with `entity`, `requires`, `discover` or `where`.

**`entity`**

The form suggests the entities the selector selects and the user may read. `me` and `my-groups` are the user starting the run.

The engine checks each value with the catalog, as that user. It refuses one they may not read or the selector doesn't select.

The run gets full refs, `kind:namespace/name`. They are also part of what workflow.run.start is checked with.

**`requires`**

The form shows an entity without the permission as one they can't pick. The engine refuses it when the run starts, is retried or is run again, also when permission.v1 can't answer.

The check is made as the user. Its resource is the picked entity: type `catalog-entity`, its ref, and the entity in full as its attributes. Its context has:

- `workflow`: this Workflow in full
- `field`: the field's name
- `target`: the entity the run is for in full, left out when there is none

**`discover`**

Finding is its own permission, catalog.entity.discover, checked as the user. Without it, they see none of these.

The form shows them as limited rows, with only what finding shows. That works only when `entity` and `where` use nothing but `kinds`, `namespaces`, `names` and `owners`. A search covers names and titles.

The engine checks such a value the same way. The run gets its full ref and nothing more. The permission check on the run reads the entity in full.

Not with `requires`, which needs the entity read.

**`where`**

It is shaped like an entity selector whose texts are templates. A template can use:

- the fields of `prefill`, from the entity the run is for, such as `{spec.system}`
- `{values.<field>}`: what the form gave another field. `owners: ["{values.TEAM}"]` offers what the team picked in TEAM owns.
- `{entities.<field>.<path>}`: a field of the entity picked in another field, as the user sees it, such as `names: ["{entities.SERVICE.spec.environment|name}"]`. That field must take one entity and have no `discover`.

A list item that is one whole template, and names a `multiple` entity field, becomes one item for each entity picked.

While a template can't be filled in, the field takes no value: the run has no entity, a field it names is empty, or the entity lacks the field. The form asks for that other field first, and the engine refuses a value.

What it may have:

- It has no `kinds`, `tiers`, `problems`, `groupDepth`, `not` or `filter`.
- It can't repeat a selector field that `entity` has. Only `relations` can be in both, and they add up.
- `me` and `my-groups` work in `owners` and in a relation's `targets`. A relation's `type` can't be a template.
- A field can't name itself, nor another entity field that names it.
- A text has at most 1000 characters, and a list at most 50 items.

### Picker fields

`picker` of a form field:

| Field | Type | Description |
|---|---|---|
| `name` | text | A picker named in kigumi.yml (`pickers`), such as `user` or `region`. The operator then decides which plugin answers. |
| `source` | text | The picker as `<plugin>/<id>`, such as `picker-static/regions`. |
| `params` | mapping | The picker's parameters, as its listing declares them. Each is text or a list of text. |
| `depends` | list of text | Other form fields that narrow the picker's values. The form asks for them first. |

**`name`**

It takes no `params`, since the name may point to another plugin.

**`params`**

A value can be a template of the entity the run is for, with the fields of `prefill`, such as `{spec.cloud}`.

The field takes no value while a template can't be filled in, because the run has no entity or the entity lacks the field.

`q`, `limit`, `cursor`, `value` and `values` are reserved for the caller.

**`depends`**

The picker gets each as `values=<field>=<value>`, from the form and again from the engine.

## Suspend

`spec.suspend`:

| Field | Type | Description |
|---|---|---|
| `enabled` | boolean | Whether its scheduled runs are skipped. Required. |
| `reason` | text | Why, for the Workflow's team and people who see a skipped run. Everyone who may read the Workflow can read it. |
| `until` | time (RFC 3339) | When scheduled runs stop being skipped: a date and time with its offset, such as `2026-12-01T09:00:00+09:00`. |

**`until`**

After that, the Workflow's status asks you to remove `suspend`.

## Deployment

`spec.deployment`:

| Field | Type | Description |
|---|---|---|
| `version` | text | The form field that holds the version deployed, such as `VERSION`. Required. |
| `revision` | text | The form field that holds the source revision deployed, such as a commit. Give it when that is not the version. |
| `image` | text | The form field that holds the image deployed, with its registry and its tag or digest, such as `ghcr.io/acme/receipts:1.4.2`. kigumi then looks up what software is live. |
| `environment` | text | The entity field that holds the Environment deployed to. For a Workflow that is started on a component and deploys it to one of its environments. |

**`environment`**

The run is then a deployment of the component's instance in that Environment, by the instance's `spec.environment`. If there is no such instance, it is a deployment of the component.

## Triggers

Each item of `spec.triggers`:

| Field | Type | Description |
|---|---|---|
| `name` | text | Its id, unique in the Workflow. The trigger's decisions and its runs show it. Required. |
| `serviceAccount` | ref (`serviceaccount`) | The ServiceAccount its runs start as. The Workflow's owner must own it too. Required. |
| `workflowRun` | mapping | Starts a run when a run of another Workflow ends, such as to deploy after a build. |
| `event` | mapping | Starts a run when a tool sends a delivery event about an entity, such as a service deployed or an incident detected. |
| `repository` | mapping | Starts a run when a repository changes. It names the repository and which changes count. |
| `when` | text | A CEL expression that must be true for a run to start, besides everything else, such as `!trigger.actor.endsWith("[bot]")`. |
| `debounce` | text | How long to wait after a change before starting a run, from `5s` to `1h`, such as `2m`. |
| `rateLimit` | mapping | The most runs it starts in a minute (`perMinute`), as a guard against loops and floods. Without it, 30. |
| `target` | one of `workflow`, `matchedEntities` | Whether a change starts one run, or one for each entity it touches. |
| `fanOut` | mapping | With `matchedEntities`, the most runs one change may start (`max`). Without it, 20. If a change would start more, none start, and the Workflow's status gives the reason. |
| `concurrency` | mapping | What to do when a change comes while the run for an earlier one is still going. |
| `with` | mapping of text | Values for the form's fields, by field name, such as `BRANCH: "{trigger.ref}"`. Each value is a template. |
| `reportStatus` | mapping | Shows each run on the commit at the git host, as a status (a check), when `enabled` is `true`. |

**`serviceAccount`**

The account must:

- name the workflows plugin in `assumableBy`, and kigumi.yml must let that plugin assume accounts
- hold workflow.run.start on the Workflow
- be allowed to read the Repository and every entity a run is for

If any of these is missing, the trigger starts nothing, and the Workflow's status gives the reason.

**`workflowRun`**

The service account needs workflow.run.read on that Workflow. Not with `repository` or `event`.

**`event`**

Any tool can send them through cdevents.v1, as CDEvents or through an IncomingWebhook.

The service account must be allowed to read the entity and hold cdevents.event.read on it. An event about any other entity starts nothing.

Not with `repository` or `workflowRun`.

**`repository`**

Give at least one kind of change. Those you leave out start nothing.

- For a git Repository: `push`, `pullRequest` or `tag`.
- For an oci Repository: `image`.

Not with `workflowRun` or `event`.

**`when`**

It can use two things:

- `trigger`: the change.
- `entity`: the entity the run is for, with `matchedEntities`, or the one an event is about.

What `trigger` has depends on what started it, besides `event`:

- a git change: `ref`, `sha`, `actor` and `files`
- a pull request, also: `number`, `title`, `labels`, `source` and `draft`
- an image: `tag`, `digest`, `image` and `actor`
- `workflowRun`: `run`, `workflow` and `status`
- `event`: `entity`, `outcome`, `name`, `environment`, `artifactId`, `url`, `repositoryUrl`, `description` and `data`, the event's data in full

Another example, for changes to SQL files: `trigger.files.exists(f, f.endsWith(".sql"))`.

If the expression fails, no run starts, and the decision gives the reason.

**`debounce`**

A newer change with the same concurrency key replaces the one that waits, so a burst of pushes starts one run.

**`rateLimit`**

Changes beyond that start nothing, and the Workflow's status reports it.

**`target`**

- `workflow`, the default: one run for the change.
- `matchedEntities`: one run for each entity that `targets` select and whose repository folder has a changed file. With `event`, one run for the entity the event is about, when `targets` select it.

When folders are nested, a file counts for the deepest one, as in `kigumi catalog affected`.

**`concurrency`**

`policy` decides, among runs with the same `key`:

- `queue`, the default: the newer run waits. If several wait, only the newest runs.
- `cancelPrevious`: the older run is stopped. If the engine can't stop runs, the newer one waits.
- `allow`: both run.

`key` is one of:

- `ref`, the default: the branch or tag. For an event, its entity, type, environment and name, so a deploy to staging never holds back one to production.
- `entity`: the entity the run is for.
- `ref+entity`: both.

**`with`**

A template can use the fields of `prefill`, from the entity the run is for or the event is about. It can also use `{trigger.<field>}`:

- `event`: `push`, `pullRequest`, `tag`, `image`, `workflowRun`, or the type of a delivery event
- `ref`: the short name of the branch or tag
- `sha`: the commit, but not for an image
- `before`: the commit before a push
- `repository`: the Repository's ref
- `number`: a pull request's number
- `actor`: who made the change, by their login at the git host or registry
- for an image: `tag`, `digest` and `image` (`oci://<host>/<path>`)
- for a delivery event: `entity`, `outcome`, `name`, `environment`, `artifactId`, `url`, `repositoryUrl` and `description`

A tool chooses the text it sends, so quote these values in the workflow's scripts.

A workflow that asks for `KIGUMI_TRIGGER` gets all of them as one JSON object.

**`reportStatus`**

The status is pending when the run starts, then success or failure. `context` is its name on the host. Without it, the name is `kigumi/<trigger name>`.

The scm plugin needs a credential that may write statuses on that host.

### Repository changes

`repository` of a trigger:

| Field | Type | Description |
|---|---|---|
| `ref` | ref (`repository`) | The Repository. Give this or `fromTargets`. |
| `fromTargets` | boolean | Uses the repositories of the entities that `targets` select, each at the folder it names. Made for a monorepo that many services share. |
| `push` | mapping | Pushes to branches. |
| `pullRequest` | mapping | Pull requests (merge requests) that are opened or updated. |
| `image` | mapping | Images pushed to an oci Repository. The registry plugin hears of them from the registry. |
| `tag` | mapping | Tags pushed. |
| `onUnknownPaths` | one of `run`, `skip` | What to do when the full list of changed files is not known, such as for a push too big for the git host to list. |
| `skipMarkers` | `default`, `none` or a mapping with `markers` | Words in a commit message that skip the run. |

**`fromTargets`**

A change starts a run only when it touches one of those folders. Needs `targets` and `target: matchedEntities`.

**`image`**

It needs `ref`, and `tags` can filter it. Not with `push`, `pullRequest`, `tag` or `target: matchedEntities`.

A run gets the tag as `{trigger.tag}` and the digest as `{trigger.digest}`. Deploy by digest: a tag can be pushed again for another image.

**`onUnknownPaths`**

`run`, the default, starts runs as if the paths matched. `skip` starts nothing.

**`skipMarkers`**

- `default`: `[skip ci]`, `[ci skip]` and `***NO_CI***`
- `none`: no words
- `{markers: [...]}`: your own list

Only the newest commit's message counts. It is read when the change arrives and never kept.

#### Pushes

`repository.push`:

| Field | Type | Description |
|---|---|---|
| `branches` | globs | The branches, by short name, such as `main` or `release/*`. |
| `paths` | globs | The files changed, from the repository's root. A push that changes none of them starts nothing. |

#### Pull requests

`repository.pullRequest`:

| Field | Type | Description |
|---|---|---|
| `branches` | globs | The branches they would merge into, by short name. |
| `paths` | globs | The files the pull request changes, from the repository's root. |
| `actions` | list of text | What happened to it. Without it, `opened`, `synchronize` and `reopened`. |
| `labels` | globs | Its labels. With `include`, one of its labels must match. With `exclude`, none may. |
| `drafts` | one of `skip`, `run` | Whether draft pull requests start runs. `skip` is the default. |
| `forks` | one of `ignore`, `approve` | What to do with pull requests from forks. They run code that nobody in the team has reviewed. |

**`actions`**

- `synchronize`: it has new commits.
- `ready_for_review`: a draft was marked ready.
- `labeled`, `unlabeled`: a label was added or removed.

**`labels`**

For example, include `ci:full` or exclude `do-not-build`.

**`forks`**

- `ignore`, the default: start nothing.
- `approve`: wait until someone approves each one. That person must be allowed to approve runs of the Workflow. kigumi knows the author only by their git host login, so it can't stop someone from approving their own.

#### Tags

`repository.tag`:

| Field | Type | Description |
|---|---|---|
| `tags` | globs | The tags, by short name, such as `v*`. |

#### Images

`repository.image`:

| Field | Type | Description |
|---|---|---|
| `tags` | globs | The tags, such as `v*`. A push by digest alone, without a tag, starts nothing. |

### Another Workflow's runs

`workflowRun` of a trigger:

| Field | Type | Description |
|---|---|---|
| `workflow` | ref (`workflow`) | The Workflow whose runs it follows. Required. |
| `statuses` | list of any of `succeeded`, `failed`, `cancelled` | How that run must have ended. Without it, `succeeded`. |

### Tools' events

`event` of a trigger:

| Field | Type | Description |
|---|---|---|
| `types` | list of text | Which events, by what happened. Required. |
| `entities` | selector | Only events about entities this selector selects, such as `{kinds: [component], owners: [group:default/dev]}`. The entities are read as the service account. |

**`entities`**

Required, unless `target` is `matchedEntities`. The Workflow's `targets` then select them.

## Globs

A trigger's branches, tags, paths and labels are globs.

Filters names such as branches, tags or files. A name matches when it matches an `include` and no `exclude`.

In a glob:

- `*` matches within one part between `/`
- `**` matches any number of parts
- `?` matches one character
- `[abc]` matches one of those characters

| Field | Type | Description |
|---|---|---|
| `include` | list of text | A name must match one of these. Without it, any name matches. |
| `exclude` | list of text | A name must match none of these, even when it matches an `include`. |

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

## Examples

Together, these have every field. They are checked against the schema.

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
    image: IMAGE                     # and the image, so its software is known
    environment: ENVIRONMENT         # the Environment deployed to: the run is its instance there's
  secrets:                           # a run gets where they are kept, never the values
    gitToken: {store: platform-prod, key: github, property: token}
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
        entities: {kinds: [component], owners: [group:default/dev]}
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
