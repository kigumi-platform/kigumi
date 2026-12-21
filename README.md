# kigumi

A minimal, plugin-first internal developer platform.

*Kigumi* (木組み) is Japanese wood joinery: pieces that interlock by shape, with no nails or glue. kigumi works the same way. A small core runs plugins, routes traffic to them and signs who the caller is. Everything else, from sign-in to the software catalog, is a plugin that fits by contract, written in any language.

> **Status:** early development. APIs will change.

## Why kigumi

- **Small core.** One static Go binary and one YAML file. Nothing to build or bundle.
- **Everything is a plugin.** Even the catalog and sign-in can be replaced.
- **Any language.** A plugin is an HTTP server. No framework, no shared build.
- **Secure by default.** Signed identities on every request, default-deny permissions, sandboxed UI extensions, fails closed.
- **Upgrade one piece at a time.** Plugins are separate processes with versioned contracts.

| | What it is | Where kigumi differs |
|---|---|---|
| Backstage | Plugin-based portal (Node/React) | Catalog is core, and frontend and backend are built and upgraded together. kigumi's catalog is a plugin, and each plugin upgrades alone |
| OpenChoreo | Kubernetes-native platform (Go) | Opinionated and runtime-first. kigumi is a portal kernel you compose |
| Port, Cortex, OpsLevel | Hosted portals | Closed, not extensible at the core |

## Plugins

