# kigumi

A self-hosted developer portal that you put together from plugins.

It gives your teams one place to find every service and its owner, start workflows, follow deployments and read the docs. You choose the plugins: they come from us, or you write your own in any language.

> **Status:** early development. APIs will change.

*Kigumi* (木組み) is Japanese wood joinery: pieces that hold together by their shape, without nails or glue. kigumi works the same way. A small core runs the plugins, routes requests to them, and tells them who is asking.

## Try it

The demo has every first-party plugin, sample data and test users. You need Go, git and curl.

```sh
git clone https://kigumi.sadman.xyz/kigumi
git clone https://kigumi.sadman.xyz/kigumi-plugins
cd kigumi
make demo
```

The first run takes a few minutes. Then open http://127.0.0.1:8080 and sign in:

| User | Password | Group |
|---|---|---|
| `alice` | `alicepass` | admins: everything |
| `bob` | `bobpass1` | dev |
| `carol@example.com` | `carolpass` | dev, through single sign-on |

Ctrl-C stops it. The demo guide in [kigumi-plugins](https://kigumi.sadman.xyz/kigumi-plugins), `examples/demo/README.md`, has every login, what to try and how to reset.

**Ready for your own?** [Getting started](docs/getting-started.md) goes from an empty folder to a working portal in about fifteen minutes.

## What you can do with it

- **Find things.** A catalog of services, APIs, teams and people, from files in git, with owners, relations and search.
- **Let teams help themselves.** Forms that start runs on your workflow engine, with live logs on the service's page.
- **See what runs where.** Deployments in each environment, and a calendar of freezes and holidays.
- **Read docs next to the service** they describe, with interactive API docs.
- **Control access.** Single sign-on, passwords, guests, API tokens and role-based permissions.
- **Know who did what.** A signed audit trail that you can search, export and send to a SIEM.

Each of these is one or more plugins from [kigumi-plugins](https://kigumi.sadman.xyz/kigumi-plugins). Its README lists them all.

## Why kigumi

- **Small core.** One Go binary and one YAML file. Nothing to build or bundle.
- **Everything is a plugin.** You can replace even the catalog and sign-in.
- **Any language.** A plugin is an HTTP server. There is no framework and no shared build.
- **Secure by default.** Every request has a signed identity, permissions deny by default, and UI extensions are sandboxed. If a check can't be made, the answer is no.
- **Upgrade one piece at a time.** Plugins are separate processes with versioned contracts.

| | What it is | How kigumi differs |
|---|---|---|
| Backstage | Plugin-based portal (Node/React) | Its catalog is core, and you build and upgrade frontend and backend together. In kigumi the catalog is a plugin, and each plugin upgrades alone. |
| OpenChoreo | Kubernetes-native platform (Go) | It comes with its own way of running things. kigumi is a portal you compose. |
| Port, Cortex, OpsLevel | Hosted portals | You can't extend their core. |

## Run your own

Build core with `make build`, which writes `bin/kigumi`. Then describe your portal in one `kigumi.yml`:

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

- `run` starts a plugin and keeps it running. `url` connects to one that runs elsewhere, such as in its own container.
- `trustRoot: true` confirms that you trust a sign-in, permission or catalog plugin as much as core.
- `config` holds the plugin's own options. kigumi checks them before it starts.
- `${VAR}` reads from the environment, so secrets stay out of the file.

Check the file, then start:

```sh
kigumi validate -c kigumi.yml
kigumi run -c kigumi.yml
```

Next steps:

- [Getting started](docs/getting-started.md) builds this up one step at a time.
- [Configuration](docs/configuration.md) explains the file and every option.
- [Running in containers](docs/containers.md) has the images and how to run them safely.
- [Operations](docs/operations.md) covers alerts, failures and backup.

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

Each arrow is a contract, from the plugin that uses it to those that provide it. All calls go through core. Most plugins also use `catalog.v1` and `permission.v1`, which the picture leaves out.

1. A sign-in plugin tells core who is asking.
2. Core finds the plugin that owns the path, and forwards the request with a signed identity.
3. Plugins call each other through core by capability, such as `catalog.v1`, never directly.
4. A permission plugin, if you install one, decides who may do what. If it can't answer, the answer is no.

A contract is an OpenAPI file with a version. Core checks when it starts that every plugin gets what it requires. You can swap a plugin for any other that keeps the same contract.

Core also has a small API of its own for plugins, for example to verify an identity or list who provides a capability. It only grows, so plugins look for a feature instead of checking versions.

Core restarts plugins that crash, reports their health, and has Prometheus metrics. [Architecture](docs/architecture.md) shows each of these flows in diagrams.

## Documentation

[All documentation](docs/README.md), or start with one of these:

| You want to | Read |
|---|---|
| Set up your own portal | [Getting started](docs/getting-started.md) |
| Understand the words: plugin, capability, entity, policy | [Concepts](docs/concepts.md) |
| Find your way around a portal your company runs | [Using kigumi](docs/using-kigumi.md) |
| Look up a setting | [Configuration](docs/configuration.md) |
| Run it in production | [Operations](docs/operations.md) |
| Write a plugin | [Writing a plugin](docs/plugin-development.md) |
| Fix an error | [Troubleshooting](docs/troubleshooting.md) |

## Roadmap

- Kubernetes catalog source
- Plugin SDKs for Python and TypeScript

## Contributing

Issues and pull requests are welcome.

```sh
make test     # core, its contracts and the end-to-end test (go test -short ./... skips it)
make vet
make smoke    # runs the demo and drives every plugin, holding each to its contracts
make demo     # the demo, to try a change by hand
```

`make smoke` and `make demo` need [kigumi-plugins](https://kigumi.sadman.xyz/kigumi-plugins) next to this repository. `make smoke` also needs the ports 8080, 8090 and 5556 free.

A commit message starts with an imperative sentence that says what changes, such as "Add server.dataDir". A blank line and the reason follow. For docs, see the [style guide](docs/STYLE.md).

## License

Apache License 2.0: see [LICENSE](LICENSE) and [NOTICE](NOTICE).
