#!/bin/bash
# Checks that images and charts can be pulled without signing in. GitHub
# keeps a new package private until someone makes it public on its page, and
# has no API for it. A release uses it, with what it pushed:
#   tools/public-check.sh ghcr.io/acme/kigumi:v1.2.3 ghcr.io/acme/charts/kigumi:1.2.3
set -euo pipefail
: "${1:?public-check.sh needs an image with its tag}"
private=0
for ref in "$@"; do
	image=${ref%:*} version=${ref##*:}
	host=${image%%/*} name=${image#*/}
	token=$(curl -sS --retry 3 "https://$host/token?scope=repository:$name:pull" | jq -r '.token // empty')
	code=$(curl -sS --retry 3 -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $token" \
		-H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json' \
		"https://$host/v2/$name/manifests/$version")
	[ "$code" != 200 ] || continue
	private=$((private + 1))
	package=${name#*/}
	echo "$ref can't be pulled without signing in ($code). Make it public:"
	echo "  https://github.com/orgs/${name%%/*}/packages/container/${package//\//%2F}/settings"
done
[ $private = 0 ] || exit 1
echo "public-check: ok, $# can be pulled by anyone"
