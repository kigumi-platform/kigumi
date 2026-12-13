# syntax=docker/dockerfile:1
# kigumi core as a container image: the core binary alone, on distroless
# static, as a non-root user. It runs plugins as external ones (plugins[].url),
# each in its own container; kigumi-plugins' bundle image runs core with every
# first-party plugin managed instead. Build with make image; see
# docs/containers.md.

# Base images are pinned by digest, so a build is the same build until the
# pins are moved on purpose (make image-bases shows the current digests).
ARG GO_IMAGE=docker.io/library/golang:1.27.2-bookworm@sha256:55395706e9703db746cc507abfc4eb2aea75918f8a8024e4848e2cb81004f5ad
ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian12:nonroot@sha256:52dcfbabb7457ea47c82f6e13af8c8a4a1d9f7b0145142b3ecab20f2b888411d

# The build runs on the builder's own platform and cross-compiles, so a
# multi-platform image needs no emulation.
FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /src/kigumi
COPY go.mod go.sum ./
COPY spec/go.mod spec/go.sum spec/
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
	CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
	go build -trimpath -ldflags "-s -w -buildid= -X main.version=$VERSION" -o /out/kigumi ./cmd/kigumi
# The folder for server.dataDir, owned by the user kigumi runs as, for a
# volume to be mounted on.
RUN mkdir -p /out/data && chmod 0700 /out/data

FROM ${RUNTIME_IMAGE}
ARG VERSION=dev
ARG REVISION=unknown
ARG CREATED
LABEL org.opencontainers.image.title="kigumi" \
	org.opencontainers.image.description="kigumi core: a plugin-first internal developer platform" \
	org.opencontainers.image.version="$VERSION" \
	org.opencontainers.image.revision="$REVISION" \
	org.opencontainers.image.created="$CREATED" \
	org.opencontainers.image.licenses="Apache-2.0" \
	org.opencontainers.image.source="https://kigumi.sadman.xyz/kigumi"
COPY --from=build /out/kigumi /usr/local/bin/kigumi
COPY --from=build --chown=65532:65532 /out/data /data
COPY LICENSE NOTICE /usr/share/licenses/kigumi/
USER 65532:65532
WORKDIR /data
# Mount kigumi.yml here, or pass -c; relative paths in it resolve against
# its folder.
ENV KIGUMI_SERVER=http://127.0.0.1:8080
EXPOSE 8080
# Ready means every plugin is ready, as the readiness probe on Kubernetes
# should mean; liveness there is a TCP check (docs/containers.md).
HEALTHCHECK --interval=10s --timeout=5s --start-period=60s --retries=3 \
	CMD ["/usr/local/bin/kigumi", "plugins", "health"]
ENTRYPOINT ["/usr/local/bin/kigumi"]
CMD ["run", "-c", "/etc/kigumi/kigumi.yml"]
