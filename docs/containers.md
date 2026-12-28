# Running in containers

kigumi comes as container images, for `linux/amd64` and `linux/arm64`. To run core with your config:

```sh
docker run -d --name kigumi --read-only --tmpfs /tmp \
  -p 127.0.0.1:8080:8080 \
  -v "$PWD/kigumi.yml:/etc/kigumi/kigumi.yml:ro" \
  -v kigumi-data:/data \
  ghcr.io/kigumi-platform/kigumi:latest
```

Set `server.dataDir: /data` in the config. Core then keeps each managed plugin's data in `/data/<name>`, on the volume.

`examples/compose` in kigumi-plugins is a complete setup for one host.

`latest` is the newest release, which is good for trying kigumi. In production, name a version such as `1.2.3`, or better a digest. A restart can't bring a new version then, and all replicas run the same one.

## Which image

The images are in `ghcr.io/kigumi-platform`.

| Image | What is in it | Use it for |
|---|---|---|
| `kigumi` | Core alone | Core, with every plugin in a container of its own (`plugins[].url`) |
| `kigumi-<plugin>` | One plugin | A plugin that your platform runs and isolates |
| `kigumi-bundle` | Core and every first-party plugin | One host, the demo, or core with its trust root |

**For production, split them.** Run the bundle for core and the trust root: the sign-in, permission and catalog plugins. They hold the keys to every identity and decision, so they stay with core.

Run every other plugin in its own container. It is then isolated from core and from the others. The compose example does exactly this. See [Trusting plugins](operations/trusting-plugins.md).

## Running core

The image runs `kigumi run -c /etc/kigumi/kigumi.yml`. Mount your config there, or pass your own command.

Core listens on `:8080`. If you change `server.listen`, set `KIGUMI_SERVER` in the container to the new address, since the health check uses it.

### Without a config file

You can also set keys with `KIGUMI__` variables, over the file or with no file at all:

```sh
docker run -d --name kigumi --read-only --tmpfs /tmp \
  -p 127.0.0.1:8080:8080 \
  -e KIGUMI__SERVER__DATA_DIR=/data \
  -e KIGUMI__SERVER__BASE_URL=https://idp.example.com \
  -e KIGUMI__PLUGINS__AUTH_BASIC__URL=http://auth-basic:8080 \
  -e KIGUMI__PLUGINS__AUTH_BASIC__TOKEN_FILE=/run/secrets/auth-basic-token \
  -e KIGUMI__PLUGINS__AUTH_BASIC__TRUST_ROOT=true \
  -v kigumi-data:/data \
  ghcr.io/kigumi-platform/kigumi:latest
```

Run `kigumi config show --origin` in the container to see the result, without secrets. See [Environment variables](configuration/environment.md) for the names.

## Running a plugin

In `kigumi.yml`, give core the plugin's address and a token:

```yaml
plugins:
  - name: api-docs
    url: http://api-docs:8080
    tokenFile: /run/secrets/api-docs-token
    manifest: manifests/api-docs.yml
```

Give the plugin's container the same token, and these variables:

| Variable | Value |
|---|---|
| `KIGUMI_PLUGIN_NAME` | Its name in `kigumi.yml` |
| `KIGUMI_CORE` | Core's address as the plugin reaches it, such as `http://kigumi:8080` |
| `KIGUMI_TOKEN_FILE` | The file with the token, mounted from a secret |
| `KIGUMI_LISTEN` | Already `:8080` in the image |
| `KIGUMI_DATA_DIR` | Already `/data` in the image. Mount a volume there if the plugin keeps data. |

`KIGUMI_TOKEN` works in place of `KIGUMI_TOKEN_FILE`, but puts the token itself in the environment.

`manifest` is a copy of the plugin's manifest, so that `kigumi validate` can check the plugin. Write it from the image:

```sh
docker run --rm ghcr.io/kigumi-platform/kigumi-api-docs:latest --manifest > manifests/api-docs.yml
```

The image also has it at `/etc/kigumi/plugin.yml`.

## Limits and security settings

CPU, memory and what a process may do on the host are your platform's to enforce, not kigumi's. So `kigumi.yml` has no settings for them. Set them on each container.

On Kubernetes, the [Helm chart](kubernetes.md) sets all of this. Without it, for core and for every plugin:

```yaml
spec:
  automountServiceAccountToken: false
  securityContext:
    runAsNonRoot: true
    runAsUser: 65532
    fsGroup: 65532                       # so it can write to its volume
    seccompProfile: {type: RuntimeDefault}
  containers:
    - name: api-docs
      securityContext:
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        capabilities: {drop: [ALL]}
      resources:
        requests: {cpu: 50m, memory: 64Mi}
        limits: {memory: 256Mi}
      volumeMounts:
        - {name: tmp, mountPath: /tmp}
  volumes:
    - {name: tmp, emptyDir: {}}
```

With Docker Compose:

```yaml
services:
  api-docs:
    read_only: true
    tmpfs: [/tmp]
    cap_drop: [ALL]
    security_opt: [no-new-privileges:true]
    mem_limit: 256m
    cpus: 0.5
    pids_limit: 200
```

