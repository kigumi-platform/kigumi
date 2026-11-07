.PHONY: build test vet demo

build:
	CGO_ENABLED=0 go build -o bin/kigumi ./cmd/kigumi

# spec is a module of its own, so ./... does not reach it.
test:
	go test ./...
	cd spec && go test ./...

vet:
	go vet ./...
	cd spec && go vet ./...

# Runs the demo from kigumi-plugins, checked out next to this repository,
# with the kigumi just built: every first-party plugin, sample data and test
# users at http://127.0.0.1:8080. Ctrl-C stops it.
PLUGINS_DIR ?= ../kigumi-plugins

demo: build
	@test -x $(PLUGINS_DIR)/examples/demo/run.sh || { \
		echo "kigumi-plugins not found at $(PLUGINS_DIR). Clone it next to this repository:" >&2; \
		echo "  git clone https://kigumi.sadman.xyz/kigumi-plugins $(PLUGINS_DIR)" >&2; \
		exit 1; }
	KIGUMI=$(CURDIR)/bin/kigumi $(PLUGINS_DIR)/examples/demo/run.sh
