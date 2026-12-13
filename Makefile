.PHONY: build test vet fmt agents demo smoke

build:
	CGO_ENABLED=0 go build -o bin/kigumi ./cmd/kigumi

# spec and monitoring are modules of their own, so ./... does not reach
# them; monitoring's parser stays out of core's dependencies.
test: fmt agents
	go test ./...
	cd spec && go test ./...
	cd monitoring && go test ./...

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
