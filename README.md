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
- **Workflows:** self-service forms that start runs on Dagu, with live runs and logs on catalog pages
- **Platform:** role-based access control, branding and navigation, API docs

## Quick start

The fastest way to see kigumi is the demo in kigumi-plugins, with every plugin, sample data and test users. It needs Go, git and curl.

```sh
make build                     # here: builds bin/kigumi

cd ../kigumi-plugins
KIGUMI=$PWD/../kigumi/bin/kigumi examples/demo/run.sh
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
    config:
      issuer: https://sso.example.com/realms/acme
      clientId: kigumi
      clientSecretFile: /etc/kigumi/oidc-client-secret
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
  - name: catalog-source-git
    run: ./kigumi-plugins/catalog-source-git/bin/catalog-source-git
    config:
      url: https://git.example.com/platform/catalog.git
  - name: permission-rbac
    run: ./kigumi-plugins/permission-rbac/bin/permission-rbac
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
flowchart LR
    B["Browser / CLI"] --> C

    subgraph C["kigumi core"]
        direction TB
        AU["Auth + identity"]
        RT["Router"]
        CP["Capability proxy"]
    end

    C -- "unix socket" --> M1["Managed plugin"]
    C -- "unix socket" --> M2["Managed plugin"]
    C -- "HTTP + token" --> E1["Sidecar / remote plugin"]
```

1. A sign-in plugin tells core who the caller is.
2. Core finds the plugin that owns the path and forwards the request with a signed identity.
3. Plugins call each other through core by capability, such as `catalog.v1`, never directly.
4. A permission plugin, when installed, decides who may use what. If it can't answer, the answer is no.

Core restarts plugins that crash, reports health and exposes Prometheus metrics. See [Architecture](docs/architecture.md) for the boot sequence and capability calls.

## CLI

| Command | What it does |
|---|---|
| `kigumi run [-c kigumi.yml]` | Start core and every plugin |
| `kigumi validate [-c kigumi.yml]` | Check the config, plugin configs and dependencies, without starting anything |
| `kigumi plugins list` | Plugins of a running core, with status |
| `kigumi plugins health` | Exits non-zero if any plugin isn't ready |
| `kigumi version` | Print the version |

## Documentation

- [Configuration](docs/configuration.md): every `kigumi.yml` option
- [Architecture](docs/architecture.md): requests, boot and capabilities
- [Writing a plugin](docs/plugin-development.md): the plugin protocol, manifest and environment
- [Specification](SPEC.md): the full design, capability contracts and open questions

## Roadmap

- TechDocs
- Kubernetes catalog source
- Plugin SDKs for Python and TypeScript

## Contributing

Issues and pull requests are welcome.

```sh
make test     # go test -short ./... skips the end-to-end test
make vet
```

Commit messages follow [Conventional Commits](https://www.conventionalcommits.org/): `feat(config): add server.dataDir`.

## License

TBD
