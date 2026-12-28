#!/bin/bash
# Looks for security problems. Run it in the repository to check; kigumi and
# kigumi-plugins both use it, through make scan and make scan-image, and so
# does CI.
#
#   scan.sh vuln          Go libraries with a known vulnerability the code reaches
#   scan.sh secrets       secrets in any commit (.gitleaks.toml lists examples)
#   scan.sh code          insecure code
#   scan.sh image IMAGE   vulnerabilities with a fix, secrets and unsafe
#                         settings in a container image built here
#
# The scanners run in containers (podman or docker), pinned by digest. What
# they look for comes from the network and is always the newest.
set -euo pipefail
GOVULNCHECK=golang.org/x/vuln/cmd/govulncheck@v1.11.0
GITLEAKS=docker.io/zricethezav/gitleaks@sha256:c00b6bd0aeb3071cbcb79009cb16a60dd9e0a7c60e2be9ab65d25e6bc8abbb7f # 8.30.1
SEMGREP=docker.io/semgrep/semgrep@sha256:2408c330d17e5454690bb878ecbe48161ca20dca131c763128f0dc4b01e27d40 # 1.190.0
TRIVY=docker.io/aquasec/trivy@sha256:6c905f47039ccead7e05e9c452b9a880e02d5a410d7eb6b70fa71fd9f7f54a36 # 0.77.0

# Rules that can't be right about this code. A finding of another rule that
# is wrong gets a nosemgrep comment where it is, with the reason.
SKIP=(
	# Go's html/template escapes these by where they are.
	generic.html-templates.security.unquoted-attribute-var.unquoted-attribute-var
	generic.html-templates.security.var-in-href.var-in-href
	generic.html-templates.security.var-in-script-tag.var-in-script-tag
	# It doesn't see Secure when it depends on how the request came.
	go.lang.security.audit.net.cookie-missing-secure.cookie-missing-secure
	# math/rand spreads retries; secrets come from crypto/rand.
	go.lang.security.audit.crypto.math_random.math-random-used
	# One system call, in internal/plugin.
	go.lang.security.audit.unsafe.use-of-unsafe-block
)

engine=$(command -v podman || command -v docker) || { echo "scan: needs podman or docker" >&2; exit 1; }
run() { "$engine" run --rm --security-opt label=disable "$@"; }
# pull gets an image before it runs. Registries fail for a moment now and
# then, and that says nothing about the code.
pull() {
	local wait
	for wait in 5 15 30 60 0; do
		if "$engine" image inspect "$1" >/dev/null 2>&1 || "$engine" pull -q "$1" >/dev/null; then return; fi
		[ $wait = 0 ] || { echo "scan: no scanner image yet, trying again in ${wait}s" >&2; sleep $wait; }
	done
	echo "scan: could not download $1" >&2
	return 1
}

case "${1:-}" in
vuln)
	# Built once, then every module, a few at a time.
	bin=$(mktemp -d); trap 'rm -r "${bin:?}"' EXIT
	GOWORK=off GOBIN=$bin go install "$GOVULNCHECK"
	git ls-files '*go.mod' | xargs -n1 dirname | GOWORK=off xargs -P4 -I{} sh -c \
		'out=$(cd "$1" && "$2" ./... 2>&1) || { printf "== %s\n%s\n" "$1" "$out"; exit 1; }' _ {} "$bin/govulncheck"
	;;
secrets)
	pull "$GITLEAKS"
	# A worktree's history is in the main checkout, so a bare clone is read.
	tmp=$(mktemp -d); trap 'rm -rf "${tmp:?}"' EXIT
	git clone -q --bare --no-local . "$tmp/repo"
	run --network none -v "$tmp/repo:/repo:ro" -v "$PWD/.gitleaks.toml:/gitleaks.toml:ro" -e GIT_CONFIG_COUNT=1 \
		-e GIT_CONFIG_KEY_0=safe.directory -e GIT_CONFIG_VALUE_0='*' "$GITLEAKS" \
		git /repo --config /gitleaks.toml --redact=100 --no-banner --verbose
	;;
code)
	pull "$SEMGREP"
	# The files git has, without git: a worktree's points outside the folder.
	tmp=$(mktemp -d); trap 'rm -rf "${tmp:?}"' EXIT
	git ls-files -z -co --exclude-standard | tar --null --ignore-failed-read -T - -cf - | tar -xf - -C "$tmp"
	run -v "$tmp:/src:ro" -w /src "$SEMGREP" semgrep scan --metrics=off --error --quiet \
		--config p/golang --config p/javascript --config p/security-audit --config p/secrets --config p/dockerfile \
		"${SKIP[@]/#/--exclude-rule=}" .
	;;
image)
	image=${2:?scan.sh image needs an image}
	# A machine can have both: docker first, as make image builds with it then.
	engine=
	for e in docker podman; do
		if command -v $e >/dev/null && $e image inspect "$image" >/dev/null 2>&1; then engine=$e; break; fi; done
	[ -n "$engine" ] || { echo "scan: no image $image here: build it first" >&2; exit 1; }
	tmp=$(mktemp -d); trap 'rm -rf "${tmp:?}"' EXIT
	pull "$TRIVY"
	"$engine" save "$image" -o "$tmp/image.tar"
	chmod 755 "$tmp"; chmod 644 "$tmp/image.tar"
	run -v "$tmp:/scan:ro" -v kigumi-trivy:/root/.cache/trivy "$TRIVY" image --input /scan/image.tar --quiet \
		--scanners vuln,secret --image-config-scanners misconfig,secret \
		--severity HIGH,CRITICAL --ignore-unfixed --exit-code 1
	;;
*)
	echo "usage: scan.sh vuln|secrets|code|image IMAGE" >&2; exit 2
	;;
esac
echo "scan $1: ok"
