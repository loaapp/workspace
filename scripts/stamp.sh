#!/bin/bash
# What a build of this checkout calls itself: prints "<version> <commit> <date>" on one line,
# for scripts/ldflags.sh and for a Docker build's --build-arg.
#
#   scripts/stamp.sh              a build for a person: v0.13.2 from a clean tree at exactly that tag;
#                                 any other tree says which commit it is, as dryrun-<commit>, with
#                                 -dirty after it when the tree has changes
#   scripts/stamp.sh --release    a release build: the same, and a refusal (exit 1, nothing printed
#                                 to stdout) where the tree is not clean and at exactly one
#                                 v<major>.<minor>.<patch> tag (a pre-release suffix is allowed;
#                                 a commit with two such tags is refused, naming them)
#
# A daemon that says dryrun-<commit> or dev is never a release: a node that requires the
# Workspace version it links refuses it. <commit> is the first twelve characters of the commit;
# <date> is the commit's date.
set -euo pipefail

release=0
case "${1:-}" in
  "") ;;
  --release) release=1 ;;
  *) echo "stamp.sh: unknown argument $1" >&2; exit 2 ;;
esac

root=$(cd "$(dirname "$0")/.." && pwd)
git -C "$root" rev-parse --git-dir >/dev/null 2>&1 || { echo "stamp.sh: $root is not a git checkout, so it cannot say which commit it is" >&2; exit 1; }

commit=$(git -C "$root" rev-parse --short=12 HEAD)
date=$(git -C "$root" log -1 --format=%cs HEAD)
dirty=
[ -z "$(git -C "$root" status --porcelain)" ] || dirty=1
# the version tags on this commit: v<major>.<minor>.<patch>, with an optional pre-release (-rc.1) and
# build metadata (+b2); any other tag names no version. One is the version; several are ambiguous, and
# git would pick one by its own rule, so none is picked here.
pattern='^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$'
tags=()
while IFS= read -r t; do
  if [[ $t =~ $pattern ]]; then tags+=("$t"); fi
done < <(git -C "$root" tag --points-at HEAD)
tag=
[ "${#tags[@]}" -ne 1 ] || tag=${tags[0]}

if [ -n "$tag" ] && [ -z "$dirty" ]; then
  version=$tag
else
  if [ "$release" = 1 ]; then
    if [ -n "$dirty" ]; then why="the tree has changes of its own"
    elif [ "${#tags[@]}" -gt 1 ]; then why="HEAD ($commit) has several version tags (${tags[*]}), and a release has one"
    else why="HEAD ($commit) is at no v<major>.<minor>.<patch> tag"; fi
    echo "stamp.sh: a release image is built from a clean tree at exactly a tag, and $why" >&2
    exit 1
  fi
  version=dryrun-$commit
  [ -z "$dirty" ] || version=$version-dirty
fi
echo "$version $commit $date"
