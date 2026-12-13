.PHONY: build test vet fmt demo smoke

build:
	CGO_ENABLED=0 go build -o bin/kigumi ./cmd/kigumi

# spec and monitoring are modules of their own, so ./... does not reach
# them; monitoring's parser stays out of core's dependencies.
test: fmt
	go test ./...
	cd spec && go test ./...
	cd monitoring && go test ./...

# fmt fails on any tracked Go file gofmt would change, in every module.
fmt:
	@out=$$(gofmt -l $$(git ls-files '*.go')); \
	if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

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
