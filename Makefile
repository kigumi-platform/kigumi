.PHONY: ci build test vet fmt agents docs-lint docs-lint-update demo smoke image image-push scan scan-vuln scan-secrets scan-code scan-image dist release release-check changelog changes-check

build:
	CGO_ENABLED=0 go build -o bin/kigumi ./cmd/kigumi

# spec and monitoring are modules of their own, so ./... does not reach
# them; monitoring's parser stays out of core's dependencies. Their tests
# read the docs, which go does not see change, so they are never cached.
test: fmt agents docs-lint changes-check
	go test -race $$(go list ./... | grep -v /e2e$$)
	go test -count=1 ./e2e # never cached: go does not see that the plugins it builds changed
	go test -count=1 ./charts # never cached: it reads the chart and docs
	cd spec && go test -race -count=1 ./...
	cd monitoring && go test -race -count=1 ./...

# agents fails when AGENTS.md names a make target, a layout path or a file
# that does not exist, so it is updated with the change that breaks it.
agents:
	@fail=0; \
	for t in $$(sed -n 's/^make \([a-z-]*\).*/\1/p' AGENTS.md); do \
		grep -Eq "^([a-z/%-]+ )*$$t( [a-z/%-]+)*:" Makefile || { echo "AGENTS.md: no make target $$t"; fail=1; }; done; \
	for p in $$(sed -n 's/^| `\([^`<]*\)` |.*/\1/p' AGENTS.md) \
		$$(grep -o '`[a-z][a-z0-9_./-]*\.\(md\|go\|yml\)`' AGENTS.md | tr -d '`'); do \
		[ -e "$$p" ] || { echo "AGENTS.md: no such path $$p"; fail=1; }; done; \
	exit $$fail

# fmt fails on any tracked Go file gofmt would change, in every module.
fmt:
	@out=$$(gofmt -l $$(git ls-files '*.go')); \
	if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

# docs-lint fails on a link that leads nowhere, and on text harder to read
# than docs/STYLE.md allows. docs/lint-floors.txt holds what older pages
# still have: it only goes down, with docs-lint-update.
DOCS = $$(git ls-files -co --exclude-standard '*.md')

docs-lint:
	@go run ./tools/docslint $(DOCS)

docs-lint-update:
	@go run ./tools/docslint -update $(DOCS)

vet:
	go vet ./...
	cd spec && go vet ./...
	cd monitoring && go vet ./...

# demo and smoke run kigumi-plugins' targets, checked out next to this
# repository, with the kigumi just built.
#   demo:  every first-party plugin, sample data and test users at
#          http://127.0.0.1:8080. Ctrl-C stops it.
#   smoke: the demo with the contract check in enforce mode, driven through
#          every plugin; fails on any contract violation. Needs the demo's
#          ports free.
PLUGINS_DIR ?= ../kigumi-plugins

demo smoke: build
	@test -f $(PLUGINS_DIR)/examples/demo/run.sh || { \
		echo "kigumi-plugins not found at $(PLUGINS_DIR). Clone it next to this repository:" >&2; \
		echo "  git clone https://kigumi.sadman.xyz/kigumi-plugins $(PLUGINS_DIR)" >&2; \
		exit 1; }
	KIGUMI=$(CURDIR)/bin/kigumi $(MAKE) -C $(PLUGINS_DIR) $@

# image builds kigumi's container image for this machine's platform and
# loads it locally; image-push builds it for PLATFORMS and pushes it to
# REGISTRY. Both use docker buildx when it is installed, else podman, and
# stamp the version, commit and commit time, so the same commit builds the
# same image. See docs/containers.md.
REGISTRY ?= localhost
PLATFORMS ?= linux/amd64,linux/arm64
REVISION := $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
VERSION ?= dev-$(shell git rev-parse --short=12 HEAD 2>/dev/null)$(shell git diff --quiet HEAD -- 2>/dev/null || echo -dirty)
SOURCE_DATE_EPOCH ?= $(shell git log -1 --format=%ct 2>/dev/null || echo 0)
IMAGE ?= $(REGISTRY)/kigumi:$(VERSION)
BUILDER ?= $(shell docker buildx version >/dev/null 2>&1 && echo buildx || { command -v podman >/dev/null && echo podman; })
IMAGE_ARGS = --build-arg VERSION=$(VERSION) --build-arg REVISION=$(REVISION) \
	--build-arg CREATED=$(shell date -u -d @$(SOURCE_DATE_EPOCH) +%Y-%m-%dT%H:%M:%SZ) \
	--build-arg SOURCE_DATE_EPOCH=$(SOURCE_DATE_EPOCH)

