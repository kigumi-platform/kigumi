#!/bin/bash
# Packages the chart as a release has it: with its version, and with the
# bundle image it installs named by digest, so a chart version always
# installs the same image. Helm's versions have no v; the image's tag, the
# chart's appVersion, has.
#
#   charts/package.sh VERSION REGISTRY DIGEST FOLDER
set -euo pipefail
version=${1:?version} registry=${2:?registry} digest=${3:?digest} out=${4:?folder}
[[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || { echo "package.sh: $digest is not a digest" >&2; exit 1; }
chart=$(cd "$(dirname "$0")/kigumi" && pwd)
tmp=$(mktemp -d); trap 'rm -r "${tmp:?}"' EXIT
cp -r "$chart" "$tmp/kigumi"
# The first registry and digest in values.yaml are the image's.
awk -v r="$registry" -v d="$digest" '
	/^image:/ {in_image = 1; print; next}
	/^[^ #]/ {in_image = 0}
	in_image && /^  registry:/ {print "  registry: " r; n++; next}
	in_image && /^  digest:/ {print "  digest: " d; n++; next}
	{print}
	END {if (n != 2) {print "package.sh: values.yaml has no image.registry and image.digest" > "/dev/stderr"; exit 1}}
' "$chart/values.yaml" > "$tmp/kigumi/values.yaml"
mkdir -p "$out"
helm package "$tmp/kigumi" --version "$version" --app-version "v$version" --destination "$out"
