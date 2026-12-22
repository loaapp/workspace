#!/bin/bash
# Builds the AgentCore image from this checkout, into the local Docker engine.
# It pushes nothing and calls no cloud service.
#
#   deploy/agentcore/build.sh                      # linux/arm64, with Rust
#   deploy/agentcore/build.sh --toolchain none     # linux/arm64, lean: no Rust
#   deploy/agentcore/build.sh --rust 1.100.1       # another pinned Rust (its two installer
#                                                    hashes go in the Dockerfile: RUST_SHA256_*)
#   deploy/agentcore/build.sh --release            refuse unless the tree is clean and at exactly a v<number> tag
#   deploy/agentcore/build.sh --test               # run the image test (it builds the lean image)
#                                                    (needs Docker that runs linux/arm64)
#   deploy/agentcore/build.sh --platform linux/amd64
#
# The tag is workspace-agentcore:<version>-<toolchain>-<arch>, for example
# workspace-agentcore:v0.13.1-rust1.100.1-arm64 or
# workspace-agentcore:v0.13.1-lean-arm64. <version> is what scripts/stamp.sh says
# this checkout is: the tag from a clean tree at exactly a v<number> tag, else
# dryrun-<commit> (with -dirty after it for a tree with changes). The daemon in the
# image is stamped with it (scripts/ldflags.sh, as the release workflow stamps a
# release binary), so a node that requires the Workspace version it links accepts an
# image built from a tag and refuses any other. The script prints the tag and the
# image's size when it is done. WORKSPACE_AGENTCORE_TAG overrides the whole tag
# (the image test uses it).
#
# The image is not built bit-for-bit the same twice: the base images and the Rust
# installer are pinned, the apt packages are not (docs/agentcore.md).
set -euo pipefail

toolchain=rust
release=
rust=1.100.1
platform=linux/arm64
tag_prefix=workspace-agentcore

while [ $# -gt 0 ]; do
  case "$1" in
    --toolchain) toolchain=${2:?--toolchain takes rust or none}; shift 2 ;;
    --rust) rust=${2:?--rust takes a version}; shift 2 ;;
    --platform) platform=${2:?--platform takes linux/arm64 or linux/amd64}; shift 2 ;;
    --release) release=--release; shift ;;
    --test)
      cd "$(dirname "$0")/../.." && exec go test -count=1 -timeout 30m -tags agentcore_image -v ./deploy/agentcore ;;
    -h|--help) sed -n '2,24p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "build.sh: unknown argument $1" >&2; exit 2 ;;
  esac
done

case "$toolchain" in rust|none) ;; *) echo "build.sh: --toolchain is rust or none" >&2; exit 2 ;; esac
case "$platform" in
  linux/arm64) arch=arm64 ;;
  linux/amd64) arch=amd64 ;;
  *) echo "build.sh: --platform is linux/arm64 (what AgentCore runs) or linux/amd64" >&2; exit 2 ;;
esac

root=$(cd "$(dirname "$0")/../.." && pwd)
# the version the daemon is stamped with; with --release a refusal, not a warning, from a tree that is not a tag's
stamped=$("$root/scripts/stamp.sh" $release)   # a refusal ends the script here (set -e)
read -r version commit date <<<"$stamped"
if [ "$toolchain" = rust ]; then kind="rust$rust"; else kind=lean; fi
tag="${WORKSPACE_AGENTCORE_TAG:-$tag_prefix:$version-$kind-$arch}"

docker buildx build --platform "$platform" --load \
  --build-arg "TOOLCHAIN=$toolchain" --build-arg "RUST_VERSION=$rust" \
  --build-arg "WORKSPACE_VERSION=$version" --build-arg "WORKSPACE_COMMIT=$commit" --build-arg "WORKSPACE_DATE=$date" \
  -f "$root/deploy/agentcore/Dockerfile" -t "$tag" "$root"

bytes=$(docker image inspect --format '{{.Size}}' "$tag")
echo "image: $tag"
echo "size:  $((bytes / 1024 / 1024)) MiB on disk (uncompressed; the registry's compressed size is smaller)"