- **The numbers are a start.** The catalog and docs need more: see [How much CPU and memory kigumi needs](operations/sizing.md). Measure your own with `kigumi_plugin_resident_memory_bytes`, or your platform's metrics for plugins in their own container.
- **Plugins core runs share its limits.** One that uses too much memory can take core with it. Give such a plugin its own container.
- **A plugin that needs the Kubernetes API** is the exception to `automountServiceAccountToken: false`. Its README says so.

## Health checks

The images have a `HEALTHCHECK`, which Docker uses. Podman loses it when it pulls an image, so set it yourself, as `examples/compose` does. On Kubernetes, set these probes:

```yaml
# core
livenessProbe:  {tcpSocket: {port: 8080}}                      # it answers at all
readinessProbe: {httpGet: {path: /_kigumi/health, port: 8080}} # people can sign in and use it
# a plugin
livenessProbe:  {tcpSocket: {port: 8080}}
readinessProbe: {exec: {command: [/usr/local/bin/kigumi-plugin, -probe]}}
```

- **Core:** `GET /_kigumi/health` needs no sign-in. It answers `503` while sign-in, permissions or the catalog is down, or when core started without its database. Else it answers `200`. The image's own check, `kigumi plugins health`, asks the same.
- **A plugin:** its health answer needs its token, which you don't want in a probe. With `-probe`, the plugin's program asks itself, with its own token, and exits `0` when ready.

**Don't use `/_kigumi/health` for core's liveness.** It is `503` while one of those three plugins is down, and restarting core doesn't bring the plugin back.

## What every image is like

- **Small, without a shell.** Core and most plugins use [distroless static](https://github.com/GoogleContainerTools/distroless): CA certificates, time zones and a user. The plugins that run `git` (`catalog-source-git`, `docs-source-git`) have a minimal image with git and ssh.
- **Not root.** Everything runs as user and group `65532`.
- **Read-only.** Nothing writes outside `/data` and `/tmp`. Run it with a read-only root filesystem and a volume on `/data`.
- **No secrets inside.** Tokens and passwords come from your deployment.
- **Pinned.** The Dockerfile names each base image by digest, so a build changes only when someone moves a pin.
- **Reproducible.** The same commit gives the same binaries: they are built with `-trimpath`, no build ids and the commit's time.
- **Labelled.** OCI labels hold the version, commit, creation time, source and licence (`Apache-2.0`). The licence files are in `/usr/share/licenses/kigumi`.

## Check who built an image

Release images and the Helm chart are signed with [cosign](https://docs.sigstore.dev/cosign/). There is no key to fetch: the signature names the workflow that built them:

```sh
cosign verify ghcr.io/kigumi-platform/kigumi:latest \
  --certificate-identity-regexp '^https://github.com/kigumi-platform/kigumi/.github/workflows/release.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

The bundle, the plugins and the chart are built in `kigumi-plugins`, so use that name in the address of their workflow.

## Building

You need docker with buildx, or podman. kigumi-plugins also needs core's repository next to it, or its path in `KIGUMI_DIR`.

| In | Command | Builds |
|---|---|---|
| kigumi | `make image` | Core |
| kigumi-plugins | `make image PLUGIN=<name>` | One plugin |
| kigumi-plugins | `make images` | Every plugin |
| kigumi-plugins | `make bundle` | The bundle |

These build for your own machine. To build for `linux/amd64` and `linux/arm64` and push:

```sh
make image-push REGISTRY=ghcr.io/acme
```

In kigumi-plugins, add `PLUGIN=<name>` or `BUNDLE=1`. The Go build cross-compiles, so you need no emulation. With buildx, the pushed image also gets an SBOM and SLSA provenance.

### Check an image

```sh
make scan-image IMAGE=localhost/kigumi-bundle:local
```

It fails when the image has a serious vulnerability that has a fix, a secret or an unsafe setting. Every pull request and every release runs it.

### Tags

A release tags every image with its version, such as `1.2.3`, and the newest one also with `latest`. A pre-release only gets `latest` while there is no other release. Other builds have these tags:

| Image | Tag |
|---|---|
| Core and the bundle | `dev-<commit>` |
| A plugin | Its version and the commit, such as `0.1.0-1a2b3c4d5e6f` |
| A plugin or the bundle, built for your own machine | Also `:local` |

`-dirty` marks a build with changes that weren't committed.

### Your own base image

You can build on a base your company maintains. It must have CA certificates and run as a user that isn't root.

| Image | How to set the base |
|---|---|
| Core, and most plugins | The build argument `RUNTIME_IMAGE` |
| A plugin that runs git | `make image PLUGIN=<name> GIT_IMAGE=<image>`, which passes it as `RUNTIME_IMAGE` |
| The bundle | The build argument `GIT_IMAGE` |

Pass a build argument to the image build yourself, as `--build-arg RUNTIME_IMAGE=<image>`. The `make` targets have no option for it.
