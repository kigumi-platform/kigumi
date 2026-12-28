#!/bin/bash
# Gives images the tag latest too, if the version is the newest: the newest
# without a dash, or the newest pre-release while there is nothing else, as
# Go's @latest. A release uses it, with its tag and the images it pushed:
#   tools/latest.sh v1.2.3 ghcr.io/acme/kigumi ghcr.io/acme/kigumi-bundle
# tools/latest.sh --newest prints the newest of the version tags it reads.
set -euo pipefail
newest() {
	local all stable
	all=$(sed -nE 's/^(v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?)$/\1/p' | sort -V)
	stable=$(grep -v -- - <<< "$all" || true)
	tail -n 1 <<< "${stable:-$all}"
}
version=${1:?latest.sh needs a tag, such as v1.2.3}
shift
[ "$version" != --newest ] || { newest; exit; }
latest=$(gh api --paginate "repos/$GITHUB_REPOSITORY/git/matching-refs/tags/v" --jq '.[].ref | ltrimstr("refs/tags/")' | newest)
[ "$latest" = "$version" ] || { echo "latest: stays $latest"; exit 0; }

# move tags one image. The digest stays the same, so its signature holds.
move() {
	local digest
	digest=$(docker buildx imagetools inspect "$1:$version" --format '{{json .Manifest}}' | jq -er .digest)
	docker buildx imagetools create --tag "$1:latest" "$1@$digest" 2> /dev/null
	[ "$(docker buildx imagetools inspect "$1:latest" --format '{{json .Manifest}}' | jq -er .digest)" = "$digest" ] ||
		{ echo "latest: $1:latest is not $1:$version" >&2; exit 1; }
}
export -f move
export version
printf '%s\n' "$@" | xargs -P4 -I{} bash -euo pipefail -c 'move "$1"' _ {}
echo "latest: $# at $version"
