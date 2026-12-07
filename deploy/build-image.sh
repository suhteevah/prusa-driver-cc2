#!/usr/bin/env bash
# Build a Prusa Connect Local container image with the Elegoo CC2 driver
# compiled in.
#
#   deploy/build-image.sh <prusa-connect checkout> <tag> [extra patches...]
#
#   <prusa-connect checkout>  a git clone of github.com/prusa3d/prusa-connect
#   <tag>                     image tag, e.g. 0.1.0-cc2.1 -> localhost/prusa-connect-cc2:0.1.0-cc2.1
#   [extra patches]           optional, e.g. deploy/patches/0002-ui-camera-autoplay.patch
#
# What it does, in the checkout:
#   1. copies this driver into third_party/prusa-driver-cc2 (replacing what is there)
#   2. applies deploy/patches/0001-core-elegoo-cc2-driver.patch unless already applied,
#      then any extra patches you named (same rule)
#   3. builds docker/server/Dockerfile with EXTRA_BUILD_TAGS="observability postgres"
#
# Set ENGINE=docker to build with docker instead of podman.
# Set EXTRA_BUILD_TAGS to override the build tags (keep both unless you know why).
set -euo pipefail

log() { printf '%s build-image: %s\n' "$(date '+%F %T')" "$*" >&2; }
die() { log "ERROR: $*"; exit 1; }

[ $# -ge 2 ] || die "usage: $0 <prusa-connect checkout> <tag> [extra patches...]"

checkout=$(cd "$1" && pwd) || die "no such directory: $1"
tag=$2
shift 2

here=$(cd "$(dirname "$0")/.." && pwd)
engine=${ENGINE:-podman}
tags=${EXTRA_BUILD_TAGS:-observability postgres}
image="localhost/prusa-connect-cc2:${tag}"

log "driver:     $here"
log "checkout:   $checkout"
log "image:      $image"
log "engine:     $engine"
log "build tags: $tags"

[ -f "$checkout/docker/server/Dockerfile" ] || die "$checkout does not look like a prusa-connect checkout (no docker/server/Dockerfile)"
command -v "$engine" >/dev/null || die "$engine not found on PATH"

# 1. the driver, without its own .git and without deploy/docs (not needed to build)
dest="$checkout/third_party/prusa-driver-cc2"
log "copying the driver to $dest"
rm -rf "$dest"
mkdir -p "$dest"
( cd "$here" && tar --exclude=.git --exclude=./deploy --exclude=./docs -cf - . ) | ( cd "$dest" && tar -xf - )
log "copied $(find "$dest" -name '*.go' | wc -l) Go files"

# 2. patches
apply_patch() {
	local patch=$1
	[ -f "$patch" ] || die "no such patch: $patch"
	if git -C "$checkout" apply --check "$patch" 2>/dev/null; then
		log "applying $(basename "$patch")"
		git -C "$checkout" apply "$patch"
	elif git -C "$checkout" apply --reverse --check "$patch" 2>/dev/null; then
		log "already applied: $(basename "$patch")"
	else
		die "$(basename "$patch") neither applies nor is applied; your prusa-connect checkout has moved on. See docs/GUIDE.md, 'Updating'."
	fi
}

apply_patch "$here/deploy/patches/0001-core-elegoo-cc2-driver.patch"
for extra in "$@"; do
	apply_patch "$extra"
done

# 3. build. The build tags matter: they come from the repo's config, not from
# the wizard, and a binary built without "observability" refuses to start once
# the wizard has turned metrics on.
log "building (this takes a while: Node + Go stages)"
started=$(date +%s)
"$engine" build \
	-f "$checkout/docker/server/Dockerfile" \
	--build-arg EXTRA_BUILD_TAGS="$tags" \
	-t "$image" \
	"$checkout"
log "built $image in $(( $(date +%s) - started )) s"
log "next: set Image=$image in the quadlet (or PCL_CC2_TAG=$tag for compose) and restart"
