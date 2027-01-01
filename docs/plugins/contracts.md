<!-- Made from spec/capabilities by `go test -run TestContractsPage -update` in spec/. Edit those, not this file. -->

# Contracts

Every capability a plugin can provide or call. Each name links to its contract, with every operation and field.

- **Providers** is how many plugins can provide it at once. With `many`, callers [name the one they want](capabilities.md#many-providers).
- **Pages** says whether a page in the browser can call it, or only plugins and core.

[Calling capabilities](capabilities.md) and [Providing capabilities](providing.md) explain how to use them.

## Sign-in and access

| Contract | What it is for | Providers | Pages |
|---|---|---|---|
| [`auth.v1`](../../spec/capabilities/auth.v1/openapi.yml) | Sign people in | Many | No |
| [`cli-login.v1`](../../spec/capabilities/cli-login.v1/openapi.yml) | Sign in command-line tools | One | Yes |
| [`permission.v1`](../../spec/capabilities/permission.v1/openapi.yml) | Decide who can do what | One | No |
| [`signin-observer.v1`](../../spec/capabilities/signin-observer.v1/openapi.yml) | Hear who signs in | Many | No |
| [`token-exchange.v1`](../../spec/capabilities/token-exchange.v1/openapi.yml) | Give CI jobs a short-lived API token | One | Yes |

## Catalog

| Contract | What it is for | Providers | Pages |
|---|---|---|---|
| [`catalog-entity-ui.v1`](../../spec/capabilities/catalog-entity-ui.v1/openapi.yml) | Add tabs, cards and menu items to entity pages | Many | No |
| [`catalog-source.v1`](../../spec/capabilities/catalog-source.v1/openapi.yml) | Bring entities into the catalog | Many | No |
| [`catalog.v1`](../../spec/capabilities/catalog.v1/openapi.yml) | Find and read catalog entities | One | Yes |
| [`entity-defaults.v1`](../../spec/capabilities/entity-defaults.v1/openapi.yml) | Fill in fields that entities leave out | Many | No |
| [`entity-status.v1`](../../spec/capabilities/entity-status.v1/openapi.yml) | Report how an entity is doing | One | No |
| [`entity-validator.v1`](../../spec/capabilities/entity-validator.v1/openapi.yml) | Check entities beyond their schema | Many | No |
| [`fact-source.v1`](../../spec/capabilities/fact-source.v1/openapi.yml) | Offer facts about entities. Only a provider of `scorecard.v1` can call it | Many | No |
| [`scorecard.v1`](../../spec/capabilities/scorecard.v1/openapi.yml) | Measure entities against your standards | One | Yes |
| [`security-source.v1`](../../spec/capabilities/security-source.v1/openapi.yml) | Tell which security problems tools found | Many | Yes |
| [`software-source.v1`](../../spec/capabilities/software-source.v1/openapi.yml) | Tell what software an image or service contains | Many | No |

## Workflows and delivery

| Contract | What it is for | Providers | Pages |
|---|---|---|---|
| [`cdevents.v1`](../../spec/capabilities/cdevents.v1/openapi.yml) | Take in events from CI, deploy and test tools | One | Yes |
| [`deployment-source.v1`](../../spec/capabilities/deployment-source.v1/openapi.yml) | Tell what is deployed where | Many | No |
| [`registry.v1`](../../spec/capabilities/registry.v1/openapi.yml) | Connect artifact registries | One | Yes |
| [`scm.v1`](../../spec/capabilities/scm.v1/openapi.yml) | Connect git hosts | One | Yes |
| [`workflow.v1`](../../spec/capabilities/workflow.v1/openapi.yml) | Start and follow workflow runs in an engine | Many | No |

## Secrets

| Contract | What it is for | Providers | Pages |
|---|---|---|---|
| [`secret-store.v1`](../../spec/capabilities/secret-store.v1/openapi.yml) | Connect a secret backend, such as Vault. Only a provider of `secrets.v1` can call it | Many | No |
| [`secrets.v1`](../../spec/capabilities/secrets.v1/openapi.yml) | List the secrets a team has, never their values | One | No |

## Docs

| Contract | What it is for | Providers | Pages |
|---|---|---|---|
| [`diagram.v1`](../../spec/capabilities/diagram.v1/openapi.yml) | Draw diagrams from text | Many | No |
| [`docs-source.v1`](../../spec/capabilities/docs-source.v1/openapi.yml) | Fetch documentation pages | Many | No |

## Notifications and calendar

| Contract | What it is for | Providers | Pages |
|---|---|---|---|
| [`calendar-source.v1`](../../spec/capabilities/calendar-source.v1/openapi.yml) | Put events on the calendar | Many | No |
| [`inbox.v1`](../../spec/capabilities/inbox.v1/openapi.yml) | Show a person their latest notifications | One | Yes |
| [`notify-channel.v1`](../../spec/capabilities/notify-channel.v1/openapi.yml) | Deliver notifications to a channel, such as email | Many | No |
| [`notify.v1`](../../spec/capabilities/notify.v1/openapi.yml) | Send notifications to people and teams | One | No |

## User interface

| Contract | What it is for | Providers | Pages |
|---|---|---|---|
| [`badge.v1`](../../spec/capabilities/badge.v1/openapi.yml) | Show a count beside a tab or menu item | Many | Yes |
| [`picker.v1`](../../spec/capabilities/picker.v1/openapi.yml) | Suggest values in a form field | Many | Yes |
| [`ui.v1`](../../spec/capabilities/ui.v1/openapi.yml) | Give every page its look and navigation | One | No |

## Audit

| Contract | What it is for | Providers | Pages |
|---|---|---|---|
| [`audit-sink.v1`](../../spec/capabilities/audit-sink.v1/openapi.yml) | Send the audit log somewhere else as well | Many | No |
