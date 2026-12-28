#!/bin/bash
# Makes the commit and tags of a release, in the repository it is run in:
#
#   tools/release.sh 1.2.3            in kigumi; in kigumi-plugins,
#   ../kigumi/tools/release.sh 1.2.3  after kigumi's
#   tools/release.sh --check          tries it all out in a temporary folder
#   tools/release.sh --check make x   and runs a command in that release
#
# On main, go.mod files find kigumi's other modules in the folders next to
# them (replace), so a change to one is used at once. Go installs no module
# that does that. So a release is a commit of its own on top of main, where
# each go.mod names the released versions, with a tag for every module, such
# as spec/v1.2.3. It pushes nothing, and prints what to push.
set -euo pipefail
base=kigumi.sadman.xyz github=https://github.com/kigumi-platform
tools=$(cd "$(dirname "$0")" && pwd)
version=${1:?release.sh needs a version, such as 1.2.3, or --check}
check=
shift
if [ "$version" = --check ]; then check=1 version=0.0.0-check; fi
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || { echo "release: $version is not a version such as 1.2.3" >&2; exit 1; }
tag=v$version here=$PWD
kigumi=${KIGUMI_DIR:-$tools/..}

# Go only finds what it built before in a folder of the same name, so CI names
# one that is not there yet.
if [ -n "${RELEASE_WORK:-}" ]; then work=$RELEASE_WORK; mkdir "$work"; else work=$(mktemp -d); fi
trap 'rm -rf "$work"' EXIT

# Go takes this release's modules from the copies made here, everything else
# from what was downloaded before, and leaves the user's own cache alone.
export GOWORK=off GOTOOLCHAIN=${GOTOOLCHAIN:-local} GOPRIVATE=$base
export GOPROXY="file://$(go env GOMODCACHE)/cache/download,$(go env GOPROXY)"
export GOMODCACHE=$work/mod GOFLAGS=-modcacherw
# Go remembers which files a version has, since a published one never changes.
# Every check has the same version, so a kept build cache would hide new files.
[ -z "$check" ] || export GODEBUG=${GODEBUG:+$GODEBUG,}goindex=0
export GIT_CONFIG_COUNT=2 \
	GIT_CONFIG_KEY_0=url.file://$work/kigumi.insteadOf GIT_CONFIG_VALUE_0=$github/kigumi \
	GIT_CONFIG_KEY_1=url.file://$work/kigumi-plugins.insteadOf GIT_CONFIG_VALUE_1=$github/kigumi-plugins

# modules lists the folders of the modules a release has.
modules() { git ls-files '*go.mod' | grep -v '^examples/' | xargs -n1 dirname; }
tag_of() { [ "$1" = . ] && echo "$tag" || echo "$1/$tag"; }

commit() { git commit -q "$@" -m "Release $version

Each go.mod names this release's modules instead of the folders next to
it, which Go needs to install them. Made by tools/release.sh."; }

# point makes a module need the released versions, and adds their checksums.
point() {
	cd "$1"
	local m args=()
	for m in $(go mod edit -json | jq -r '.Require[]?.Path' | grep "^$base/"); do args+=(-require="$m@$tag" -dropreplace="$m"); done
	[ ${#args[@]} = 0 ] || go mod edit "${args[@]}"
	go mod tidy 2> "$work/tidy.$$" || { echo "release: go mod tidy in $1:" >&2; cat "$work/tidy.$$" >&2; exit 1; }
}
export -f point
export work tag base

# prepare makes the release of the repository in $1 in $work/$2.
prepare() {
	git clone -q --shared "$1" "$work/$2"
	cd "$work/$2"
	git checkout -q --detach
	local m sign=(-s) signed=-S
	if [ -n "$check" ]; then
		sign=(--no-sign) signed=--no-gpg-sign
		git config user.name check; git config user.email check@example.com
	fi
	# The module the others need goes first: its checksum is in theirs.
	local first=spec
	[ "$2" = kigumi ] || first=sdk/go
	(point "$first")
	commit --allow-empty -a --no-gpg-sign
	git -c tag.gpgsign=false tag "$(tag_of "$first")"
	modules | grep -vx "$first" | xargs -P"$(( ($(nproc) + 1) / 2 ))" -I{} bash -euo pipefail -c 'point "$1"' _ {}
	git tag -d "$(tag_of "$first")" > /dev/null
	commit -a --amend "$signed"
	for m in $(modules); do git tag "${sign[@]}" -m "$(tag_of "$m")" "$(tag_of "$m")"; done
	git rev-parse -q --verify "refs/tags/$tag" > /dev/null || git tag "${sign[@]}" -m "$tag" "$tag"
	cd "$here"
}

if [ -f go.mod ]; then repo=kigumi; else repo=kigumi-plugins; fi
if [ -z "$check" ]; then
	[ -z "$(git status --porcelain --untracked-files=no)" ] || { echo "release: commit your changes first" >&2; exit 1; }
	! git rev-parse -q --verify "refs/tags/$tag" > /dev/null || { echo "release: $tag is there already" >&2; exit 1; }
	GIT_CONFIG_COUNT=0 git fetch -q origin main # the real one, not the copy
	[ "$(git rev-parse HEAD)" = "$(git rev-parse FETCH_HEAD)" ] || { echo "release: release what is on main at origin, where CI ran" >&2; exit 1; }
	# The changelog is on main too, so it is written before the release.
	go build -C "$tools/.." -o "$work/changelog" ./tools/changelog
	"$work/changelog" show "$tag" > /dev/null
	[ -z "$(git ls-files changes | grep -vx changes/README.md)" ] || { echo "release: changes/ has notes that are not in CHANGELOG.md. Run make changelog VERSION=$version" >&2; exit 1; }
fi
if [ $repo = kigumi-plugins ]; then
	if [ -n "$check" ]; then prepare "$kigumi" kigumi
	else
		git -C "$kigumi" rev-parse -q --verify "refs/tags/spec/$tag" > /dev/null || { echo "release: release kigumi $version first" >&2; exit 1; }
		git clone -q --shared "$kigumi" "$work/kigumi"
	fi
fi
prepare "$here" $repo

# What people will do with it, with Go starting from nothing again.
rm -rf "$GOMODCACHE"
(cd "$work/$repo" && "$tools/install-check.sh" "$version")

if [ -n "$check" ]; then
	# Tests can pass on main and fail on a release, whose modules are not in
	# the folders next to each other.
	[ $# = 0 ] || (cd "$work/$repo" && unset KIGUMI_DIR && "$@")
	echo "release-check: ok"
	exit
fi
git fetch -q "$work/$repo" "refs/tags/*:refs/tags/*"
cat <<EOF
Release $version is made, and nothing is pushed. To publish it, push the
modules' tags, then $tag, which starts the release. Apart, as GitHub starts
nothing when more than three tags come at once.

  git push origin $(git tag --points-at "$tag^{}" | grep / | tr '\n' ' ')
  git push origin $tag

To drop it instead: git tag -d \$(git tag --points-at $tag^{})
EOF
