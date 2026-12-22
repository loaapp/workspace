#!/bin/bash
# Builds the Docker image of the daemon from this checkout, into the local Docker engine, with
# the daemon stamped with the version the checkout is (scripts/stamp.sh, scripts/ldflags.sh):
# the tag from a clean tree at exactly a v<number> tag, else dryrun-<commit>.
#
#   deploy/docker/build.sh [--release] [--platform linux/amd64] [IMAGE_TAG]
#
# --release refuses a tree that is not clean and at exactly a tag. IMAGE_TAG defaults to
# workspace-docker:<version>.
set -euo pipefail

release=
platform=
while [ $# -gt 0 ]; do
  case "$1" in
    --release) release=--release; shift ;;
    --platform) platform=${2:?--platform takes linux/arm64 or linux/amd64}; shift 2 ;;
    -h|--help) sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    -*) echo "build.sh: unknown argument $1" >&2; exit 2 ;;
    *) break ;;
  esac
done

root=$(cd "$(dirname "$0")/../.." && pwd)
stamped=$("$root/scripts/stamp.sh" $release)   # a refusal ends the script here (set -e)
read -r version commit date <<<"$stamped"
tag=${1:-workspace-docker:$version}

docker build ${platform:+--platform "$platform"} \
  --build-arg "WORKSPACE_VERSION=$version" --build-arg "WORKSPACE_COMMIT=$commit" --build-arg "WORKSPACE_DATE=$date" \
  -f "$root/deploy/docker/Dockerfile" -t "$tag" "$root"
echo "image: $tag  (the daemon says $version)"
