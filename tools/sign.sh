#!/bin/bash
# Signs an image or chart that was just pushed, by its digest, as the
# workflow that runs this (cosign, no key), and gives the digest to the next
# step. A release uses it: tools/sign.sh ghcr.io/acme/kigumi:v1.2.3
set -euo pipefail
ref=${1:?sign.sh needs an image}
digest=$(docker buildx imagetools inspect "$ref" --format '{{json .Manifest}}' | jq -er .digest)
cosign sign --yes --recursive "${ref%:*}@$digest"
[ -z "${GITHUB_OUTPUT:-}" ] || echo "digest=$digest" >> "$GITHUB_OUTPUT"
[ -z "${GITHUB_STEP_SUMMARY:-}" ] || echo "\`$ref\` \`$digest\`" >> "$GITHUB_STEP_SUMMARY"
