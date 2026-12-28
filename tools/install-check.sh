#!/bin/bash
# Installs a release of the repository it is run in, as people do: every
# command with go install, then the SDK in a plugin of one's own. After a
# release it takes them from the internet: tools/install-check.sh 1.2.3
set -euo pipefail
version=${1:?install-check.sh needs a version, such as 1.2.3}
module=kigumi.sadman.xyz/kigumi
commands=./cmd/kigumi
if [ ! -f go.mod ]; then
	module=$module-plugins
	commands=$(git ls-files '*/main.go' | grep -E '^[^/]+/main\.go$' | xargs -n1 dirname)
fi
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
export GOWORK=off GOBIN=$out/bin module version
cd "$out"

# try installs a command and starts it: a plugin prints its manifest.
try() {
	local name=${1##*/} arg=--manifest
	[ "$name" != kigumi ] || arg=version
	go install -trimpath "$module/${1#./}@v$version" 2> "$name.log" && "$GOBIN/$name" $arg > "$name.out" 2>> "$name.log" && [ -s "$name.out" ] ||
		{ echo "install-check: $module/${1#./}@v$version" >&2; grep -v '^go: downloading' "$name.log" >&2; exit 1; }
}
export -f try
echo "$commands" | xargs -P"$(( ($(nproc) + 1) / 2 ))" -I{} bash -euo pipefail -c 'try "$1"' _ {}

if [ "$module" = kigumi.sadman.xyz/kigumi ]; then
	grep -qx "kigumi v$version" kigumi.out || { echo "install-check: kigumi version says $(cat kigumi.out), not v$version" >&2; exit 1; }
else
	# As a person starts one, with the kigumi of the same version. It asks for
	# the newest SDK, which is another one in a dry run.
	go run "kigumi.sadman.xyz/kigumi/cmd/kigumi@v$version" plugins new plugin > sdk.log 2>&1 || true
	cd plugin
	go get "$module/sdk/go@v$version" >> ../sdk.log 2>&1 && go mod tidy >> ../sdk.log 2>&1 && make test build >> ../sdk.log 2>&1 && [ -x bin/plugin ] ||
		{ echo "install-check: a plugin with $module/sdk/go@v$version" >&2; cat ../sdk.log >&2; exit 1; }
fi
echo "install-check: ok, $(echo "$commands" | wc -l) installed"