image:
	@test -n "$(BUILDER)" || { echo "image: needs docker buildx or podman" >&2; exit 1; }
ifeq ($(BUILDER),buildx)
	docker buildx build --load $(IMAGE_ARGS) -t $(IMAGE) .
else
	podman build --format docker --source-date-epoch $(SOURCE_DATE_EPOCH) --rewrite-timestamp $(IMAGE_ARGS) -t $(IMAGE) .
endif
	@echo "image: $(IMAGE)"

image-push:
	@test -n "$(BUILDER)" || { echo "image-push: needs docker buildx or podman" >&2; exit 1; }
	@test "$(REGISTRY)" != localhost || { echo "image-push: set REGISTRY, such as REGISTRY=ghcr.io/acme" >&2; exit 1; }
ifeq ($(BUILDER),buildx)
	docker buildx build --push --platform $(PLATFORMS) --sbom=true --provenance=mode=max $(IMAGE_ARGS) -t $(IMAGE) .
else
	podman build --format docker --source-date-epoch $(SOURCE_DATE_EPOCH) --rewrite-timestamp --platform $(PLATFORMS) --manifest $(IMAGE) $(IMAGE_ARGS) .
	podman manifest push --all $(IMAGE) docker://$(IMAGE)
endif

# ci runs the jobs of .github/workflows/ci.yml here, each in a new clone with
# empty data, what isn't committed included. JOBS="test smoke" runs some.
# See tools/ci.
ci:
	@go run ./tools/ci -with $(PLUGINS_DIR) $(JOBS)

# scan looks for security problems: known vulnerabilities, secrets in the
# history and insecure code. scan-image checks an image built here. They need
# podman or docker; tools/scan.sh says what each does.
scan: scan-vuln scan-secrets scan-code

scan-vuln scan-secrets scan-code:
	tools/scan.sh $(@:scan-%=%)

scan-image:
	tools/scan.sh image $(IMAGE)

# release-check makes a release in a temporary folder and installs it with go
# install, which refuses what a build here accepts. RUN="make smoke" runs that
# in it. release VERSION=1.2.3 makes the real commit and tags, and prints what to
# push. See CONTRIBUTING.md.
# changelog VERSION=1.2.3 moves the notes in changes/ into CHANGELOG.md, before a
# release. changes-check reads them; with SINCE=<commit>, every commit after it
# that changes what is released needs a note.
changelog:
	@go run ./tools/changelog release "$(VERSION)"

changes-check:
	@go run ./tools/changelog check
	@$(if $(SINCE),go run ./tools/changelog commits $(SINCE)..HEAD)

release:
	@tools/release.sh "$(VERSION)"

release-check:
	@tools/release.sh --check $(RUN)

# dist builds the command line for every system into dist/, with checksums,
# as a release has it: make dist VERSION=1.2.3
dist:
	rm -rf dist && mkdir dist
	@set -e; for t in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do \
		n=kigumi_$(VERSION)_$$(echo $$t | tr / _); echo "$$n"; mkdir dist/$$n; \
		CGO_ENABLED=0 GOOS=$${t%/*} GOARCH=$${t#*/} go build -trimpath -ldflags "-s -w -buildid= -X main.version=$(VERSION)" -o dist/$$n/kigumi ./cmd/kigumi; \
		cp LICENSE NOTICE dist/$$n/; mkdir dist/$$n/completions; \
		for s in bash zsh fish powershell; do cp cmd/kigumi/completion/kigumi.$$s dist/$$n/completions/; done; \
		tar -C dist --sort=name --owner=0 --group=0 --numeric-owner --mtime=@$(SOURCE_DATE_EPOCH) -cf - $$n | gzip -n > dist/$$n.tar.gz; rm -r dist/$$n; done
	cd dist && sha256sum *.tar.gz > checksums.txt