First-party plugins live in [kigumi-plugins](https://kigumi.sadman.xyz/kigumi-plugins):

- **Sign-in:** single sign-on (OIDC), passwords, guest access
- **Software catalog:** services, APIs, teams and people from git or directories, with relations, search and extensible entity pages
- **Workflows:** self-service forms that start runs on a workflow engine, with live runs and logs on catalog pages
- **Platform:** role-based access control, branding and navigation, API docs

## Quick start

The fastest way to see kigumi is the demo, with every first-party plugin, sample data and test users. It needs Go, git and curl, and [kigumi-plugins](https://kigumi.sadman.xyz/kigumi-plugins) checked out next to this repository.

```sh
git clone https://kigumi.sadman.xyz/kigumi-plugins ../kigumi-plugins
make demo
```

Open http://127.0.0.1:8080 and sign in:

| User | Password | Group |
|---|---|---|
| `alice` | `alicepass` | admins: everything |
| `bob` | `bobpass1` | dev |
| `carol@example.com` | `carolpass` | dev, through single sign-on |

The [demo guide](https://kigumi.sadman.xyz/kigumi-plugins) (`examples/demo/README.md` in kigumi-plugins) has every login, what to try, and how to reset.

## Configuration

Everything is in one `kigumi.yml`:

```yaml
apiVersion: kigumi/v1

server:
  baseUrl: https://idp.example.com

auth:
  users: catalog              # groups and profiles from the catalog

plugins:
  - name: auth-oidc
    run: ./kigumi-plugins/auth-oidc/bin/auth-oidc
    trustRoot: true
    config:
      issuer: https://sso.example.com/realms/acme
      clientId: kigumi
      clientSecretFile: /etc/kigumi/oidc-client-secret
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
    trustRoot: true
  - name: catalog-source-git
    run: ./kigumi-plugins/catalog-source-git/bin/catalog-source-git
    config:
      url: https://git.example.com/platform/catalog.git
  - name: permission-rbac
    run: ./kigumi-plugins/permission-rbac/bin/permission-rbac
    trustRoot: true
    config:
      sources:
        - files: {dir: /etc/kigumi/policies}
```

- Each plugin's `config` is validated against its schema before kigumi starts.
- `${VAR}` reads from the environment, so secrets stay out of the file.
- `run:` lets kigumi start and supervise a plugin. `url:` connects to one running elsewhere, such as a sidecar.

Check a config without starting anything:

```sh
kigumi validate -c kigumi.yml
```

See [Configuration](docs/configuration.md) for every option, and [`examples/kigumi.yml`](examples/kigumi.yml) for a commented example.

## How it works

```mermaid
flowchart TB
    user(["Browser / CLI"]) --> core(["kigumi core<br/><small>routing · identity · capability proxy</small>"])

    subgraph signin["Sign-in"]
        direction LR
        oidc("auth-oidc")
        basic("auth-basic")
        guest("auth-guest")
    end

    subgraph platform["Platform"]
        direction LR
        rbac("permission-rbac")
        shell("ui-shell")
        apiref("api-docs")
    end

    subgraph catalogArea["Software catalog"]
        catalog("catalog")
        srcgit("catalog-source-git")
        srcfs("catalog-source-fs")
        apidocs("catalog-api-docs")
    end

    subgraph wf["Workflows"]
        workflows("workflows")
        wfdagu("workflow-dagu")
    end

    subgraph external["External systems"]
        direction LR
        idp[("Identity provider")]
        git[("Git")]
        dagu[("Dagu")]
    end

    core -- "auth.v1" --> signin
    core -- "permission.v1 · ui.v1" --> platform
    core --> catalog
    catalog -- "catalog-source.v1" --> srcgit & srcfs
    catalog -- "catalog-entity-ui.v1" --> apidocs & workflows
    workflows -- "workflow.v1" --> wfdagu
    oidc --> idp
    srcgit --> git
    wfdagu --> dagu

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#2563eb2e,stroke:#2563eb,stroke-width:2px
    classDef signin fill:#db27771f,stroke:#db2777,stroke-width:1.5px
    classDef catalog fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef workflow fill:#16a34a1f,stroke:#16a34a,stroke-width:1.5px
    classDef platform fill:#d977061f,stroke:#d97706,stroke-width:1.5px
    classDef ext fill:#64748b1a,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3
    linkStyle default stroke:#94a3b8,stroke-width:1.5px
    class user user
    class core core
    class oidc,basic,guest signin
    class catalog,srcgit,srcfs,apidocs catalog
    class workflows,wfdagu workflow
    class rbac,shell,apiref platform
    class idp,git,dagu ext
    style signin fill:#db27770a,stroke:#db277780,stroke-width:1px
    style platform fill:#d977060a,stroke:#d9770680,stroke-width:1px
    style catalogArea fill:#7c3aed0a,stroke:#7c3aed80,stroke-width:1px
    style wf fill:#16a34a0a,stroke:#16a34a80,stroke-width:1px
    style external fill:#64748b0a,stroke:#64748b80,stroke-width:1px
```

Each arrow is a contract, labelled with its capability, from the plugin that uses it to the ones that provide it. All calls go through core. Most plugins also use `catalog.v1` and `permission.v1`, left out to keep the picture readable.

1. A sign-in plugin tells core who the caller is.
2. Core finds the plugin that owns the path and forwards the request with a signed identity.
3. Plugins call each other through core by capability, such as `catalog.v1`, never directly.
4. A permission plugin, when installed, decides who may use what. If it can't answer, the answer is no.

Core restarts plugins that crash, reports health and exposes Prometheus metrics.
### Plugin model

Plugins connect in two ways, both plain HTTP:

- **Contracts.** Plugins provide and require versioned capabilities such as `catalog.v1`, each defined as an OpenAPI file. Core checks that every requirement is met at startup and routes each call to the provider, so any plugin can be swapped for another that honours the same contract.
- **Host APIs.** Core serves a small, stable set of endpoints plugins call directly: list providers, verify identities, read declared permissions, the signed-in user and navigation. They only ever grow, and plugins detect features instead of checking versions.

See [Architecture](docs/architecture.md) for diagrams of sign-in, permission checks, boot, capability calls, events and self-healing, [Operations](docs/operations.md) for running it (what to watch, failures and recovery, metrics and alerts), and [Observability](docs/observability.md) for sending its traces, metrics and logs, and the pages' browser telemetry, to a collector.

## CLI

Every command that calls a running kigumi finds it the same way: `--server URL`, else `KIGUMI_SERVER`, else the one `kigumi auth login` signed in to last. It sends the API token in `KIGUMI_API_TOKEN`, else in the file `KIGUMI_API_TOKEN_FILE` names, else the one `kigumi auth login` stored for that kigumi. Commands that read take `--json`; they exit 2 on a usage error and 1 when the answer is bad news.

| Command | What it does |
|---|---|
| `kigumi run [-c kigumi.yml] [--log-level debug]` | Start core and every plugin |
| `kigumi validate [-c kigumi.yml]` | Check the config, plugin configs and dependencies, without starting anything |
| `kigumi schema [-c kigumi.yml]` | Print the JSON Schema of `kigumi.yml`, with each plugin's config, for editors and CI |
| `kigumi config show [-c kigumi.yml] [--origin]` | Print the config core runs with: the file, `KIGUMI__` variables over it, and defaults, secrets redacted |
| `kigumi catalog validate <files or dirs>` | Check catalog entity files, such as `catalog-info.yaml`, as the catalog reads them and against the [entity contract](docs/catalog-entities.md), for CI. `--catalog <dir>` also checks names and refs against the rest of the catalog; `--extra-kind-schemas <dir>` adds kinds that are not built in, such as permission-rbac's. `--server <url>` has a running kigumi check them against its live catalog instead (names taken, refs across every source, and the rules of the plugins that own each kind, through `entity-validator.v1`), with a read-only API token from `kigumi auth login` or in `KIGUMI_API_TOKEN`; only `--server` turns this on, never `KIGUMI_SERVER` or a login, so the check does not change with the environment; `--new` makes a name already taken an error |
| `kigumi catalog schema` | Print the [entity contract](docs/catalog-entities.md) as one JSON Schema, for completion, descriptions on hover and errors as you type in editors, or for any tool; `--kind Component` gives one kind's, `--extra-kind-schemas <dir>` adds kinds that are not built in |
| `kigumi catalog affected (--base REF \| --path FILE \| --paths-from FILE \| --all)` | Which entities a change to a repository touches and who owns them, from the folders their `spec.repositories` name, deepest folder first like CODEOWNERS: for CI to build, test or ask reviews only for what changed. The repository is the git remote's unless `--repository` names it; `--names` and `--folders` print lines for scripts, `--json` the answer; `--fail-on-unowned` exits 3 when a changed file is in no entity's folder |
| `kigumi auth login [--server URL] [--device] [--scope S]... [--full-access]` | Sign in to a running kigumi for the commands that call it: approve in the browser and get an API token for that kigumi only, read-only (`*:read`) unless asked, with `--scope catalog:write` and the like or `--full-access` (see [configuration](docs/configuration.md#signing-the-command-line-in)); `--device` shows a code to enter on another device, as it does by itself over SSH |
| `kigumi auth status [--server URL] [--json]` | The stored login: token, scopes, expiry and who the kigumi says it is |
| `kigumi auth logout [--server URL] [--local]` | End the stored token at the kigumi and forget it; `--local` only forgets it |
| `kigumi status [--server URL] [--json]` | This CLI's version and a running kigumi at a glance (with no kigumi to call, the version and how to name one): healthy or degraded, how many plugins are ready and which are not, and who you are signed in as; exits 1 when not healthy. Needs no permission |
| `kigumi audit verify [-c kigumi.yml] [--key FILE]... [PATH...]` | Check an [audit log](docs/operations.md#audit-log): every event whole, none removed or reordered, every checkpoint signed by a key you trust. Exits 1 when not |
| `kigumi audit hold list\|create\|release [--server URL]` | The [legal holds](docs/operations.md#audit-log) on the audit trail: list them (`core.audit.hold.read`), place one on the events of an actor, resource, type, action or time span, or release one (`core.audit.hold.manage`); each recorded in the trail |
| `kigumi audit restriction list\|create\|lift [--server URL]` | [Restrict](docs/operations.md#privacy) a person's events in the audit plugin (GDPR Art. 18): they show as a pseudonym on the Audit page, in searches and exports; nothing is deleted. Needs `audit.restriction.manage`; recorded in the trail |
| `kigumi audit query\|tail\|export [--server URL] [filters] [--json]` | Read the audit trail the [audit plugin](https://kigumi.sadman.xyz/kigumi-plugins) keeps, as you (every event with `audit.event.read`, else your own): `query` the newest events the filters pick, `tail` new ones as they are stored, `export` them as JSON lines or CSV (`--mine`: what you did yourself, which anyone may), or with `--bundle --from … --to … -o FILE` a signed bundle for auditors that `kigumi audit verify` checks (needs `audit.export.create`; recorded in the trail). Filters: `--type`, `--actor`, `--group`, `--outcome`, `--severity`, `--resource`, `--entity`, `--trace`, `--since` and more (`kigumi audit --help`) |
| `kigumi events watch [--server URL] [--type T]... [--all] [--json]` | Stream a running kigumi's events as they happen, like `kubectl get events --watch`: the ones addressed to you, or with `--all` every event with its data (needs `core.events.watch`); reconnects by itself and says when events were missed. `kigumi events types` lists the types plugins publish and who subscribes. See [Events](docs/plugin-development.md#events) |
| `kigumi plugins list [--server URL] [--json]` | Plugins of a running core, with status. Like `plugins health`, it reads only what core answers anyone, so with no `--server` or `KIGUMI_SERVER` it calls the kigumi `--config` runs ahead of the last login's, and `http://127.0.0.1:8080` without either |
| `kigumi plugins health [--server URL] [--json]` | Each plugin's status, with no sign-in, for probes; exits non-zero if any plugin isn't ready |
| `kigumi plugins status [--server URL] [--json] [PLUGIN]` | Every plugin's status in a running kigumi, like `kubectl get pods`, or with a plugin's name one's in full, like `kubectl describe`: since when, the conditions it reports, its restarts (and those after it stopped answering) and its circuit breaker; exits 1 when a plugin is not ready. Needs `core.status.read`. See [Health and self-healing](docs/plugin-development.md#health-and-self-healing) |
| `kigumi plugins restart [--server URL] [--wait=false] PLUGIN` | Restart a plugin core runs: its process ends gracefully and starts again at once from its executable as it is now, then core pushes its config again; waits until it is ready. Needs `core.plugins.restart` (and `core.status.read` to wait). For a plugin you just rebuilt, see [Developing a plugin](docs/plugin-development.md#developing-a-plugin) |
| `kigumi help [command]` | The commands, or a command's flags (the same as `kigumi <command> --help`) |
| `kigumi version` | Print the version |

## Documentation

- [Configuration](docs/configuration.md): every `kigumi.yml` option
- [Architecture](docs/architecture.md): requests, boot, capabilities, events, self-healing and entity status
- [Operations](docs/operations.md): what to watch, failures and recovery, limits, metrics and alerts, backup and restore
- [Compliance](docs/compliance.md): the SOC 2 and ISO 27001 controls kigumi supports, the evidence for each and how to gather it, and a threat model of the audit trail
- [Running in containers](docs/containers.md): the core, plugin and bundle images, running them hardened, health checks and building them
- [Observability](docs/observability.md): setting up traces, metrics and logs with an OpenTelemetry Collector, the pages' browser telemetry (web vitals, script errors, spans), and linking them in Grafana
- [Writing a plugin](docs/plugin-development.md): the plugin protocol, manifest and environment
- [Contracts](spec): the OpenAPI documents for core, the plugin protocol and each capability
- [Catalog entities](docs/catalog-entities.md): every entity kind, as a whole document with every field and each field described, made from the entity contract's schemas
- [Audit events](docs/audit-events.md): every kind of audit event, its fields with their OCSF names, the hash chain, and what each operation records, made from the contracts

## Roadmap

- TechDocs
- Kubernetes catalog source
- Plugin SDKs for Python and TypeScript

## Contributing

Issues and pull requests are welcome.

```sh
make test     # core, its contracts and the end-to-end test (go test -short ./... skips it)
make vet
make smoke    # the demo in kigumi-plugins with the contract check in enforce mode, driven through every plugin
make demo     # the demo, to try a change by hand
```

`make smoke` and `make demo` need [kigumi-plugins](https://kigumi.sadman.xyz/kigumi-plugins) next to this repository, and `make smoke` needs the demo's ports (8080, 8090, 5556) free.

Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/): `feat(config): add server.dataDir`.

## License

Apache License 2.0: see [LICENSE](LICENSE) and [NOTICE](NOTICE).
