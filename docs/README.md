# kigumi documentation

kigumi is an internal developer platform made of plugins. Your teams get one place to find what you run, who owns it, how it works, and to start routine tasks themselves.

**New here?** Follow [Getting started](getting-started.md) and build your own portal in about fifteen minutes. Then read [Concepts](concepts.md), the ideas behind it on one page. [Architecture](architecture.md) shows in diagrams how requests, sign-in, permissions and events work.

## Use a portal

Your company has kigumi, and you want to get something done.

- [Using kigumi](using-kigumi.md): find a service, add yours, start a workflow, make an API token
- [Catalog entities](catalog-entities.md): every kind of thing you can describe, and its fields
- [Command line](cli.md): use kigumi from a terminal or from CI

## Run a portal

You set kigumi up and keep it running.

- [Getting started](getting-started.md): from an empty folder to a working portal
- [Configuration](configuration.md): `kigumi.yml`, from a small file to every option
- [Running in containers](containers.md)
- [kigumi on Kubernetes](kubernetes.md)
- [Operations](operations.md): high availability, backup, alerts, failures, metrics, logs and the audit log
- [Observability](observability.md): traces, metrics and logs with OpenTelemetry and Grafana
- [Troubleshooting](troubleshooting.md): what an error means, and what to do
- [Compliance](compliance.md): the SOC 2 and ISO 27001 controls kigumi supports
- [Time zones](time-zones.md)

Each plugin's settings are in its own README, in [kigumi-plugins](https://kigumi.sadman.xyz/kigumi-plugins).

## Build on kigumi

You write a plugin, or connect a tool.

1. [Your first plugin](plugin-development.md): one Go file, in ten minutes
2. [Build a plugin for your portal](plugins/tutorial.md): who is asking, the catalog and permissions
3. [Guides](plugin-development.md#guides): one for each task, such as events, audit or testing

To look things up:

- [Contracts](../spec): the OpenAPI files of core, plugins and every capability
- [Audit events](audit-events.md): every kind of audit event and its fields
- [Changelog](../CHANGELOG.md): what each version changed, and what to do when you upgrade

## Improve these docs

Something is wrong or hard to follow? That is a bug: please report it. If you want to fix it yourself, the [style guide](STYLE.md) is one page.
