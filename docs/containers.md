# Running in containers

kigumi ships as container images: one for core, one for each plugin, and a
bundle with core and every first-party plugin. This page says which to use,
how to build them, and how to run them safely.

## Which image

| Image | What is in it | Use it for |
|---|---|---|
| `kigumi` | Core alone | Core in its own container, with plugins in containers of their own (`plugins[].url`) |
| `kigumi-<plugin>` | One plugin | An external plugin, run and isolated by the platform |
| `kigumi-bundle` | Core and every first-party plugin | One host, the demo, or core with its trust root managed |

A good split for production: run the **trust root** (the auth, permission and
catalog providers) managed by core, inside core's container, from the bundle,
and every other plugin as an external one in its own container. The trust root
holds the keys to every identity and decision, so it stays with core; the
others are isolated from core and from each other
([trusting plugins](operations.md#trusting-plugins)).

`examples/compose` in kigumi-plugins runs exactly this on one host.

## What every image is like

- **Small base, no shell.** Core and most plugins run on
  [distroless static](https://github.com/GoogleContainerTools/distroless): CA
  certificates, time zones and a user, nothing else. The plugins that run
  `git` (`catalog-source-git`, `docs-source-git`) run on a minimal image with
  git and ssh.
- **Pinned bases.** Every base image is pinned by digest in the Dockerfile, so
  a build changes only when a pin is moved on purpose.
- **Non-root.** Everything runs as user and group `65532`.
- **Read-only root.** Nothing writes outside `/data` and `/tmp`, so run with a
  read-only root filesystem and a volume on `/data`.
- **No secrets inside.** Tokens and passwords come from the deployment.
- **Reproducible.** Built with `-trimpath`, no build ids and the commit's time,
  so the same commit gives the same binaries.
- **Labelled.** Each image carries the OCI labels for its version, commit,
  creation time, source and licence (`Apache-2.0`), and the licence files in
  `/usr/share/licenses/kigumi`.

## Running core

```sh
docker run -d --name kigumi --read-only --tmpfs /tmp \
  -p 127.0.0.1:8080:8080 \
  -v "$PWD/kigumi.yml:/etc/kigumi/kigumi.yml:ro" \
  -v kigumi-data:/data \
  kigumi:<version>
```

- The image runs `kigumi run -c /etc/kigumi/kigumi.yml`. Mount your config
  there, or pass your own command.
- Or set keys with `KIGUMI__` variables, over the file or with no file at
  all ([configuration](configuration.md#setting-keys-from-the-environment)):

  ```sh
  docker run -d --name kigumi --read-only --tmpfs /tmp \
    -p 127.0.0.1:8080:8080 \
    -e KIGUMI__SERVER__DATA_DIR=/data \
    -e KIGUMI__SERVER__BASE_URL=https://idp.example.com \
    -e KIGUMI__PLUGINS__AUTH_BASIC__URL=http://auth-basic:8080 \
    -e KIGUMI__PLUGINS__AUTH_BASIC__TOKEN_FILE=/run/secrets/auth-basic-token \
    -v kigumi-data:/data \
    kigumi:<version>
  ```

  `kigumi config show --origin` in the container prints what core runs
  with, secrets redacted.
- Set `server.dataDir: /data` in the config. Core keeps each managed plugin's
  data in `/data/<name>`.
- Core listens on `:8080` by default. If you change `server.listen`, change
  the health check's `KIGUMI_SERVER` too.

## Running a plugin

A plugin image runs the plugin as an external one. Give it:

| Variable | Value |
|---|---|
| `KIGUMI_PLUGIN_NAME` | Its name in `kigumi.yml` |
| `KIGUMI_CORE` | Core's URL as the plugin reaches it, such as `http://kigumi:8080` |
| `KIGUMI_TOKEN_FILE` | A file holding the token core sends it, mounted from a secret. `KIGUMI_TOKEN` works too, but puts the token in the environment |
| `KIGUMI_LISTEN` | Already `:8080` in the image |
| `KIGUMI_DATA_DIR` | Already `/data` in the image; mount a volume there if the plugin keeps data |

In `kigumi.yml`, point core at it with the same token, read from a file:

```yaml
plugins:
  - name: api-docs
    url: http://api-docs:8080
    tokenFile: /run/secrets/api-docs-token
    manifest: manifests/api-docs.yml   # for kigumi validate; see below
```

Each plugin image holds its manifest at `/etc/kigumi/plugin.yml`. Keep a copy
with your config for `kigumi validate`:

```sh
docker run --rm kigumi-api-docs:<version> --manifest > manifests/api-docs.yml
```

## Health checks

- **Core:** `GET /_kigumi/health` needs no sign-in. It answers `200` when every
  plugin is ready and `503` otherwise. The image's `HEALTHCHECK` runs
  `kigumi plugins health`, which asks the same.
- **A plugin:** its health answer needs its token, so a plain HTTP probe cannot
  ask it without the token in the probe's spec. Run the plugin's own binary
  with `-probe` instead: it asks the plugin on its own address with its own
  token and exits `0` when ready. The image's `HEALTHCHECK` does this.

On Kubernetes:

```yaml
# core
livenessProbe:  {tcpSocket: {port: 8080}}                      # alive: it answers at all
readinessProbe: {httpGet: {path: /_kigumi/health, port: 8080}} # ready: every plugin is
# a plugin
livenessProbe:  {tcpSocket: {port: 8080}}
readinessProbe: {exec: {command: [/usr/local/bin/kigumi-plugin, -probe]}}
```

Do not use core's `/_kigumi/health` for liveness: it is `503` while a plugin
is down, and restarting core does not bring a plugin back.

## Building

Each repository builds its own images with docker buildx, or with podman when
buildx is not installed. kigumi-plugins needs core's repository next to it
(or at `KIGUMI_DIR`).

| Command | Builds |
|---|---|
| `make image` (kigumi) | Core, for this machine |
| `make image PLUGIN=<name>` (kigumi-plugins) | One plugin, for this machine |
| `make images` (kigumi-plugins) | Every plugin |
| `make bundle` (kigumi-plugins) | The bundle |
| `make image-push REGISTRY=ghcr.io/acme` | Core, or `PLUGIN=<name>`, or `BUNDLE=1`, for `linux/amd64` and `linux/arm64`, pushed |

- **Tags:** core and the bundle are tagged `dev-<commit>`; a plugin is tagged
  with its manifest's version and the commit, such as `0.1.0-1a2b3c4d5e6f`.
  `-dirty` marks a build with uncommitted changes. A local build is also
  tagged `:local`. Nothing is tagged `latest`: deploy by version, or better, by
  digest.
- **Platforms:** the Go build cross-compiles, so building for another
  platform needs no emulation.
- **Pushing with buildx** also attaches an SBOM and SLSA provenance to the
  image.
- **Your own base:** pass `--build-arg RUNTIME_IMAGE=<image>` (or `GIT_IMAGE`
  for the git plugins) to build on a base your company maintains. It must run
  as a non-root user and have CA certificates.
